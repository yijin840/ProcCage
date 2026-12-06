//go:build windows

package transparent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

var (
	ErrUACDenied       = errors.New("用户取消了管理员授权，透明代理未启用")
	ErrHelperMissing   = errors.New("缺少透明代理组件（ProcCageHelper.exe / ProxyBridgeCore.dll / WinDivert64.sys）")
	ErrNotElevated     = errors.New("透明代理尚未授权启用")
)

var (
	shell32DLL         = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteEx = shell32DLL.NewProc("ShellExecuteExW")
)

type shellExecuteInfo struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	hIconOrMonitor uintptr
	hProcess       windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swHide                = 0
)

// Manager owns the on-demand elevated ProcCageHelper child process and private
// single-client named pipe from the unprivileged ProcCage UI process.
type Manager struct {
	mu      sync.Mutex
	binDir  string
	logFile string

	conn       net.Conn
	reader     *bufio.Reader
	helperProc windows.Handle
	helperPID  uint32

	hasApplied  bool
	lastApplied ApplySpec
	status      Status
}

// NewManager creates a transparent proxy manager looking for helper/DLL/driver in binDir.
func NewManager(binDir, logFile string) *Manager {
	return &Manager{
		binDir:  binDir,
		logFile: logFile,
	}
}

// ValidateAssets checks that all required helper/driver files exist before asking for UAC.
func (m *Manager) ValidateAssets() error {
	for _, name := range []string{"ProcCageHelper.exe", "ProxyBridgeCore.dll", "WinDivert.dll", "WinDivert64.sys"} {
		p := filepath.Join(m.binDir, name)
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: 缺少 %s", ErrHelperMissing, name)
		}
	}
	return nil
}

// Status returns a snapshot of the current real helper and rule state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Sync reconciles the desired transparent proxy policy with the elevated helper.
// When allowElevation is false and the helper is not yet running, Sync never
// triggers a UAC prompt and instead reports NeedsElevation=true when paths exist.
func (m *Manager) Sync(ctx context.Context, rawSpec ApplySpec, allowElevation bool) (Status, error) {
	spec := NormalizeSpec(rawSpec)

	m.mu.Lock()
	defer m.mu.Unlock()

	// No managed apps configured/enabled: keep idle without prompting UAC.
	if len(spec.Paths) == 0 {
		m.status.NeedsElevation = false
		if m.conn == nil {
			m.status.ActiveRules = 0
			m.status.EngineStarted = false
			m.status.Mode = spec.Mode
			m.status.ClashPort = spec.ClashPort
			m.status.DedicatedPort = spec.DedicatedPort
			m.status.LastError = ""
			m.hasApplied = false
			return m.status, nil
		}
		// Helper is running: clear rules and release WinDivert handle.
		if m.hasApplied && SpecEqual(m.lastApplied, spec) {
			return m.status, nil
		}
		resp, err := m.callLocked(Request{Cmd: "apply", Spec: &spec})
		if err != nil {
			m.teardownLocked()
			m.status.LastError = err.Error()
			return m.status, err
		}
		m.hasApplied = true
		m.lastApplied = spec
		m.updateStatusFromRespLocked(spec, resp)
		return m.status, nil
	}

	// Ensure helper is alive if we already have a connection.
	if m.conn != nil && !m.helperAliveLocked() {
		m.teardownLocked()
	}

	if m.conn == nil {
		if !allowElevation {
			m.status.HelperRunning = false
			m.status.EngineStarted = false
			m.status.ActiveRules = 0
			m.status.Mode = spec.Mode
			m.status.ClashPort = spec.ClashPort
			m.status.DedicatedPort = spec.DedicatedPort
			m.status.NeedsElevation = true
			return m.status, ErrNotElevated
		}
		if err := m.startHelperLocked(ctx); err != nil {
			m.status.HelperRunning = false
			m.status.EngineStarted = false
			m.status.ActiveRules = 0
			m.status.NeedsElevation = true
			m.status.LastError = err.Error()
			return m.status, err
		}
	}

	if m.hasApplied && SpecEqual(m.lastApplied, spec) && m.status.EngineStarted {
		return m.status, nil
	}

	resp, err := m.callLocked(Request{Cmd: "apply", Spec: &spec})
	if err != nil {
		m.teardownLocked()
		m.status.NeedsElevation = true
		m.status.LastError = err.Error()
		return m.status, err
	}
	m.hasApplied = true
	m.lastApplied = spec
	m.status.NeedsElevation = false
	m.updateStatusFromRespLocked(spec, resp)
	return m.status, nil
}

