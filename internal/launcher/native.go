package launcher

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
)

// StartNative starts a suspended ordinary-user process with a private proxy
// environment and calls verifyProtection immediately before resuming it.
// The caller must verify coverage of every required executable and DNS path;
// successful process creation is not evidence of complete protection.
func StartNative(exe string, args []string, port int, verifyProtection func() error) (*Process, error) {
	if verifyProtection == nil || port < 1 || port > 65535 {
		return nil, errors.New("未提供有效的保护检查或代理端口")
	}
	proxy := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	env := map[string]string{"HTTP_PROXY": proxy, "HTTPS_PROXY": proxy, "ALL_PROXY": proxy, "NO_PROXY": ""}
	h, err := startAsInteractiveUserWithEnv(exe, buildCmdline(exe, args), env)
	if err != nil {
		return nil, err
	}
	pi := &syscall.ProcessInformation{Process: syscall.Handle(h.process), Thread: syscall.Handle(h.thread), ProcessId: h.pid}
	fail := func(err error) (*Process, error) {
		procTerminateProcess.Call(uintptr(pi.Process), 1)
		procCloseHandle.Call(uintptr(pi.Thread))
		procCloseHandle.Call(uintptr(pi.Process))
		return nil, err
	}
	if err = callProtectionGate(verifyProtection); err != nil {
		return fail(fmt.Errorf("保护检查失败，已拒绝启动: %w", err))
	}
	if r, _, e := procResumeThread.Call(uintptr(pi.Thread)); r == 0xFFFFFFFF {
		return fail(fmt.Errorf("恢复进程失败: %v", e))
	}
	return &Process{pid: int(pi.ProcessId), handle: pi.Process, thread: pi.Thread, exePath: exe}, nil
}

func callProtectionGate(gate func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("保护检查异常")
		}
	}()
	return gate()
}
