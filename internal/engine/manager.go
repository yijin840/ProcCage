package engine

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"ProcCage/internal/config"
)

// ExitReason 区分主动停止与异常退出，供兜底逻辑判断
type ExitReason string

const (
	ExitStopped    ExitReason = "stopped"
	ExitCrashed    ExitReason = "crashed"
	ExitNotRunning ExitReason = "not_running"
)

// Manager 托管 ProxyBridge_CLI.exe 子进程
type Manager struct {
	mu       sync.Mutex
	binDir   string
	cfgDir   string
	cmd      *exec.Cmd
	exitedCh chan ExitReason
	stopping bool
}

func NewManager(binDir, cfgDir string) *Manager {
	return &Manager{binDir: binDir, cfgDir: cfgDir, exitedCh: make(chan ExitReason, 16)}
}

func (m *Manager) cliPath() string {
	return filepath.Join(m.binDir, "ProxyBridge_CLI.exe")
}

// Start 以指定 profile 启动引擎。调用前须确保旧进程已停止。
func (m *Manager) Start(profilePath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.cmd != nil && m.cmd.Process != nil {
		return errors.New("engine already running")
	}
	cli := m.cliPath()
	if _, err := exec.LookPath(cli); err != nil {
		return fmt.Errorf("ProxyBridge_CLI.exe not found in %s: %w", m.binDir, err)
	}

	cmd := exec.Command(cli, "--profile", profilePath)
	cmd.Dir = m.binDir // CLI 必须与 ProxyBridgeCore.dll 同目录
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	m.cmd = cmd
	m.stopping = false

	go func(c *exec.Cmd, ch chan ExitReason) {
		err := c.Wait()
		m.mu.Lock()
		reason := ExitCrashed
		if m.stopping {
			reason = ExitStopped
		}
		if m.cmd == c {
			m.cmd = nil
		}
		m.mu.Unlock()
		_ = err
		if reason == ExitCrashed {
			select {
			case ch <- reason:
			default:
			}
		}
	}(cmd, m.exitedCh)
	return nil
}

// Stop 主动停止引擎，发送 Ctrl+Break 让 ProxyBridge 清理 WinDivert 状态
func (m *Manager) Stop() error {
	m.mu.Lock()
	cmd := m.cmd
	m.stopping = true
	m.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return nil
	}
	// Windows Ctrl+Break 到进程组
	if err := sendCtrlBreak(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
	}
	// 等最多 3 秒，超时强杀
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		running := m.cmd == cmd
		m.mu.Unlock()
		if !running {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cmd.Process.Kill()
}

// Restart 停旧起新；调用方负责传新的 profile 路径
func (m *Manager) Restart(profilePath string) error {
	if err := m.Stop(); err != nil {
		return err
	}
	// WinDivert 驱动卸载/重载有竞态，留 300ms 间隔
	time.Sleep(300 * time.Millisecond)
	return m.Start(profilePath)
}

// Exited 返回一个 channel，引擎退出时收到原因；用于兜底监控
func (m *Manager) Exited() (<-chan ExitReason, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.exitedCh == nil {
		return nil, false
	}
	return m.exitedCh, true
}

// Running 引擎是否在运行
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cmd != nil && m.cmd.Process != nil
}

// RenderAndApply 渲染 profile 并应用到引擎
func (m *Manager) RenderAndApply(cfg *config.AppConfig, mode Mode) (string, error) {
	path, err := RenderProfile(m.cfgDir, cfg, mode)
	if err != nil {
		return "", err
	}
	if err := m.Restart(path); err != nil {
		return "", err
	}
	return path, nil
}
