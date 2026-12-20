package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/discovery"
	"ProcCage/internal/engine"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/transparent"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// detectClashProxyPort dynamically resolves the daily Clash local proxy listener
// port from Clash Verge's running configuration or Windows System Proxy, never
// confusing it with the controller API address or hardcoding a fixed port.
func (a *App) detectClashProxyPort(fallback int) int {
	if vcfg, err := a.vergeConfig(); err == nil {
		if p := vcfg.ProxyPort(); p > 0 {
			return p
		}
	}
	if p := control.SystemProxyPort(); p > 0 {
		return p
	}
	return fallback
}

func resolveManagedRulePaths(apps []config.App) []string {
	var paths []string
	seen := map[string]bool{}
	for _, app := range apps {
		if !app.Enabled {
			continue
		}
		if app.PackageFamily == "" {
			app.PackageFamily = discovery.PackageFamily(app.ExePath)
		}
		app.ExePath = discovery.ResolvePackageEntry(app.ExePath, app.PackageFamily)
		// Ensure known multi-process apps (Antigravity / Codex) and directory-scanned
		// apps resolve sibling helper executables under their own install directory.
		if !app.ScanDir {
			if found, ok := discovery.Classify(app.ExePath); ok && found.ScanDir {
				app.ScanDir = true
			}
		}
		for _, p := range engine.GuardPaths(app, 3) {
			key := strings.ToLower(p)
			if !seen[key] {
				seen[key] = true
				paths = append(paths, p)
			}
		}
	}
	return paths
}

func (a *App) hasEnabledApps() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg == nil {
		return false
	}
	for _, app := range a.cfg.Apps {
		if app.Enabled {
			return true
		}
	}
	return false
}

func (a *App) isChannelReady() bool {
	a.mu.Lock()
	ready := a.state.ChannelReady
	a.mu.Unlock()
	return ready
}

func (a *App) isProxyRunning() bool {
	if a.proxyMgr == nil {
		return false
	}
	st := a.proxyMgr.Status()
	return st.HelperRunning || st.EngineStarted
}

func (a *App) syncTransparent(allowElevation bool) (transparent.Status, error) {
	if a.proxyMgr == nil || a.closing.Load() {
		return transparent.Status{}, nil
	}
	a.proxyMu.Lock()
	defer a.proxyMu.Unlock()
	if a.closing.Load() {
		return transparent.Status{}, nil
	}

	a.mu.Lock()
	if a.cfg == nil {
		a.mu.Unlock()
		return transparent.Status{}, nil
	}
	apps := append([]config.App(nil), a.cfg.Apps...)
	fallbackClashPort := a.cfg.ClashPort
	clashConnected := a.state.ClashConnected
	a.mu.Unlock()

	clashPort := a.detectClashProxyPort(fallbackClashPort)

	a.dedicatedMu.Lock()
	running, dedPID := a.dedicated.ProcessState()
	dedPort := a.dedicatedPort
	stopped := a.channelStopped
	owned := false
	if running && dedPort > 0 {
		owned, _ = a.dedicated.OwnsListener(uint16(dedPort))
	}
	a.dedicatedMu.Unlock()

	channelReady := clashConnected && running && owned && !stopped && dedPort > 0
	paths := resolveManagedRulePaths(apps)

	spec := transparent.ApplySpec{
		ClashPort: uint16(clashPort),
		Mode:      transparent.ModeBlock,
		Paths:     paths,
	}
	if channelReady {
		spec.Mode = transparent.ModeProxy
		spec.DedicatedPort = uint16(dedPort)
		spec.ExcludedPID = uint32(dedPID)
	}

	st, err := a.proxyMgr.Sync(context.Background(), spec, allowElevation)
	if err != nil && err != transparent.ErrNotElevated {
		a.logRuntime("透明代理同步失败: %v", err)
	}
	return st, err
}

// EnableTransparentProxy explicitly requests UAC elevation (when needed) and
// applies rules for all enabled applications.
func (a *App) EnableTransparentProxy() (ViewState, error) {
	_, err := a.syncTransparent(true)
	if err != nil {
		a.setError(err.Error())
	} else {
		a.setError("")
	}
	a.refresh()
	return a.GetState(), err
}

