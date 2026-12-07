package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"ProcCage/internal/mihomo"
)

// DedicatedStatus reports independent core facts only. It must never be
// presented as evidence that an application or its DNS is protected.
type DedicatedStatus struct {
	PortChanged    bool   `json:"portChanged"`
	Node           string `json:"node"`
	Port           int    `json:"port"`
	ProcessRunning bool   `json:"processRunning"`
	ListenerOwned  bool   `json:"listenerOwned"`
	ExitIP         string `json:"exitIP"`
}

// GetRememberedDedicatedNode is a preference; it does not imply a running core.
func (a *App) GetRememberedDedicatedNode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.DedicatedNode
}

// StartDedicatedNode starts an independent single-outbound core. It refuses to
// switch while any configured executable is running; application launch and
// WFP integration remain separate gates.
func (a *App) StartDedicatedNode(name string) (DedicatedStatus, error) {
	return a.startDedicatedNode(name, true, "")
}

func (a *App) startDedicatedNode(name string, explicitlySelected bool, expectedID string) (DedicatedStatus, error) {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.dedicatedMu.Lock()
	defer a.dedicatedMu.Unlock()
	if a.closing.Load() {
		return DedicatedStatus{}, fmt.Errorf("程序正在退出")
	}
	a.mu.Lock()
	broken := a.configBroken
	boundSubscription := a.cfg.SubscriptionID
	a.mu.Unlock()
	if broken {
		return DedicatedStatus{}, fmt.Errorf("配置异常，拒绝启动专用核心")
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return DedicatedStatus{}, fmt.Errorf("无法读取 Clash 订阅信息")
	}
	dir := filepath.Join(base, "io.github.clash-verge-rev.clash-verge-rev")
	subscriptionID, err := mihomo.SubscriptionID(dir)
	if err != nil {
		return DedicatedStatus{}, err
	}
	if expectedID != "" && expectedID != subscriptionID {
		return DedicatedStatus{}, fmt.Errorf("订阅已变化，请重新选择节点")
	}
	if !explicitlySelected && (boundSubscription == "" || boundSubscription != subscriptionID) {
		return DedicatedStatus{}, fmt.Errorf("订阅来源已变化或尚未确认，请重新选择节点")
	}
	previousPort := a.preferredPort
	if previousPort == 0 {
		previousPort = a.dedicatedPort
	}
	if err := a.dedicated.Stop(); err != nil {
		return DedicatedStatus{}, fmt.Errorf("停止旧专用核心失败: %w", err)
	}
	a.dedicatedPort = 0
	a.dedicatedNode = ""
	a.mu.Lock()
	core := a.cfg.CorePath
	a.mu.Unlock()
	var locateErr error
	if core == "" {
		core, locateErr = mihomo.LocateVergeCore()
	}
	if locateErr != nil {
		return DedicatedStatus{}, locateErr
	}
	source, err := os.ReadFile(filepath.Join(dir, "clash-verge.yaml"))
	if err != nil {
		return DedicatedStatus{}, fmt.Errorf("无法读取节点来源")
	}
	interfaces, err := mihomo.PhysicalDefaultInterfaces()
	if err != nil {
		return DedicatedStatus{}, err
	}
	var lastErr error
	for _, iface := range interfaces {
		address := "127.0.0.1:0"
		if previousPort != 0 {
			address = fmt.Sprintf("127.0.0.1:%d", previousPort)
		}
		listener, e := net.Listen("tcp4", address)
		if e != nil && previousPort != 0 {
			listener, e = net.Listen("tcp4", "127.0.0.1:0")
		}
		if e != nil {
			return DedicatedStatus{}, e
		}
		port := listener.Addr().(*net.TCPAddr).Port
		listener.Close()
		if e = a.dedicated.Start(core, source, name, port, iface); e != nil {
			lastErr = e
			continue
		}
		owned := false
		for i := 0; i < 50; i++ {
			owned, e = a.dedicated.OwnsListener(uint16(port))
			if e != nil || owned {
				break
			}
			running, _ := a.dedicated.ProcessState()
			if !running {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if e == nil && owned {
			if e == nil {
				currentID, idErr := mihomo.SubscriptionID(dir)
				if idErr != nil || currentID != subscriptionID {
					_ = a.dedicated.Stop()
					return DedicatedStatus{}, fmt.Errorf("订阅在连接期间发生变化，请重新选择节点")
				}
				a.mu.Lock()
				oldNode, oldIface, oldPort := a.cfg.DedicatedNode, a.cfg.DedicatedInterface, a.cfg.DedicatedPort
				oldSubscription := a.cfg.SubscriptionID
				a.cfg.DedicatedNode = name
				a.cfg.SubscriptionID = subscriptionID
				a.cfg.DedicatedInterface = iface
				a.cfg.DedicatedPort = port
				e = a.store.Save(a.cfg)
				if e != nil {
					a.cfg.DedicatedNode = oldNode
					a.cfg.DedicatedInterface = oldIface
					a.cfg.DedicatedPort = oldPort
					a.cfg.SubscriptionID = oldSubscription
				}
				a.mu.Unlock()
				if e != nil {
					if stopErr := a.dedicated.Stop(); stopErr != nil {
						return DedicatedStatus{}, fmt.Errorf("本地配置保存失败（%w），且停止专用核心失败: %v", e, stopErr)
					}
					return DedicatedStatus{}, fmt.Errorf("本地配置保存失败: %w", e)
				}
				a.dedicatedPort = port
				a.preferredPort = port
				a.dedicatedNode = name
				a.channelStopped = false
				_, pid := a.dedicated.ProcessState()
				a.logRuntime("专用核心已启动 pid=%d port=%d", pid, port)
				return DedicatedStatus{Node: name, Port: port, PortChanged: previousPort != 0 && previousPort != port, ProcessRunning: true, ListenerOwned: true}, nil
			}
		}
		if e == nil {
			e = fmt.Errorf("专用入口未就绪")
		}
		lastErr = e
		if stopErr := a.dedicated.Stop(); stopErr != nil {
			return DedicatedStatus{}, fmt.Errorf("核心启动失败且清理失败: %w", stopErr)
		}
	}
	return DedicatedStatus{}, fmt.Errorf("专用节点无法建立可验证出口: %w", lastErr)
}

// StopDedicatedNode refuses to remove the core while a configured application
// is running; persistent network guards must be handled separately.
func (a *App) StopDedicatedNode() error {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.dedicatedMu.Lock()
	defer a.dedicatedMu.Unlock()
	if err := a.dedicated.Stop(); err != nil {
		return err
	}
	a.dedicatedPort = 0
	a.dedicatedNode = ""
	return nil
}

// GetDedicatedStatus reports current process and listener identity, not the
// protection state of any target application.
func (a *App) GetDedicatedStatus() (DedicatedStatus, error) {
	a.dedicatedMu.Lock()
	defer a.dedicatedMu.Unlock()
	running, _ := a.dedicated.ProcessState()
	status := DedicatedStatus{Node: a.dedicatedNode, Port: a.dedicatedPort, ProcessRunning: running}
	if !running || a.dedicatedPort == 0 {
		return status, nil
	}
	owned, err := a.dedicated.OwnsListener(uint16(a.dedicatedPort))
	status.ListenerOwned = owned
	return status, err
}