// Flows queries active proxied connections from the running helper.
func (m *Manager) Flows() ([]FlowItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn == nil {
		return nil, nil
	}
	resp, err := m.callLocked(Request{Cmd: "flows"})
	if err != nil {
		m.teardownLocked()
		return nil, err
	}
	return resp.Flows, nil
}

// Ping verifies the helper is alive and responsive.
func (m *Manager) Ping() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn == nil {
		return ErrNotElevated
	}
	if !m.helperAliveLocked() {
		m.teardownLocked()
		return errors.New("透明代理组件已退出")
	}
	_, err := m.callLocked(Request{Cmd: "ping"})
	if err != nil {
		m.teardownLocked()
		return err
	}
	return nil
}

// Close asks the elevated helper to stop ProxyBridge and exit cleanly,
// then closes the pipe so the helper's disconnect guard also triggers.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn != nil {
		_ = m.conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = m.callLocked(Request{Cmd: "shutdown"})
	}
	proc := m.helperProc
	m.helperProc = 0
	m.teardownLocked()
	if proc != 0 {
		_, _ = windows.WaitForSingleObject(proc, 5000)
		_ = windows.CloseHandle(proc)
	}
	return nil
}

func (m *Manager) updateStatusFromRespLocked(spec ApplySpec, resp Response) {
	m.status.HelperRunning = m.conn != nil
	if resp.HelperPID != 0 {
		m.status.HelperPID = resp.HelperPID
	}
	m.status.EngineStarted = resp.Started
	m.status.ActiveRules = resp.ActiveRules
	m.status.Mode = spec.Mode
	m.status.ClashPort = spec.ClashPort
	m.status.DedicatedPort = spec.DedicatedPort
	m.status.TCPRelayPort = resp.TCPRelayPort
	m.status.UDPRelayPort = resp.UDPRelayPort
	m.status.LastError = ""
}

func (m *Manager) helperAliveLocked() bool {
	if m.helperProc == 0 {
		return m.conn != nil
	}
	wait, err := windows.WaitForSingleObject(m.helperProc, 0)
	return err == nil && wait == uint32(windows.WAIT_TIMEOUT)
}

func (m *Manager) teardownLocked() {
	if m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
		m.reader = nil
	}
	if m.helperProc != 0 {
		_ = windows.CloseHandle(m.helperProc)
		m.helperProc = 0
	}
	m.helperPID = 0
	m.hasApplied = false
	m.status.HelperRunning = false
	m.status.HelperPID = 0
	m.status.EngineStarted = false
	m.status.ActiveRules = 0
}