// DropResult summarizes the outcome of files dragged into the window.
type DropResult struct {
	State   ViewState `json:"state"`
	Added   int       `json:"added"`
	Message string    `json:"message"`
}

// AddDroppedPaths processes one or more .exe/.lnk file paths dropped onto the window.
func (a *App) AddDroppedPaths(paths []string) DropResult {
	var clean []string
	for _, p := range paths {
		if t := strings.TrimSpace(p); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return DropResult{State: a.GetState()}
	}
	added := 0
	var lastErr string
	for _, p := range clean {
		st := a.AddAppFromPath(p)
		if st.LastError != "" {
			lastErr = st.LastError
		} else {
			added++
		}
	}
	var msg string
	switch {
	case added > 0 && lastErr == "":
		msg = fmt.Sprintf("已添加 %d 个应用", added)
	case added > 0 && lastErr != "":
		msg = fmt.Sprintf("已添加 %d 个应用（部分跳过：%s）", added, lastErr)
	case lastErr != "":
		msg = lastErr
	}
	return DropResult{State: a.GetState(), Added: added, Message: msg}
}

// refreshDedicated observes the owned core and reconciles transparent proxy state
// without ever popping a background UAC prompt.
func (a *App) refreshDedicated() {
	if a.closing.Load() {
		return
	}
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	a.mu.Lock()
	if a.cfg == nil {
		a.mu.Unlock()
		return
	}
	cfg := *a.cfg
	cfg.Apps = append([]config.App(nil), a.cfg.Apps...)
	wasClash := a.state.ClashConnected
	a.mu.Unlock()

	clashPort := a.detectClashProxyPort(cfg.ClashPort)
	if clashPort > 0 && clashPort != cfg.ClashPort {
		a.mu.Lock()
		if a.cfg != nil {
			a.cfg.ClashPort = clashPort
		}
		a.mu.Unlock()
		cfg.ClashPort = clashPort
	}

	clash, _ := control.ClashAlive(clashPort)
	if clash {
		a.clashFailures = 0
	} else {
		a.clashFailures++
	}
	clashPresent := clash || (wasClash && a.clashFailures < 3)
	var profileID string
	var profileErr error
	if cfg.DedicatedNode != "" {
		profileID, profileErr = a.subscriptionID()
		if profileErr != nil {
			a.subscriptionFailures++
		} else {
			a.subscriptionFailures = 0
		}
	} else {
		a.subscriptionFailures = 0
	}
	a.dedicatedMu.Lock()
	if cfg.DedicatedNode != "" && profileErr == nil && (cfg.SubscriptionID == "" || cfg.SubscriptionID != profileID) {
		currentID, err := a.subscriptionID()
		a.mu.Lock()
		changed := err == nil && currentID == profileID && a.cfg.DedicatedNode == cfg.DedicatedNode && a.cfg.SubscriptionID == cfg.SubscriptionID
		a.mu.Unlock()
		if changed {
			stopErr := a.dedicated.Stop()
			a.dedicatedPort, a.dedicatedNode = 0, ""
			a.mu.Lock()
			a.verifySeq.Add(1)
			a.cfg.DedicatedNode, a.cfg.SubscriptionID = "", ""
			a.pendingNode, a.nodeListSubscriptionID = "", ""
			a.state.NodePending = ""
			a.state.NodeMembers = nil
			a.state.Egress = EgressView{}
			a.state.LastError = "Clash 订阅已变化或来源未确认，请重新选择节点"
			if stopErr != nil {
				a.state.LastError = "专用核心清理失败：" + stopErr.Error()
			}
			if err := a.store.Save(a.cfg); err != nil {
				a.state.LastError = "保存订阅状态失败：" + err.Error()
			}
			cfg = *a.cfg
			cfg.Apps = append([]config.App(nil), a.cfg.Apps...)
			a.mu.Unlock()
		}
	}
	if cfg.DedicatedNode != "" && a.subscriptionFailures >= 3 {
		_ = a.dedicated.Stop()
		a.dedicatedPort, a.dedicatedNode = 0, ""
	}
	if !clashPresent {
		running, _ := a.dedicated.ProcessState()
		if running {
			a.mu.Lock()
			a.verifySeq.Add(1)
			a.state.Egress.Stale = a.state.Egress.IP != ""
			a.state.Egress.Status = "stale"
			a.mu.Unlock()
		}
		_ = a.dedicated.Stop()
		a.dedicatedPort, a.dedicatedNode = 0, ""
	}
	running, _ := a.dedicated.ProcessState()
	port, node := a.dedicatedPort, a.dedicatedNode
	stopped := a.channelStopped
	owned := false
	if running && port != 0 {
		owned, _ = a.dedicated.OwnsListener(uint16(port))
	}
	a.dedicatedMu.Unlock()
	ready := clashPresent && running && owned && !stopped

	// Update clash connection fact before syncing transparent proxy so ModeBlock is
	// immediately applied if Clash has fully exited.
	a.mu.Lock()
	a.state.ClashConnected = clashPresent
	a.mu.Unlock()

	proxySt, _ := a.syncTransparent(false)

	a.mu.Lock()
	if a.state.EngineAlive && !running {
		a.verifySeq.Add(1)
		a.state.Egress.Stale = a.state.Egress.IP != ""
		a.state.Egress.Status = "stale"
	}
	a.state.ClashConnected = clashPresent
	a.state.ClashPort = clashPort
	a.state.ConnectMode = cfg.ConnectMode
	a.state.ControllerAddr = cfg.ControllerAddr
	a.state.NodeSelected = cfg.DedicatedNode
	a.state.ActiveNode = ""
	if ready {
		a.state.ActiveNode = node
	}
	a.state.CorePath = cfg.CorePath
	a.state.EgressService = cfg.EgressService
	a.state.NodePort = port
	a.state.ChannelReady = ready
	a.state.ChannelStopped = stopped
	a.state.EngineAlive = running
	a.state.ProxyActive = proxySt.EngineStarted
	a.state.ProxyNeedsAuth = proxySt.NeedsElevation
	a.state.ProxyError = proxySt.LastError
	a.state.GuardRules = proxySt.ActiveRules
	a.state.NeedsScript = false
	a.state.Issues = nil
	a.state.GuardErrorText = ""
	a.state.Guard = channel.GuardError
	a.state.GuardText = "专用通道不可用"
	switch {
	case !clashPresent:
		a.state.GuardText = "Clash 未运行或连接不可用"
	case cfg.DedicatedNode != "" && a.subscriptionFailures >= 3:
		a.state.GuardText = "无法确认 Clash 订阅"
	case cfg.DedicatedNode == "":
		a.state.GuardText = "未选择节点"
	case stopped:
		a.state.Guard = channel.GuardBlocking
		a.state.GuardText = "专用通道已断开"
	case ready && node == cfg.DedicatedNode:
		a.state.Guard = channel.GuardActive
		a.state.GuardText = "专用通道已连接"
	default:
		a.state.Guard = channel.GuardBlocking
		a.state.GuardText = "专用通道未连接"
	}
	a.state.ChannelDetail = ""
	a.state.LaunchBlockReason = a.state.GuardText
	a.state.Apps = make([]AppView, 0, len(cfg.Apps))
	for _, app := range cfg.Apps {
		if app.PackageFamily == "" {
			app.PackageFamily = discovery.PackageFamily(app.ExePath)
		}
		app.ExePath = discovery.ResolvePackageEntry(app.ExePath, app.PackageFamily)
		v := AppView{
			Name:          app.Name,
			ExePath:       app.ExePath,
			PackageFamily: app.PackageFamily,
			Enabled:       app.Enabled,
			Icon:          a.iconForPath(app.ExePath),
		}
		switch {
		case !app.Enabled:
			v.State = AppStopped
			v.StateText = "未启用"
		case !proxySt.EngineStarted && !ready:
			v.State = AppUnmanaged
			v.StateText = "待连接生效"
		case !proxySt.EngineStarted:
			v.State = AppUnmanaged
			v.StateText = "需管理员权限"
		case ready:
			v.State = AppIsolated
			v.StateText = "代理生效中"
		case stopped:
			v.State = AppBlocked
			v.StateText = "已阻断 · 通道已断开"
		default:
			v.State = AppBlocked
			v.StateText = "已阻断 · 通道不可用"
		}
		a.state.Apps = append(a.state.Apps, v)
	}
	a.mu.Unlock()
	a.notifyFrontend()
}

