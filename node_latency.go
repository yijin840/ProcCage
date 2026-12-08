package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ProcCage/internal/mihomo"
)

const latencyCoreIdleTTL = 60 * time.Second

// latencyCorePool manages a single reusable multi-node Mihomo instance used
// only for concurrent node delay testing when the user's own Clash controller
// is inaccessible (e.g., Clash Verge running in Windows Service Mode).
type latencyCorePool struct {
	mu          sync.Mutex
	core        mihomo.DedicatedCore
	ctrlAddr    string
	secret      string
	sourcePath  string
	sourceMtime time.Time
	sourceSize  int64
	idleTimer   *time.Timer
}

func (p *latencyCorePool) Stop() {
	p.mu.Lock()
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.ctrlAddr = ""
	p.secret = ""
	p.sourcePath = ""
	p.sourceMtime = time.Time{}
	p.sourceSize = 0
	p.mu.Unlock()
	_ = p.core.Stop()
}

func (p *latencyCorePool) resetIdleTimerLocked() {
	if p.idleTimer != nil {
		p.idleTimer.Stop()
	}
	p.idleTimer = time.AfterFunc(latencyCoreIdleTTL, func() {
		p.Stop()
	})
}

func (p *latencyCorePool) ensure(corePath, sourcePath string) (mihomo.LocalConfig, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	info, err := os.Stat(sourcePath)
	if err != nil {
		return mihomo.LocalConfig{}, fmt.Errorf("无法读取节点来源")
	}

	running, _ := p.core.ProcessState()
	if running && p.ctrlAddr != "" &&
		p.sourcePath == sourcePath &&
		p.sourceMtime.Equal(info.ModTime()) &&
		p.sourceSize == info.Size() {
		p.resetIdleTimerLocked()
		return mihomo.LocalConfig{
			Manual:     true,
			Controller: p.ctrlAddr,
			Secret:     p.secret,
		}, nil
	}

	// Restart cleanly if stale or stopped.
	if running {
		_ = p.core.Stop()
	}
	p.ctrlAddr = ""
	p.secret = ""

	source, err := os.ReadFile(sourcePath)
	if err != nil {
		return mihomo.LocalConfig{}, fmt.Errorf("无法读取节点来源")
	}

	iface := ""
	if ifaces, e := mihomo.PhysicalDefaultInterfaces(); e == nil && len(ifaces) > 0 {
		iface = ifaces[0]
	}

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return mihomo.LocalConfig{}, fmt.Errorf("无法分配测速控制端口")
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	var secretBytes [16]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return mihomo.LocalConfig{}, fmt.Errorf("无法生成测速密钥")
	}
	secret := hex.EncodeToString(secretBytes[:])
	ctrlAddr := fmt.Sprintf("127.0.0.1:%d", port)

	cfgBytes, err := mihomo.LatencyConfig(source, ctrlAddr, secret, iface)
	if err != nil {
		return mihomo.LocalConfig{}, err
	}
	if err := p.core.StartConfig(corePath, cfgBytes); err != nil {
		return mihomo.LocalConfig{}, err
	}

	owned := false
	for i := 0; i < 40; i++ {
		owned, err = p.core.OwnsListener(uint16(port))
		if err != nil || owned {
			break
		}
		alive, _ := p.core.ProcessState()
		if !alive {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !owned {
		_ = p.core.Stop()
		return mihomo.LocalConfig{}, fmt.Errorf("测速服务未就绪")
	}

	p.ctrlAddr = ctrlAddr
	p.secret = secret
	p.sourcePath = sourcePath
	p.sourceMtime = info.ModTime()
	p.sourceSize = info.Size()
	p.resetIdleTimerLocked()

	return mihomo.LocalConfig{
		Manual:     true,
		Controller: ctrlAddr,
		Secret:     secret,
	}, nil
}

// TestNodeDelay measures a single node's latency without switching the
// dedicated channel or the user's Clash policy. It is safe for concurrent calls.
func (a *App) TestNodeDelay(name string) (int, error) {
	if strings.TrimSpace(name) == "" || isAnnouncement(name) {
		return 0, fmt.Errorf("节点不可测速")
	}
	if a.closing.Load() {
		return 0, fmt.Errorf("程序正在退出")
	}

	cfg, err := a.vergeConfig()
	if err != nil {
		return 0, err
	}
	if ms, reached, e := mihomo.NodeDelay(cfg, name); reached {
		return ms, e
	}

	// Service-owned Clash controllers are often inaccessible to standard users.
	// Reuse one lightweight multi-node Mihomo instance for concurrent testing.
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
	sourcePath := filepath.Join(base, "io.github.clash-verge-rev.clash-verge-rev", "clash-verge.yaml")

	poolCfg, err := a.latency.ensure(core, sourcePath)
	if err != nil {
		return 0, err
	}
	ms, reached, err := mihomo.NodeDelay(poolCfg, name)
	if !reached {
		a.latency.Stop()
		return 0, fmt.Errorf("测速服务连接中断")
	}
	return ms, err
}