func (m *Manager) callLocked(req Request) (Response, error) {
	if m.conn == nil {
		return Response{}, errors.New("透明代理管道未连接")
	}
	_ = m.conn.SetDeadline(time.Now().Add(15 * time.Second))
	raw, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	raw = append(raw, '\n')
	if _, err := m.conn.Write(raw); err != nil {
		return Response{}, fmt.Errorf("发送透明代理指令失败: %w", err)
	}
	line, err := m.reader.ReadBytes('\n')
	if err != nil {
		return Response{}, fmt.Errorf("读取透明代理响应失败: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, fmt.Errorf("解析透明代理响应失败: %w", err)
	}
	if !resp.OK {
		if resp.Error == "" {
			resp.Error = "透明代理操作失败"
		}
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

func (m *Manager) startHelperLocked(ctx context.Context) error {
	if err := m.ValidateAssets(); err != nil {
		return err
	}

	sddl, err := currentOwnerPipeSDDL()
	if err != nil {
		return fmt.Errorf("构造管道安全描述符失败: %w", err)
	}
	pipeName, err := randomPipeName()
	if err != nil {
		return err
	}
	ln, err := winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: sddl,
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
	if err != nil {
		return fmt.Errorf("创建透明代理控制管道失败: %w", err)
	}
	defer ln.Close()

	parentPID := uint32(os.Getpid())
	parentCT, err := ProcessCreationTime(windows.CurrentProcess())
	if err != nil {
		return fmt.Errorf("获取父进程创建时间失败: %w", err)
	}

	helperExe := filepath.Join(m.binDir, "ProcCageHelper.exe")
	params := fmt.Sprintf(`--pipe "%s" --parent-pid %d --parent-ct %d --dll-dir "%s"`,
		pipeName, parentPID, parentCT, m.binDir)
	if m.logFile != "" {
		params += fmt.Sprintf(` --log-file "%s"`, m.logFile)
	}

	// Accept exactly one connection from our freshly launched elevated helper.
	type acceptRes struct {
		conn net.Conn
		err  error
	}
	acceptCh := make(chan acceptRes, 1)
	go func() {
		c, e := ln.Accept()
		acceptCh <- acceptRes{conn: c, err: e}
	}()

	procHandle, err := launchElevated(helperExe, params, m.binDir)
	if err != nil {
		_ = ln.Close()
		return err
	}

	// Wait for helper to connect (or exit early / timeout).
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()

	procDone := make(chan struct{})
	go func() {
		_, _ = windows.WaitForSingleObject(procHandle, 20000)
		close(procDone)
	}()

	select {
	case res := <-acceptCh:
		if res.err != nil {
			_ = windows.CloseHandle(procHandle)
			return fmt.Errorf("等待透明代理组件连接失败: %w", res.err)
		}
		m.conn = res.conn
		m.reader = bufio.NewReader(res.conn)
		m.helperProc = procHandle
		expectedPID, _ := windows.GetProcessId(procHandle)
		resp, err := m.callLocked(Request{Cmd: "ping"})
		if err != nil {
			m.teardownLocked()
			return fmt.Errorf("透明代理组件握手失败: %w", err)
		}
		if expectedPID != 0 && resp.HelperPID != expectedPID {
			m.teardownLocked()
			return fmt.Errorf("透明代理组件身份校验失败（expected pid=%d, got=%d）", expectedPID, resp.HelperPID)
		}
		m.helperPID = resp.HelperPID
		m.status.HelperRunning = true
		m.status.HelperPID = resp.HelperPID
		m.status.LastError = ""
		return nil
	case <-procDone:
		var code uint32
		_ = windows.GetExitCodeProcess(procHandle, &code)
		_ = windows.CloseHandle(procHandle)
		return fmt.Errorf("透明代理组件提前退出（exit=%d）", code)
	case <-timer.C:
		_ = windows.CloseHandle(procHandle)
		return errors.New("等待透明代理组件连接超时")
	case <-ctx.Done():
		_ = windows.CloseHandle(procHandle)
		return ctx.Err()
	}
}

func launchElevated(exePath, params, workDir string) (windows.Handle, error) {
	verbPtr, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return 0, err
	}
	filePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return 0, err
	}
	paramsPtr, err := windows.UTF16PtrFromString(params)
	if err != nil {
		return 0, err
	}
	dirPtr, err := windows.UTF16PtrFromString(workDir)
	if err != nil {
		return 0, err
	}

	sei := shellExecuteInfo{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfo{})),
		fMask:        seeMaskNoCloseProcess | seeMaskNoAsync,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramsPtr,
		lpDirectory:  dirPtr,
		nShow:        swHide,
	}
	r1, _, lastErr := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&sei)))
	if r1 == 0 {
		if errors.Is(lastErr, windows.ERROR_CANCELLED) {
			return 0, ErrUACDenied
		}
		return 0, fmt.Errorf("启动提权透明代理组件失败: %w", lastErr)
	}
	if sei.hProcess == 0 {
		return 0, errors.New("无法获取提权组件进程句柄")
	}
	return sei.hProcess, nil
}

func randomPipeName() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return `\\.\pipe\ProcCageCtl-` + hex.EncodeToString(b[:]), nil
}

// currentOwnerPipeSDDL builds a strict DACL granting access only to SYSTEM,
// Administrators, and the current interactive user SID.
func currentOwnerPipeSDDL() (string, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return "", err
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	sidStr := tu.User.Sid.String()
	return fmt.Sprintf("D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;%s)", sidStr), nil
}

// ProcessCreationTime returns the exact 64-bit FILETIME when proc was created,
// used to verify parent process identity without falling victim to PID reuse.
func ProcessCreationTime(proc windows.Handle) (uint64, error) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(proc, &creation, &exit, &kernel, &user); err != nil {
		return 0, err
	}
	return (uint64(creation.HighDateTime) << 32) | uint64(creation.LowDateTime), nil
}
