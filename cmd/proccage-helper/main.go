//go:build windows

package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"ProcCage/internal/transparent"
	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

type helperState struct {
	mu           sync.Mutex
	core         *transparent.Core
	started      bool
	driverUsed   bool
	proxyID      uint32
	ruleIDs      []uint32
	tcpRelayPort uint16
	udpRelayPort uint16
	logFile      *os.File
}

func (h *helperState) logf(format string, args ...any) {
	if h.logFile == nil {
		return
	}
	ts := time.Now().Format("15:04:05.000")
	_, _ = fmt.Fprintf(h.logFile, "[%s][helper] "+format+"\n", append([]any{ts}, args...)...)
}

func (h *helperState) stopCore() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.core == nil {
		return
	}
	if h.started {
		h.core.Stop()
		h.started = false
	}
	h.clearRulesLocked()
	if h.driverUsed {
		if err := releaseDriver(h.core.CheckDriverIdle); err != nil {
			h.logf("WinDivert unload skipped or failed: %v", err)
		} else {
			h.logf("WinDivert service stopped or absent")
		}
	}
	h.core.Close()
	h.core = nil
	h.logf("core closed")
}

func (h *helperState) clearRulesLocked() {
	for _, id := range h.ruleIDs {
		h.core.DeleteRule(id)
	}
	h.ruleIDs = nil
}

func pickFreePorts() (uint16, uint16, error) {
	tcpL, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, 0, err
	}
	tcpPort := uint16(tcpL.Addr().(*net.TCPAddr).Port)
	_ = tcpL.Close()

	udpC, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return 0, 0, err
	}
	udpPort := uint16(udpC.LocalAddr().(*net.UDPAddr).Port)
	_ = udpC.Close()

	if udpPort == tcpPort {
		// Retry once to guarantee TCP and UDP relay ports never collide.
		udpC2, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			return 0, 0, err
		}
		udpPort = uint16(udpC2.LocalAddr().(*net.UDPAddr).Port)
		_ = udpC2.Close()
	}
	return tcpPort, udpPort, nil
}

func (h *helperState) apply(raw transparent.ApplySpec) transparent.Response {
	spec := transparent.NormalizeSpec(raw)
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.core == nil {
		return transparent.Response{OK: false, Error: "ProxyBridgeCore 未加载"}
	}

	h.core.SetExcludedPID(spec.ExcludedPID)

	// No managed applications: clear all rules and stop WinDivert to stay completely idle.
	if len(spec.Paths) == 0 {
		h.core.SetLocalProxyRedirect(0, 0)
		h.clearRulesLocked()
		if h.started {
			h.core.ResetSessions()
			h.core.Stop()
			h.started = false
		}
		h.logf("apply empty -> engine stopped")
		return transparent.Response{
			OK:          true,
			HelperPID:   uint32(os.Getpid()),
			Started:     false,
			ActiveRules: 0,
		}
	}

	// Update upstream SOCKS5 proxy config and local Clash port redirect.
	if spec.Mode == transparent.ModeProxy && spec.DedicatedPort != 0 {
		if h.proxyID == 0 {
			id, err := h.core.AddSocks5Proxy("127.0.0.1", spec.DedicatedPort, true)
			if err != nil {
				return transparent.Response{OK: false, Error: err.Error()}
			}
			h.proxyID = id
		} else {
			if err := h.core.EditSocks5Proxy(h.proxyID, "127.0.0.1", spec.DedicatedPort, true); err != nil {
				return transparent.Response{OK: false, Error: err.Error()}
			}
		}
		h.core.SetLocalProxyRedirect(spec.ClashPort, spec.DedicatedPort)
	} else {
		// Fail-closed: block daily Clash loopback port and block managed apps' outbound traffic.
		h.core.SetLocalProxyRedirect(spec.ClashPort, 0)
	}

	// Rebuild rules cleanly: add new rules first before deleting old ones so there is
	// never a window where a managed process is left unprotected.
	action := 2 // RULE_ACTION_BLOCK
	cfgID := uint32(0)
	if spec.Mode == transparent.ModeProxy && spec.DedicatedPort != 0 {
		action = 0 // RULE_ACTION_PROXY
		cfgID = h.proxyID
	}

	oldIDs := h.ruleIDs
	newIDs := make([]uint32, 0, len(spec.Paths))
	for _, p := range spec.Paths {
		id, err := h.core.AddRule(p, action, cfgID, false)
		if err != nil {
			// Roll back partial additions.
			for _, nid := range newIDs {
				h.core.DeleteRule(nid)
			}
			return transparent.Response{OK: false, Error: err.Error()}
		}
		newIDs = append(newIDs, id)
	}
	for _, oid := range oldIDs {
		h.core.DeleteRule(oid)
	}
	h.ruleIDs = newIDs

	if !h.started {
		tcpPort, udpPort, err := pickFreePorts()
		if err != nil {
			return transparent.Response{OK: false, Error: fmt.Sprintf("分配内部中继端口失败: %v", err)}
		}
		h.tcpRelayPort = tcpPort
		h.udpRelayPort = udpPort
		h.core.SetRelayPorts(tcpPort, udpPort)
		h.driverUsed = true
		if err := h.core.Start(); err != nil {
			return transparent.Response{OK: false, Error: err.Error()}
		}
		h.started = true
	}

	// Flush stale port decisions and abort active relays so pre-existing connections
	// cannot keep using an outdated exit.
	h.core.ResetSessions()
	h.logf("apply mode=%s clash=%d dedicated=%d excl_pid=%d rules=%d relay=%d/%d",
		spec.Mode, spec.ClashPort, spec.DedicatedPort, spec.ExcludedPID, len(h.ruleIDs), h.tcpRelayPort, h.udpRelayPort)

	return transparent.Response{
		OK:           true,
		HelperPID:    uint32(os.Getpid()),
		Started:      h.started,
		ActiveRules:  len(h.ruleIDs),
		TCPRelayPort: h.tcpRelayPort,
		UDPRelayPort: h.udpRelayPort,
	}
}

