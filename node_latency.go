package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"ProcCage/internal/mihomo"
	"golang.org/x/net/proxy"
)

// TestNodeDelay measures the manually selected node; it never switches the
// dedicated channel or the user's Clash policy.
func (a *App) TestNodeDelay(name string) (int, error) {
	nodes, err := a.AvailableDedicatedNodes()
	if err != nil {
		return 0, err
	}
	found := false
	for _, n := range nodes {
		if n.Name == name && !isAnnouncement(name) {
			found = true
			break
		}
	}
	if !found {
		return 0, fmt.Errorf("节点不存在，请刷新列表")
	}
	cfg, err := a.vergeConfig()
	if err != nil {
		return 0, err
	}
	if ms, reached, e := mihomo.NodeDelay(cfg, name); reached {
		return ms, e
	}

	// A service-owned controller can be inaccessible to an ordinary user. Use
	// the same isolated single-node core as the product for this one test.
	a.mu.Lock()
	core := a.cfg.CorePath
	a.mu.Unlock()
	if core == "" {
		core, err = mihomo.LocateVergeCore()
		if err != nil {
			return 0, err
		}
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return 0, fmt.Errorf("无法读取节点来源")
	}
	source, err := os.ReadFile(filepath.Join(base, "io.github.clash-verge-rev.clash-verge-rev", "clash-verge.yaml"))
	if err != nil {
		return 0, fmt.Errorf("无法读取节点来源")
	}
	ifaces, err := mihomo.PhysicalDefaultInterfaces()
	if err != nil {
		return 0, err
	}
	var lastErr error
	for _, iface := range ifaces {
		listener, e := net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			return 0, e
		}
		port := listener.Addr().(*net.TCPAddr).Port
		listener.Close()
		var coreProcess mihomo.DedicatedCore
		if e = coreProcess.Start(core, source, name, port, iface); e != nil {
			return 0, e
		}
		owned := false
		for i := 0; i < 40; i++ {
			owned, e = coreProcess.OwnsListener(uint16(port))
			if e != nil || owned {
				break
			}
			running, _ := coreProcess.ProcessState()
			if !running {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !owned {
			_ = coreProcess.Stop()
			lastErr = fmt.Errorf("测速服务未就绪")
			continue
		}
		dialer, e := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", port), nil, proxy.Direct)
		if e != nil {
			_ = coreProcess.Stop()
			return 0, fmt.Errorf("无法创建测速连接")
		}
		transport := &http.Transport{Dial: dialer.Dial, Proxy: nil}
		client := &http.Client{Transport: transport, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("测速服务重定向") }}
		start := time.Now()
		resp, e := client.Get("https://www.gstatic.com/generate_204")
		elapsed := int(time.Since(start).Milliseconds())
		if resp != nil {
			resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				e = fmt.Errorf("测速服务不可用")
			}
		}
		transport.CloseIdleConnections()
		if stopErr := coreProcess.Stop(); stopErr != nil {
			return 0, fmt.Errorf("测速进程清理失败")
		}
		if e == nil {
			if elapsed < 1 {
				elapsed = 1
			}
			return elapsed, nil
		}
		lastErr = fmt.Errorf("测速超时或节点不可用")
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用网络接口")
	}
	return 0, lastErr
}
