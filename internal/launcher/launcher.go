// Package launcher starts managed applications with the ProcCage hook already
// loaded, and refuses to run anything it could not hook.
//
// The process is created suspended, the DLL path is written into its address
// space, LoadLibraryA is invoked on a remote thread, and only after the module
// handle is confirmed does the process resume. A 32-bit target, a failed
// remote thread, or a LoadLibrary that returns NULL all end with the process
// terminated, because letting it run unhooked would mean a direct connection.
package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procVirtualAllocEx   = kernel32.NewProc("VirtualAllocEx")
	procWriteProcessMem  = kernel32.NewProc("WriteProcessMemory")
	procCreateRemote     = kernel32.NewProc("CreateRemoteThread")
	procCloseHandle      = kernel32.NewProc("CloseHandle")
	procResumeThread     = kernel32.NewProc("ResumeThread")
	procVirtualFreeEx    = kernel32.NewProc("VirtualFreeEx")
	procIsWow64Process2  = kernel32.NewProc("IsWow64Process2")
	procTerminateProcess = kernel32.NewProc("TerminateProcess")
)

const (
	memCommit                   = 0x1000
	memReserve                  = 0x2000
	memRelease                  = 0x8000
	pageReadWrite               = 0x04
	createSuspended             = 0x00000004
	imageFileMachineI386 uint16 = 0x014c
)

// ErrInjectionFailed means the hook could not be installed. The target has
// already been terminated and must not be retried as-is.
var ErrInjectionFailed = errors.New("注入失败，已终止目标进程")

// ErrUnsupportedBitness means the target is 32-bit and no 32-bit hook exists.
var ErrUnsupportedBitness = errors.New("不支持 32 位目标进程")

// Launcher starts one managed application at a time.
type Launcher struct {
	// DLLPath is the absolute path to hook64.dll.
	DLLPath string
}

// New validates that the hook DLL exists and returns a launcher for it.
func New(dllPath string) (*Launcher, error) {
	if dllPath == "" {
		return nil, errors.New("未指定 Hook DLL 路径")
	}
	abs, err := filepath.Abs(dllPath)
	if err != nil {
		return nil, err
	}
	// Check up front: LoadLibraryA failing inside the target produces only a
	// null module handle, which is far harder to diagnose than a missing file.
	if st, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("Hook DLL 不存在: %w", err)
	} else if st.IsDir() {
		return nil, fmt.Errorf("Hook DLL 路径是目录: %s", abs)
	}
	if _, err := syscall.UTF16PtrFromString(abs); err != nil {
		return nil, err
	}
	return &Launcher{DLLPath: abs}, nil
}

// Start launches exePath with args, injects the hook, and resumes it.
// It returns once the process is running and hooked; the caller is responsible
// for the returned process handle via Wait.
func (l *Launcher) Start(exePath string, args []string) (*Process, error) {
	if l.DLLPath == "" {
		return nil, errors.New("未配置 Hook DLL 路径")
	}

	cmdline := buildCmdline(exePath, args)

	// Least privilege, with no fallback. The application is created under the
	// interactive shell's token at medium integrity, not under ProcCage's
	// administrator token. A fallback to plain CreateProcess would silently
	// launch the target as administrator, which is the outcome this exists to
	// prevent, so a failure here refuses the launch instead of degrading.
	handles, err := startAsInteractiveUser(exePath, cmdline)
	if err != nil {
		return nil, fmt.Errorf("%w（已拒绝启动，不会退回管理员权限运行）", err)
	}

	pi := &syscall.ProcessInformation{
		Process:   syscall.Handle(handles.process),
		Thread:    syscall.Handle(handles.thread),
		ProcessId: handles.pid,
	}

	if err := l.inject(pi); err != nil {
		// fail-closed: never resume a process that is not hooked.
		_, _, _ = procTerminateProcess.Call(uintptr(pi.Process), 1)
		procCloseHandle.Call(uintptr(pi.Thread))
		procCloseHandle.Call(uintptr(pi.Process))
		return nil, err
	}

	if r, _, e := procResumeThread.Call(uintptr(pi.Thread)); r == 0xFFFFFFFF {
		_, _, _ = procTerminateProcess.Call(uintptr(pi.Process), 1)
		procCloseHandle.Call(uintptr(pi.Thread))
		procCloseHandle.Call(uintptr(pi.Process))
		return nil, fmt.Errorf("恢复进程失败: %v", e)
	}

	return &Process{
		pid:     int(pi.ProcessId),
		handle:  pi.Process,
		thread:  pi.Thread,
		exePath: exePath,
	}, nil
}

// inject verifies bitness, loads the DLL, and confirms it actually loaded.
func (l *Launcher) inject(pi *syscall.ProcessInformation) error {
	// A 32-bit target cannot load a 64-bit DLL. Detect it before touching memory
	// so the failure is reported clearly instead of as a load error.
	if procIsWow64Process2.Find() == nil {
		var processMachine, nativeMachine uint16
		r, _, _ := procIsWow64Process2.Call(
			uintptr(pi.Process),
			uintptr(unsafe.Pointer(&processMachine)),
			uintptr(unsafe.Pointer(&nativeMachine)),
		)
		if r != 0 && processMachine == imageFileMachineI386 {
			return fmt.Errorf("%w: %s", ErrUnsupportedBitness, filepath.Base(l.DLLPath))
		}
	}

	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		return fmt.Errorf("%w: 无法定位系统 DNS 库", ErrInjectionFailed)
	}
	// Keep DNSAPI resident before loading the hook, so its exported DNS paths
	// can be hooked even when the application would otherwise load it later.
	// This alone does not establish complete DNS or child-process coverage.
	if err := injectLibrary(pi, filepath.Join(systemDir, "dnsapi.dll")); err != nil {
		return err
	}
	return injectLibrary(pi, l.DLLPath)
}