func (a *App) refreshNodeGroup() {
	id, err := a.subscriptionID()
	if err != nil {
		a.mu.Lock()
		a.nodeListSubscriptionID = ""
		a.state.NodeError = err.Error()
		a.mu.Unlock()
		return
	}
	nodes, err := a.AvailableDedicatedNodes()
	if err == nil {
		if current, e := a.subscriptionID(); e != nil || current != id {
			err = fmt.Errorf("订阅已变化，请刷新节点列表")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.NodeMembers = nil
	if err != nil {
		a.nodeListSubscriptionID = ""
		a.state.NodeError = err.Error()
		return
	}
	a.nodeListSubscriptionID = id
	for _, n := range nodes {
		if !isAnnouncement(n.Name) {
			a.state.NodeMembers = append(a.state.NodeMembers, n.Name)
		}
	}
	a.state.NodeSelected = a.cfg.DedicatedNode
	a.state.NodeError = ""
}

func currentSubscriptionID() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("无法读取 Clash 订阅信息")
	}
	return mihomo.SubscriptionID(filepath.Join(base, "io.github.clash-verge-rev.clash-verge-rev"))
}

func (a *App) subscriptionID() (string, error) {
	if a.subscriptionLookup != nil {
		return a.subscriptionLookup()
	}
	return currentSubscriptionID()
}

