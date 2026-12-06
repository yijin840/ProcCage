package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/discovery"
	"ProcCage/internal/engine"
	"ProcCage/internal/mihomo"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

// refreshDedicated observes the owned core only. It never changes system rules.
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
	clash, _ := control.ClashAlive(cfg.ClashPort)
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
		// Recheck after waiting for the core lock so a concurrent user selection
		// cannot be cleared using an older snapshot.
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
	ready := clashPresent && running && owned
	a.mu.Lock()
	if a.state.EngineAlive && !running {
		a.verifySeq.Add(1)
		a.state.Egress.Stale = a.state.Egress.IP != ""
		a.state.Egress.Status = "stale"
	}
	a.state.ClashConnected = clashPresent
	a.state.ClashPort = cfg.ClashPort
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
	a.state.NeedsScript = false
	a.state.Issues = nil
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
		a.state.GuardText = "专用通道已断开"
	case ready && node == cfg.DedicatedNode:
		a.state.Guard = channel.GuardActive
		a.state.GuardText = "专用通道已启动"
	}
	a.state.ChannelDetail = ""
	a.state.LaunchBlockReason = a.state.GuardText
	a.state.Apps = make([]AppView, 0, len(cfg.Apps))
	for _, app := range cfg.Apps {
		if app.PackageFamily == "" {
			app.PackageFamily = discovery.PackageFamily(app.ExePath)
		}
		app.ExePath = discovery.ResolvePackageEntry(app.ExePath, app.PackageFamily)
		v := AppView{Name: app.Name, ExePath: app.ExePath, PackageFamily: app.PackageFamily, Enabled: app.Enabled, Icon: a.iconForPath(app.ExePath), Action: "start"}
		switch {
		case !app.Enabled && a.nativeManaged[app.Name] != nil:
			v.StateText = "已停用，重新打开应用后生效"
		case !app.Enabled:
			v.StateText = "未启用"
		case a.nativeManaged[app.Name] != nil:
			v.StateText = "已启动，代理效果待验证"
			v.Action = "open"
		case len(engine.LivePaths([]string{app.ExePath})) > 0:
			v.StateText = "需重新启动生效"
			v.Action = "restart"
		default:
			v.StateText = "等待启动"
		}
		v.State = AppStopped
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
	clashPort := a.cfg.ClashPort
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
	if ok, _ := control.ClashAlive(clashPort); !ok {
		return a.GetState(), fmt.Errorf("Clash 连接不可用")
	}
	result, err := a.startDedicatedNode(name, true, listID)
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
		if result.PortChanged {
			a.state.LastError = "专用端口已变更，已打开的应用需要重新启动才能使用新通道"
		}
		a.pendingNode = ""
		a.state.NodePending = ""
		a.state.NodeError = ""
	}
	a.mu.Unlock()
	a.refresh()
	if err == nil {
		go a.updateEgressInfo()
	}
	return a.GetState(), err
}

// DisconnectChannel stops only our core and retains the port for reconnection.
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
	a.refresh()
	return a.GetState(), nil
}

func (a *App) ConnectChannel() (ViewState, error) {
	a.mu.Lock()
	node := a.cfg.DedicatedNode
	port := a.cfg.ClashPort
	a.mu.Unlock()
	if node == "" {
		return a.GetState(), fmt.Errorf("请先选择节点")
	}
	if alive, _ := control.ClashAlive(port); !alive {
		return a.GetState(), fmt.Errorf("Clash 连接不可用")
	}
	status, err := a.startDedicatedNode(node, false, "")
	if err != nil {
		a.refresh()
		return a.GetState(), err
	}
	if status.PortChanged {
		a.mu.Lock()
		a.state.LastError = "专用端口已变更，已打开的应用需要重新启动才能使用新通道"
		a.mu.Unlock()
	}
	a.refresh()
	go a.updateEgressInfo()
	return a.GetState(), nil
}

func (a *App) LaunchApp(name string) (ViewState, error) {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	if windows.GetCurrentProcessToken().IsElevated() {
		return a.GetState(), fmt.Errorf("请以普通用户权限运行 ProcCage 后再启动应用")
	}
	a.mu.Lock()
	var target *config.App
	for _, app := range a.cfg.Apps {
		if app.Name == name && app.Enabled {
			copy := app
			target = &copy
			break
		}
	}
	a.mu.Unlock()
	if target == nil {
		return a.GetState(), fmt.Errorf("应用不存在或未启用")
	}
	if target.PackageFamily == "" {
		target.PackageFamily = discovery.PackageFamily(target.ExePath)
	}
	target.ExePath = discovery.ResolvePackageEntry(target.ExePath, target.PackageFamily)
	alive, err := engine.LivePathsChecked([]string{target.ExePath})
	if err != nil {
		return a.GetState(), fmt.Errorf("无法确认应用是否运行：%w", err)
	}
	if len(alive) != 0 {
		return a.GetState(), fmt.Errorf("应用已运行，请先自行关闭后重新启动")
	}
	status, err := a.GetDedicatedStatus()
	if err != nil || !status.ProcessRunning || !status.ListenerOwned {
		return a.GetState(), fmt.Errorf("专用通道不可用")
	}
	proxy := fmt.Sprintf("http://127.0.0.1:%d", status.Port)
	args := []string{}
	base := strings.ToLower(filepath.Base(target.ExePath))
	if strings.Contains(base, "antigravity") || strings.Contains(base, "codex") || strings.Contains(strings.ToLower(target.Name), "codex") {
		args = append(args, "--proxy-server="+proxy)
	}
	cmd := exec.Command(target.ExePath, args...)
	cmd.Dir = filepath.Dir(target.ExePath)
	for _, e := range os.Environ() {
		key, _, _ := strings.Cut(e, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		cmd.Env = append(cmd.Env, e)
	}
	cmd.Env = append(cmd.Env, "HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy, "ALL_PROXY="+proxy, "NO_PROXY=")
	if err := cmd.Start(); err != nil {
		return a.GetState(), err
	}
	a.mu.Lock()
	a.nativeManaged[name] = cmd
	a.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		a.mu.Lock()
		if a.nativeManaged[name] == cmd {
			delete(a.nativeManaged, name)
		}
		a.mu.Unlock()
		a.refresh()
	}()
	a.refresh()
	return a.GetState(), nil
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
	close(a.stopCh)
	a.dedicatedMu.Lock()
	err := a.dedicated.Stop()
	a.dedicatedPort, a.dedicatedNode = 0, ""
	a.dedicatedMu.Unlock()
	if a.tray != nil {
		a.tray.Stop()
	}
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
	return err
}