func injectLibrary(pi *syscall.ProcessInformation, path string) error {
	loadLibraryW := kernel32.NewProc("LoadLibraryW")
	addr := loadLibraryW.Addr()
	if addr == 0 {
		return fmt.Errorf("%w: 找不到 LoadLibraryW", ErrInjectionFailed)
	}

	pathUnits, err := windows.UTF16FromString(path)
	if err != nil {
		return fmt.Errorf("%w: 无效模块路径", ErrInjectionFailed)
	}
	byteCount := uintptr(len(pathUnits) * 2)
	remote, _, err := procVirtualAllocEx.Call(
		uintptr(pi.Process), 0, byteCount,
		memCommit|memReserve, pageReadWrite,
	)
	if remote == 0 {
		return fmt.Errorf("%w: VirtualAllocEx: %v", ErrInjectionFailed, err)
	}
	safeToFree := true
	defer func() {
		if safeToFree {
			procVirtualFreeEx.Call(uintptr(pi.Process), remote, 0, memRelease)
		}
	}()

	var written uintptr
	r, _, err := procWriteProcessMem.Call(
		uintptr(pi.Process), remote,
		uintptr(unsafe.Pointer(&pathUnits[0])), byteCount,
		uintptr(unsafe.Pointer(&written)),
	)
	if r == 0 || written != byteCount {
		return fmt.Errorf("%w: WriteProcessMemory: %v", ErrInjectionFailed, err)
	}

	thread, _, err := procCreateRemote.Call(
		uintptr(pi.Process), 0, 0, addr, remote, 0, 0,
	)
	if thread == 0 {
		return fmt.Errorf("%w: CreateRemoteThread: %v", ErrInjectionFailed, err)
	}
	defer procCloseHandle.Call(thread)

	result, waitErr := syscall.WaitForSingleObject(syscall.Handle(thread), 10000)
	if waitErr != nil || result != windows.WAIT_OBJECT_0 {
		// Never free a remote argument while a timed-out thread may still use it.
		procTerminateProcess.Call(uintptr(pi.Process), 1)
		if exited, e := syscall.WaitForSingleObject(pi.Process, 5000); e != nil || exited != windows.WAIT_OBJECT_0 {
			safeToFree = false
		}
		return fmt.Errorf("%w: 模块加载未完成", ErrInjectionFailed)
	}

	// Verify by enumerating the target's modules. GetExitCodeThread would be the
	// obvious check, but it returns a 32-bit code while a 64-bit HMODULE is a
	// 64-bit address, so a legitimate load can read back as zero and be
	// mistaken for a failure.
	loaded, modules, err := moduleLoaded(uint32(pi.ProcessId), filepath.Base(path))
	if err != nil {
		return fmt.Errorf("%w: 无法枚举目标模块: %v", ErrInjectionFailed, err)
	}
	if !loaded {
		return fmt.Errorf("%w: 目标进程未加载 %s（已加载 %d 个模块: %v）",
			ErrInjectionFailed, filepath.Base(path), len(modules), modules)
	}
	return nil
}

// moduleLoaded reports whether a module with the given base name is present in
// the target process, and returns what it did find for diagnostics.
func moduleLoaded(pid uint32, name string) (bool, []string, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPMODULE|windows.TH32CS_SNAPMODULE32, pid)
	if err != nil {
		return false, nil, err
	}
	defer windows.CloseHandle(snap)

	var found []string
	var entry windows.ModuleEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Module32First(snap, &entry); err == nil; err = windows.Module32Next(snap, &entry) {
		base := windows.UTF16ToString(entry.Module[:])
		found = append(found, base)
		if strings.EqualFold(base, name) {
			return true, found, nil
		}
	}
	return false, found, nil
}

// Process is a launched, hooked application.
type Process struct {
	pid     int
	handle  syscall.Handle
	thread  syscall.Handle
	exePath string
}

// PID returns the process id.
func (p *Process) PID() int { return p.pid }

// ExePath returns the executable that was launched.
func (p *Process) ExePath() string { return p.exePath }

// Wait blocks until the process exits and releases the handles.
func (p *Process) Wait() {
	if p.handle != 0 {
		syscall.WaitForSingleObject(p.handle, syscall.INFINITE)
	}
	p.Close()
}

// Kill terminates the process. It is used when the caller wants to stop a
// managed application explicitly.
func (p *Process) Kill() {
	if p.handle != 0 {
		_, _, _ = procTerminateProcess.Call(uintptr(p.handle), 1)
	}
}

// Close releases the handles without waiting.
func (p *Process) Close() {
	if p.thread != 0 {
		procCloseHandle.Call(uintptr(p.thread))
		p.thread = 0
	}
	if p.handle != 0 {
		procCloseHandle.Call(uintptr(p.handle))
		p.handle = 0
	}
}

func buildCmdline(exe string, args []string) string {
	out := quoteArg(exe)
	for _, a := range args {
		out += " " + quoteArg(a)
	}
	return out
}

func quoteArg(s string) string {
	return syscall.EscapeArg(s)
}