func isAnnouncement(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	for _, phrase := range []string{"剩余流量", "套餐到期", "距离下次重置", "距下次重置", "下次重置时间", "http://", "https://", "感到卡顿请切换"} {
		if strings.Contains(s, phrase) {
			return true
		}
	}
	return false
}

func (a *App) logRuntime(format string, args ...interface{}) {
	dir := filepath.Join(a.cfgDir, "logs")
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "proccage.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, format+"\n", args...)
}

func (a *App) OpenLogDir() {
	dir := filepath.Join(a.cfgDir, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		a.setError("无法打开日志目录")
		return
	}
	_ = execStartExplorer(dir)
}

func (a *App) ApplyNode() (ViewState, error) {
	a.mu.Lock()
	name := a.pendingNode
	previousNode := a.cfg.DedicatedNode
	listID := a.nodeListSubscriptionID
	fallbackPort := a.cfg.ClashPort
	a.verifySeq.Add(1)
	a.state.Egress.Stale = a.state.Egress.IP != ""
	a.state.Egress.Status = "stale"
	a.state.Egress.VerifyError = ""
	a.mu.Unlock()
	if name == "" {
		return a.GetState(), fmt.Errorf("请选择节点")
	}
	currentID, idErr := a.subscriptionID()
	if idErr != nil || listID == "" || listID != currentID {
		return a.GetState(), fmt.Errorf("订阅已变化，请刷新节点列表后重新选择")
	}
	clashPort := a.detectClashProxyPort(fallbackPort)
	if ok, _ := control.ClashAlive(clashPort); !ok {
		return a.GetState(), fmt.Errorf("Clash 连接不可用")
	}
	_, err := a.startDedicatedNode(name, true, listID)
	a.mu.Lock()
	if err != nil {
		a.state.NodeError = err.Error()
	} else {
		if previousNode != name {
			a.state.Egress.Baseline = ""
			a.state.Egress.Changed = false
			a.state.Egress.IP = ""
			a.state.Egress.Stale = false
		}
		a.pendingNode = ""
		a.state.NodePending = ""
		a.state.NodeError = ""
		a.state.ClashConnected = true
	}
	a.mu.Unlock()
	if err == nil {
		if _, syncErr := a.syncTransparent(a.hasEnabledApps()); syncErr != nil && !errors.Is(syncErr, transparent.ErrNotElevated) && !errors.Is(syncErr, transparent.ErrUACDenied) {
			a.setError(syncErr.Error())
		}
	}
	a.refresh()
	if err == nil {
		go a.updateEgressInfo()
	}
	return a.GetState(), err
}