func openVerifiedParent(pid uint32, expectedCreation uint64) (windows.Handle, error) {
	if pid == 0 {
		return 0, fmt.Errorf("missing parent pid")
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, fmt.Errorf("open parent pid %d: %w", pid, err)
	}
	actualCreation, err := transparent.ProcessCreationTime(h)
	if err != nil {
		_ = windows.CloseHandle(h)
		return 0, fmt.Errorf("query parent creation time: %w", err)
	}
	if expectedCreation != 0 && actualCreation != expectedCreation {
		_ = windows.CloseHandle(h)
		return 0, fmt.Errorf("parent pid %d creation time mismatch (expected %d, got %d)", pid, expectedCreation, actualCreation)
	}
	return h, nil
}

func main() {
	pipeName := flag.String("pipe", "", "private named pipe created by parent ProcCage")
	parentPID := flag.Uint("parent-pid", 0, "parent ProcCage PID")
	parentCT := flag.Uint64("parent-ct", 0, "parent ProcCage FILETIME creation timestamp")
	dllDir := flag.String("dll-dir", "", "directory containing ProxyBridgeCore.dll and WinDivert")
	logPath := flag.String("log-file", "", "optional runtime log file path")
	flag.Parse()

	st := &helperState{}
	if *logPath != "" {
		if f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			st.logFile = f
			defer f.Close()
		}
	}

	if !windows.GetCurrentProcessToken().IsElevated() {
		st.logf("fatal: not elevated")
		os.Exit(2)
	}
	if *pipeName == "" || *dllDir == "" {
		st.logf("fatal: missing --pipe or --dll-dir")
		os.Exit(3)
	}

	parentHandle, err := openVerifiedParent(uint32(*parentPID), *parentCT)
	if err != nil {
		st.logf("fatal: parent verify failed: %v", err)
		os.Exit(4)
	}
	defer windows.CloseHandle(parentHandle)

	core, err := transparent.LoadCore(*dllDir)
	if err != nil {
		st.logf("fatal: load core failed: %v", err)
		os.Exit(5)
	}
	st.core = core
	core.SetLogFunc(func(msg string) {
		st.logf("[PB] %s", msg)
	})
	defer st.stopCore()

	timeout := 10 * time.Second
	conn, err := winio.DialPipe(*pipeName, &timeout)
	if err != nil {
		st.logf("fatal: dial pipe %s failed: %v", *pipeName, err)
		os.Exit(6)
	}
	defer conn.Close()

	// Independent parent-exit watchdog: if the parent crashes or is force-killed,
	// closing the pipe immediately unblocks the main loop and guarantees cleanup.
	go func() {
		_, _ = windows.WaitForSingleObject(parentHandle, windows.INFINITE)
		st.logf("parent process exited -> closing pipe and stopping core")
		_ = conn.Close()
	}()

	// Handle console/OS termination signals cleanly as well.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		st.logf("signal received -> closing pipe")
		_ = conn.Close()
	}()

	st.logf("connected to parent pid=%d pipe=%s", *parentPID, *pipeName)
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	enc := json.NewEncoder(conn)

	for sc.Scan() {
		var req transparent.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(transparent.Response{OK: false, Error: "invalid request json"})
			continue
		}
		var resp transparent.Response
		switch req.Cmd {
		case "ping":
			st.mu.Lock()
			resp = transparent.Response{
				OK:           true,
				HelperPID:    uint32(os.Getpid()),
				Started:      st.started,
				ActiveRules:  len(st.ruleIDs),
				TCPRelayPort: st.tcpRelayPort,
				UDPRelayPort: st.udpRelayPort,
			}
			st.mu.Unlock()
		case "apply":
			if req.Spec == nil {
				resp = transparent.Response{OK: false, Error: "missing spec"}
			} else {
				resp = st.apply(*req.Spec)
			}
		case "flows":
			st.mu.Lock()
			var flows []transparent.FlowItem
			if st.core != nil && st.started {
				flows = st.core.GetFlows()
			}
			resp = transparent.Response{
				OK:        true,
				HelperPID: uint32(os.Getpid()),
				Started:   st.started,
				Flows:     flows,
			}
			st.mu.Unlock()
		case "shutdown":
			st.stopCore()
			_ = enc.Encode(transparent.Response{OK: true, HelperPID: uint32(os.Getpid())})
			return
		default:
			resp = transparent.Response{OK: false, Error: "unknown cmd: " + req.Cmd}
		}
		if err := enc.Encode(resp); err != nil {
			break
		}
	}
	st.logf("pipe loop ended -> exiting cleanly")
}