// DisconnectChannel stops only our dedicated core and keeps transparent rules
// active in BLOCK mode so managed apps never silently fall back.
func (a *App) DisconnectChannel() (ViewState, error) {
	a.mu.Lock()
	a.verifySeq.Add(1)
	a.state.Egress.Stale = a.state.Egress.IP != ""
	a.state.Egress.Status = "stale"
	a.mu.Unlock()
	if err := a.StopDedicatedNode(); err != nil {
		return a.GetState(), err
	}
	a.dedicatedMu.Lock()
	a.channelStopped = true
	a.dedicatedMu.Unlock()
	_, _ = a.syncTransparent(false)
	a.refresh()
	return a.GetState(), nil
}

func (a *App) ConnectChannel() (ViewState, error) {
	a.mu.Lock()
	node := a.cfg.DedicatedNode
	fallbackPort := a.cfg.ClashPort
	a.mu.Unlock()
	if node == "" {
		return a.GetState(), fmt.Errorf("请先选择节点")
	}
	clashPort := a.detectClashProxyPort(fallbackPort)
	if alive, _ := control.ClashAlive(clashPort); !alive {
		return a.GetState(), fmt.Errorf("Clash 连接不可用")
	}
	if _, err := a.startDedicatedNode(node, false, ""); err != nil {
		a.refresh()
		return a.GetState(), err
	}
	a.mu.Lock()
	a.state.ClashConnected = true
	a.state.LastError = ""
	a.mu.Unlock()
	if _, syncErr := a.syncTransparent(a.hasEnabledApps()); syncErr != nil && !errors.Is(syncErr, transparent.ErrNotElevated) && !errors.Is(syncErr, transparent.ErrUACDenied) {
		a.setError(syncErr.Error())
	}
	a.refresh()
	go a.updateEgressInfo()
	return a.GetState(), nil
}

// LaunchApp is retired: ProcCage manages network traffic transparently without
// acting as an application launcher.
func (a *App) LaunchApp(name string) (ViewState, error) {
	return a.GetState(), fmt.Errorf("ProcCage 已采用透明代理，无需从此启动应用，请按原有方式直接打开")
}

func (a *App) StopApp(name string) (ViewState, error) {
	return a.ToggleApp(name, false), nil
}

func (a *App) SetConfig(patch map[string]interface{}) ViewState {
	a.mu.Lock()
	if v, ok := patch["connect_mode"].(string); ok && (v == config.ModeAuto || v == config.ModeManual) {
		a.cfg.ConnectMode = v
	}
	if v, ok := patch["controller_addr"].(string); ok {
		a.cfg.ControllerAddr = strings.TrimSpace(v)
	}
	if v, ok := patch["controller_secret"].(string); ok {
		a.cfg.ControllerSecret = v
	}
	if v, ok := patch["core_path"].(string); ok {
		a.cfg.CorePath = strings.TrimSpace(v)
	}
	if v, ok := patch["egress_service"].(string); ok {
		switch v {
		case "auto", "ipinfo.io", "1.1.1.1", "ifconfig.me", "icanhazip.com":
			a.cfg.EgressService = v
		}
	}
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败：" + err.Error()
	}
	a.mu.Unlock()
	a.refresh()
	return a.GetState()
}

func (a *App) Quit() error      { return a.shutdown() }
func (a *App) ForceQuit() error { return a.shutdown() }
func (a *App) shutdown() error {
	if !a.closing.CompareAndSwap(false, true) {
		return nil
	}
	return a.finishShutdown()
}
func (a *App) finishShutdown() error {
	close(a.stopCh)
	var proxyErr error
	if a.proxyMgr != nil {
		proxyErr = a.proxyMgr.Close()
	}
	a.latency.Stop()
	a.dedicatedMu.Lock()
	coreErr := a.dedicated.Stop()
	a.dedicatedPort, a.dedicatedNode = 0, ""
	a.dedicatedMu.Unlock()
	if proxyErr == nil && coreErr == nil {
		a.installPending()
	}
	if a.tray != nil {
		a.tray.Stop()
	}
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
	if coreErr != nil {
		return coreErr
	}
	return proxyErr
}
