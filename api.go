package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/discovery"
	"ProcCage/internal/engine"
	"ProcCage/internal/launcher"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/transparent"
	"ProcCage/internal/winexec"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// anyProcessRunning reports whether any of the application's process names is
// live. It matches by name because a user-started instance has a different pid
// from any handle ProcCage may hold.
func anyProcessRunning(app config.App) bool {
	names := make([]string, 0, len(app.Processes)+1)
	names = append(names, app.Processes...)
	if app.ExePath != "" {
		names = append(names, filepath.Base(app.ExePath))
	}
	lower := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n != "" {
			lower[strings.ToLower(n)] = true
		}
	}
	if len(lower) == 0 {
		return false
	}
	return engine.CountRunning(lower) > 0
}

// readManagedGroup reads the dedicated group through the configured controller.
func (a *App) readManagedGroup() (*mihomo.Group, error) {
	cfg, err := a.vergeConfig()
	if err != nil {
		return nil, err
	}
	return mihomo.ManagedGroup(cfg)
}

// ToggleApp enables or disables an application and immediately applies or
// revokes its proxy rules without restarting the application.
func (a *App) ToggleApp(name string, enabled bool) ViewState {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.mu.Lock()
	foundIdx := -1
	prevEnabled := false
	for i := range a.cfg.Apps {
		if a.cfg.Apps[i].Name == name {
			foundIdx = i
			prevEnabled = a.cfg.Apps[i].Enabled
			a.cfg.Apps[i].Enabled = enabled
			break
		}
	}
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
		a.mu.Unlock()
		return a.GetState()
	}
	a.state.LastError = ""
	a.mu.Unlock()

	allowElev := enabled && (a.isChannelReady() || a.isProxyRunning())
	if _, err := a.syncTransparent(allowElev); err != nil {
		switch {
		case errors.Is(err, transparent.ErrNotElevated):
			// Channel is not connected yet; keep enabled state quietly until the user connects.
		case errors.Is(err, transparent.ErrUACDenied):
			if enabled && foundIdx >= 0 {
				a.mu.Lock()
				if foundIdx < len(a.cfg.Apps) && a.cfg.Apps[foundIdx].Name == name {
					a.cfg.Apps[foundIdx].Enabled = prevEnabled
					_ = a.store.Save(a.cfg)
				}
				a.mu.Unlock()
			}
			a.setError(err.Error())
		default:
			if enabled {
				a.setError(err.Error())
			}
		}
	}
	a.refresh()
	return a.GetState()
}

// AddAppFromPath adds an application from a dropped or picked .exe or .lnk path.
func (a *App) AddAppFromPath(path string) ViewState {
	return a.AddApp("", path, true)
}

// AddApp adds an application, saves configuration, and applies proxy rules when
// the dedicated channel or proxy helper is active. Adding an app is never
// blocked or polluted by un-elevated state when the channel is not yet connected.
func (a *App) AddApp(name, exePath string, scanDir bool) ViewState {
	exePath = strings.TrimSpace(exePath)
	if exePath == "" {
		a.setError("请选择有效的应用程序路径")
		return a.GetState()
	}
	if strings.EqualFold(filepath.Ext(exePath), ".lnk") {
		resolved, err := discovery.ResolveShortcutTarget(exePath)
		if err != nil {
			a.setError(err.Error())
			return a.GetState()
		}
		if strings.TrimSpace(name) == "" {
			name = strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))
		}
		exePath = resolved
	}
	if !strings.EqualFold(filepath.Ext(exePath), ".exe") {
		a.setError("仅支持添加 .exe 程序或指向 .exe 的 .lnk 快捷方式")
		return a.GetState()
	}
	info, err := os.Stat(exePath)
	if err != nil || info.IsDir() {
		a.setError("应用路径不存在或不是可执行文件")
		return a.GetState()
	}
	exePath = filepath.Clean(exePath)

	// PC-09: a shared interpreter cannot be managed as an application.
	if engine.IsSharedTool(exePath) {
		a.setError(fmt.Sprintf("%s 是共享工具（可能被多个程序使用），不能作为受管应用添加。请选择该程序自己的可执行文件。", filepath.Base(exePath)))
		return a.GetState()
	}

	name = strings.TrimSpace(name)
	stem := strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))
	family := discovery.PackageFamily(exePath)
	if found, ok := discovery.Classify(exePath); ok {
		if found.PackageFamily != "" {
			exePath, name, family = found.ExePath, found.Name, found.PackageFamily
		} else if name == "" || strings.EqualFold(name, stem) {
			name = found.Name
		}
		if found.ScanDir {
			scanDir = true
		}
	}
	if name == "" || strings.EqualFold(name, stem) {
		if friendly := discovery.DisplayName(exePath); friendly != "" {
			name = friendly
		}
	}
	if name == "" {
		name = stem
	}
	// Always scan the application's own directory (excluding shared tools) so
	// dedicated helper processes (such as Antigravity language_server.exe or
	// Codex resources\codex.exe) are covered by full path automatically.
	scanDir = true
	procs := engine.ScanProcesses(exePath, 3)

	a.mu.Lock()
	for _, existing := range a.cfg.Apps {
		existingFamily := existing.PackageFamily
		if existingFamily == "" {
			existingFamily = discovery.PackageFamily(existing.ExePath)
		}
		if strings.EqualFold(existing.ExePath, exePath) || (family != "" && strings.EqualFold(existingFamily, family)) {
			a.state.LastError = "该应用已在列表中"
			a.mu.Unlock()
			return a.GetState()
		}
		if strings.EqualFold(existing.Name, name) {
			a.state.LastError = "已有同名应用，请选择可区分的名称"
			a.mu.Unlock()
			return a.GetState()
		}
	}
	a.cfg.Apps = append(a.cfg.Apps, config.App{
		Name: name, ExePath: exePath, PackageFamily: family, Enabled: true, ScanDir: scanDir, Processes: procs,
	})
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
		a.mu.Unlock()
		return a.GetState()
	}
	a.state.LastError = ""
	a.mu.Unlock()
	if _, err := a.syncTransparent(a.isChannelReady()); err != nil && !errors.Is(err, transparent.ErrNotElevated) && !errors.Is(err, transparent.ErrUACDenied) {
		a.setError(err.Error())
	}
	a.refresh()
	return a.GetState()
}

// RemoveApp removes an application and immediately revokes its proxy rules
// without closing or disturbing the running application.
func (a *App) RemoveApp(name string) (ViewState, error) {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()

	a.mu.Lock()
	out := a.cfg.Apps[:0]
	for _, app := range a.cfg.Apps {
		if app.Name != name {
			out = append(out, app)
		}
	}
	a.cfg.Apps = out
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
		a.mu.Unlock()
		return a.GetState(), err
	}
	a.state.LastError = ""
	a.mu.Unlock()
	if _, err := a.syncTransparent(false); err != nil && !errors.Is(err, transparent.ErrNotElevated) {
		a.setError(err.Error())
	}
	a.refresh()
	return a.GetState(), nil
}

func ensureAppStopped(app config.App) error {
	alive, err := engine.LivePathsChecked(engine.GuardPaths(app, 3))
	if err != nil {
		return fmt.Errorf("无法确认 %s 的进程状态，已保留防护: %w", app.Name, err)
	}
	if len(alive) > 0 {
		return fmt.Errorf("%s 或其辅助进程仍在运行，请先正常关闭后再移除或停用", app.Name)
	}
	return nil
}

// gracefulStop requests a normal close and waits for the process to exit.
//
// It returns whether the process is gone. A process without a message pump, or
// one showing a "save changes?" dialog, will not exit within the window - and
// that is reported rather than worked around with a kill.
func (a *App) gracefulStop(proc *launcher.Process) bool {
	pid := proc.PID()
	if pid <= 0 {
		return true
	}
	engine.RequestGracefulStop(uint32(pid))
	return engine.WaitForExit(uint32(pid), gracefulStopTimeout)
}

// PickExe 使用原生文件对话框，返回真实绝对路径（支持 .exe 与 .lnk 快捷方式）。
func (a *App) PickExe() (string, error) {
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title:   "选择应用程序或快捷方式",
		Filters: []runtime.FileFilter{{DisplayName: "应用程序与快捷方式 (*.exe;*.lnk)", Pattern: "*.exe;*.lnk"}},
	})
}

// ScanPreview 预览扫描到的进程（添加页用）
func (a *App) ScanPreview(exePath string, scanDir bool) []string {
	if !scanDir {
		return []string{filepath.Base(exePath)}
	}
	return engine.ScanProcesses(exePath, 3)
}

// DiscoveredApps lists applications found by the existing process scan, so the
// add page can offer them instead of forcing a file dialog.
func (a *App) DiscoveredApps() []AppView {
	var out []AppView
	for _, app := range discoveryRunning() {
		out = append(out, AppView{
			Name:          app.Name,
			ExePath:       app.ExePath,
			PackageFamily: app.PackageFamily,
			Enabled:       true,
			// The add page shows the real icon so a discovered row is
			// recognisable at a glance, the same way the managed list does.
			Icon: a.iconForPath(app.ExePath),
		})
	}
	return out
}

// ---- launch gate ----

// LaunchApp starts a configured application with the hook already loaded.
//
// The gate is synchronous and ordered, because each step depends on the one
// before it. If any step fails the launch is refused outright: an application
// that runs without the hook and without guard rules would be a direct
// connection, which is the failure this product exists to prevent.
func (a *App) legacyLaunchApp(name string) (ViewState, error) {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()

	if a.launcher == nil {
		return a.GetState(), fmt.Errorf("未找到 bin/hook64.dll，无法启动受管应用")
	}

	a.mu.Lock()
	var target *config.App
	for i := range a.cfg.Apps {
		if a.cfg.Apps[i].Name == name && a.cfg.Apps[i].Enabled {
			cp := a.cfg.Apps[i]
			target = &cp
			break
		}
	}
	hosted := a.managed[name] != nil
	a.mu.Unlock()
	if target == nil {
		return a.GetState(), fmt.Errorf("应用不存在或未启用: %s", name)
	}
	if hosted {
		return a.GetState(), fmt.Errorf("%s 已在受管运行中", name)
	}
	if _, err := os.Stat(target.ExePath); err != nil {
		return a.GetState(), fmt.Errorf("应用路径不可用: %w", err)
	}

	// An instance the user started before ProcCage has no hook. Starting a
	// second copy would either be absorbed by the app's own single-instance
	// handling (and the guarded process would exit immediately) or run a second
	// copy that the user did not ask for. Neither is acceptable, so the launch
	// is refused and reported as unmanaged.
	if anyProcessRunning(*target) {
		a.mu.Lock()
		a.state.LastError = fmt.Sprintf("%s 已有未受管实例在运行。请先保存工作，正常关闭该应用，再通过 ProcCage 启动。", name)
		a.mu.Unlock()
		a.refresh()
		return a.GetState(), fmt.Errorf("%s 运行中 · 未受管，请先关闭后重启", name)
	}

	// The gate is a single decision, not a second copy of one.
	//
	// LaunchApp used to re-derive its own conditions, which is how it drifted
	// from what the UI showed and from what reconcile enforced. It now runs the
	// same reconcile the poll runs and reads the result, so there is exactly one
	// definition of "may this launch". The only extra step here is a *fresh*
	// egress measurement: a cached sample could be minutes old, and the point of
	// the gate is to describe the network as it is at this moment.
	if err := a.verifyChannelForLaunch(); err != nil {
		return a.GetState(), err
	}

	proc, err := a.launcher.Start(target.ExePath, nil)
	if err != nil {
		a.setError(err.Error())
		return a.GetState(), err
	}

	a.mu.Lock()
	a.managed[name] = proc
	a.state.LastError = ""
	a.mu.Unlock()

	go func() {
		proc.Wait()
		a.mu.Lock()
		if a.managed[name] == proc {
			delete(a.managed, name)
		}
		a.mu.Unlock()
		a.refresh()
	}()

	a.refresh()
	return a.GetState(), nil
}

// currentClashPort reads the configured Clash port under the lock.
func (a *App) currentClashPort() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.ClashPort
}

// StopApp asks a managed application to close.
//
// It never force-kills and never kills an unmanaged process. The 5-second
// timeout followed by proc.Kill() that used to live here meant a "stop" click
// could silently destroy unsaved work; a process that does not close is now
// reported back to the user, who can save and close it themselves.
func (a *App) legacyStopApp(name string) (ViewState, error) {
	a.mu.Lock()
	proc := a.managed[name]
	a.mu.Unlock()
	if proc == nil {
		return a.GetState(), nil
	}

	if !a.gracefulStop(proc) {
		return a.GetState(), fmt.Errorf("%s 尚未退出（可能在等待保存确认）。请保存工作并正常关闭后重试。", name)
	}

	a.mu.Lock()
	delete(a.managed, name)
	a.mu.Unlock()
	a.reconcile()
	return a.GetState(), nil
}

// RunningApps lists the applications ProcCage is currently hosting.
func (a *App) RunningApps() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, 0, len(a.managed))
	for name := range a.managed {
		out = append(out, name)
	}
	return out
}

// ---- nodes ----

// AvailableDedicatedNodes reads node names without exporting credentials.
// A returned node is a candidate, not proof that it is reachable or protected.
func (a *App) AvailableDedicatedNodes() ([]mihomo.Node, error) {
	cfg, err := a.vergeConfig()
	if err != nil {
		return nil, err
	}
	return mihomo.ListNodes(cfg)
}

// RememberDedicatedNode persists the requested node only. It does not switch
// an active core or claim that any application is protected by that node.
func (a *App) RememberDedicatedNode(name string) error {
	id, err := a.subscriptionID()
	if err != nil {
		return err
	}
	nodes, err := a.AvailableDedicatedNodes()
	if err != nil {
		return err
	}
	found := false
	for _, node := range nodes {
		if node.Name == name {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("指定节点不可用")
	}
	if current, e := a.subscriptionID(); e != nil || current != id {
		return fmt.Errorf("订阅已变化，请刷新节点列表")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.configBroken {
		return fmt.Errorf("配置异常，拒绝保存节点")
	}
	old := a.cfg.DedicatedNode
	oldID := a.cfg.SubscriptionID
	a.cfg.DedicatedNode = name
	a.cfg.SubscriptionID = id
	if err = a.store.Save(a.cfg); err != nil {
		a.cfg.DedicatedNode = old
		a.cfg.SubscriptionID = oldID
		return fmt.Errorf("保存节点失败: %w", err)
	}
	return nil
}

// GetNodeGroup re-reads the dedicated group and publishes it.
func (a *App) GetNodeGroup() ViewState {
	a.refreshNodeGroup()
	return a.GetState()
}

func (a *App) legacyRefreshNodeGroup() {
	group, err := a.readManagedGroup()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.state.NodeError = err.Error()
		a.state.NodeMembers = []string{}
		a.state.NodeSelected = ""
		return
	}
	members := append([]string{}, group.All...)
	a.state.NodeMembers = members
	a.state.NodeSelected = group.Current
	a.state.NodeError = ""
}

// SelectNode only marks a node as pending. Applying it is a separate action so
// a single click cannot move live traffic.
func (a *App) SelectNode(name string) ViewState {
	name = strings.TrimSpace(name)
	if name == "" {
		return a.GetState()
	}
	a.mu.Lock()
	members := append([]string{}, a.state.NodeMembers...)
	a.mu.Unlock()
	if len(members) > 0 {
		found := false
		for _, m := range members {
			if m == name {
				found = true
				break
			}
		}
		if !found {
			a.mu.Lock()
			a.state.NodeError = "节点列表中没有该节点，请刷新后重试"
			a.mu.Unlock()
			return a.GetState()
		}
	}
	a.mu.Lock()
	a.pendingNode = name
	a.state.NodePending = name
	a.state.NodeError = ""
	a.mu.Unlock()
	a.notifyFrontend()
	return a.GetState()
}

// ApplyNode performs the actual switch.
//
// Order is the safety property: pause the channel and drop live connections
// first, switch the group, verify the new channel, and only then resume. Doing
// it the other way round would let connections keep leaving through the node
// the user just replaced.
func (a *App) legacyApplyNode() (ViewState, error) {
	a.switching.Store(true)
	defer a.switching.Store(false)

	a.mu.Lock()
	name := a.pendingNode
	a.mu.Unlock()
	if name == "" {
		return a.GetState(), fmt.Errorf("未选择要应用的节点")
	}

	// 1. Pause and drop. gateOpen is cleared with it: reconcile only acts on a
	// transition, so leaving the flag set would mean the gate is never reopened
	// once the switch succeeds.
	a.pauseRelay()
	a.mu.Lock()
	a.gateOpen = false
	a.mu.Unlock()
	a.verifySeq.Add(1)

	cfg, err := a.vergeConfig()
	if err != nil {
		a.mu.Lock()
		a.state.NodeError = err.Error()
		a.mu.Unlock()
		// Reconcile instead of resuming outright: if a conflict is in force the
		// channel must stay paused, and only reconcile knows that.
		a.reconcile()
		return a.GetState(), err
	}
	// 2. Switch inside the dedicated group only.
	if err := mihomo.SelectNode(cfg, name); err != nil {
		a.mu.Lock()
		a.state.NodeError = err.Error()
		a.mu.Unlock()
		a.reconcile()
		return a.GetState(), err
	}

	a.mu.Lock()
	a.state.NodeSelected = name
	a.state.NodePending = ""
	a.pendingNode = ""
	a.state.NodeError = ""
	a.mu.Unlock()

	// 3. Read the node back. A switch the core ignored must not be reported as
	// applied, and an unconfirmed switch keeps the channel paused.
	group, gerr := a.readManagedGroup()
	if gerr != nil || !strings.EqualFold(group.Current, name) {
		a.mu.Lock()
		a.state.NodeError = "切换后无法确认节点已生效，保持阻断"
		a.mu.Unlock()
		a.reconcile()
		return a.GetState(), fmt.Errorf("切换后无法确认节点已生效")
	}

	// 4. Measure the new exit through the dedicated channel before letting
	// anything through. This is the step that makes the switch meaningful: the
	// node name changing proves the group moved, not that traffic now leaves
	// from somewhere else. A failed measurement leaves the channel paused.
	port := a.channelTarget()
	if port == 0 {
		a.mu.Lock()
		a.state.NodeError = "切换后专用入口不可用，保持阻断"
		a.mu.Unlock()
		a.reconcile()
		return a.GetState(), fmt.Errorf("切换后专用入口不可用")
	}
	info, probeErr := control.ProbeEgress(port)
	if probeErr != nil {
		a.mu.Lock()
		a.state.NodeError = "切换后出口验证失败，保持阻断"
		// The cached exit now describes the previous node.
		a.state.Egress.Stale = true
		a.state.Egress.VerifyError = probeErr.Error()
		a.mu.Unlock()
		a.reconcile()
		return a.GetState(), fmt.Errorf("切换后出口验证失败: %w", probeErr)
	}

	// 5. Publish the confirmed new exit and re-baseline the lock, then reconcile
	// to reopen the gate. The lock follows a switch the user performed
	// deliberately: keeping the old baseline would immediately latch a drift
	// against the node they just chose.
	a.mu.Lock()
	eg := &a.state.Egress
	eg.IP = info.IP
	eg.Region = info.Region
	eg.City = info.City
	eg.Country = info.Country
	eg.Org = info.Org
	eg.ASN = info.ASN
	eg.NetType = info.NetType
	eg.Source = info.Source
	eg.CheckedAt = time.Now().Format("2006-01-02 15:04:05")
	eg.Stale = false
	eg.Error = ""
	eg.VerifyError = ""
	hadLock := a.cfg.LockedIP != ""
	if hadLock {
		a.cfg.LockedIP = info.IP
		a.cfg.LockedRegion = info.Region
	}
	a.driftLatched = false
	saveErr := error(nil)
	if hadLock {
		saveErr = a.store.Save(a.cfg)
	}
	a.mu.Unlock()
	if saveErr != nil {
		a.setError("保存新出口基准失败: " + saveErr.Error())
	}

	a.verifySeq.Add(1)
	a.reconcile()
	return a.GetState(), nil
}

// ---- settings ----

// SetConfig applies a settings change. The protection switches are not
// settable: they are forced on and any attempt to change them is ignored.
func (a *App) legacySetConfig(patch map[string]interface{}) ViewState {
	a.mu.Lock()
	relayChanged := false

	if v, ok := patch["silent_start"].(bool); ok {
		if err := setAutoStart(v); err != nil {
			a.state.LastError = err.Error()
		} else {
			a.cfg.SilentStart = v
		}
	}
	if v, ok := patch["clash_port"].(float64); ok && v >= 1 && v <= 65535 {
		a.cfg.ClashPort = int(v)
	}
	if v, ok := patch["connect_mode"].(string); ok {
		if v == config.ModeManual || v == config.ModeAuto {
			if a.cfg.ConnectMode != v {
				a.cfg.ConnectMode = v
				relayChanged = true
			}
		}
	}
	if v, ok := patch["node_port"].(float64); ok && v >= 0 && v <= 65535 {
		if int(v) != a.cfg.NodePort {
			a.cfg.NodePort = int(v)
			relayChanged = true
		}
	}
	if v, ok := patch["controller_addr"].(string); ok {
		if strings.TrimSpace(v) != a.cfg.ControllerAddr {
			a.cfg.ControllerAddr = strings.TrimSpace(v)
			relayChanged = true
		}
	}
	if v, ok := patch["controller_secret"].(string); ok {
		if v != a.cfg.ControllerSecret {
			a.cfg.ControllerSecret = v
			relayChanged = true
		}
	}
	if v, ok := patch["locked_ip"].(string); ok {
		a.cfg.LockedIP = v
		if v == "" {
			a.driftLatched = false
		}
	}
	if v, ok := patch["locked_region"].(string); ok {
		a.cfg.LockedRegion = v
	}
	if relayChanged {
		a.relayUpstream = 0
	}
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	a.mu.Unlock()

	if relayChanged {
		a.stopRelay()
		if err := a.startRelay(); err != nil {
			a.setError(err.Error())
		}
	}
	a.refresh()
	return a.GetState()
}

// RelockIP re-locks the current exit through the dedicated channel.
func (a *App) RelockIP() ViewState {
	port := a.channelTarget()
	if port == 0 {
		a.setError("专用入口不可用，无法重锁")
		return a.GetState()
	}
	egress, err := control.ProbeEgress(port)
	if err != nil {
		a.setError("重锁失败: " + err.Error())
		return a.GetState()
	}
	a.mu.Lock()
	a.driftLatched = false
	a.cfg.LockedIP = egress.IP
	a.cfg.LockedRegion = egress.Region
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	a.mu.Unlock()
	a.refresh()
	return a.GetState()
}

func setAutoStart(enabled bool) error {
	if !enabled {
		out, err := winexec.Command("schtasks.exe", "/Delete", "/TN", "ProcCage", "/F").CombinedOutput()
		if err != nil {
			return fmt.Errorf("关闭开机启动失败: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	out, err := winexec.Command("schtasks.exe", "/Create", "/TN", "ProcCage", "/SC", "ONLOGON",
		"/RL", "HIGHEST", "/TR", `"`+exe+`" --silent`, "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("设置开机启动失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// OpenConfigDir 打开配置目录
func (a *App) OpenConfigDir() {
	_ = execStartExplorer(a.cfgDir)
}

// ---- residual cleanup ----

// ResidualReport describes what a residual cleanup would remove. It is produced
// before anything is deleted so the user can decide with the facts in hand.
type ResidualReport struct {
	RuleCount int  `json:"ruleCount"`
	TaskFound bool `json:"taskFound"`
	// Managed lists applications ProcCage is hosting right now.
	Managed []string `json:"managed"`
	// LivePaths lists configured executables that are running, including ones
	// launched outside ProcCage. It comes from the OS process table rather than
	// from ProcCage's own bookkeeping, because a process started by the user has
	// no entry there and would otherwise be invisible.
	LivePaths []string `json:"livePaths"`
	// Blocked is set when the state could not be established, with the reason.
	// A non-empty value means cleanup must be refused: the check is deliberately
	// conservative, since deleting rules under a live process unblocks it.
	Blocked string `json:"blocked"`
}

// InspectResiduals checks the ProcCage-owned leftovers without changing them.
//
// It combines two independent sources: ProcCage's in-memory managed set, and a
// snapshot of the OS process table matched against the configured executables.
// Neither is sufficient alone - the memory set misses user-launched instances,
// and the process table alone cannot tell a managed instance from a foreign one
// - so both are consulted before any claim is made.
func (a *App) InspectResiduals() (ResidualReport, error) {
	rep := ResidualReport{}
	n, err := a.firewall.CountRules()
	if err != nil {
		// Not being able to count is itself a reason not to touch anything.
		rep.Blocked = "无法读取防火墙规则：" + err.Error()
		return rep, nil
	}
	rep.RuleCount = n
	rep.TaskFound = scheduledTaskExists("ProcCage")

	a.mu.Lock()
	hosted := make([]string, 0, len(a.managed))
	for name := range a.managed {
		hosted = append(hosted, name)
	}
	a.mu.Unlock()
	rep.Managed = hosted

	if live := engine.LivePaths(a.guardPaths()); len(live) > 0 {
		rep.LivePaths = live
	}

	// Conservative refusals. Each one means "the safe state is not established",
	// and any of them forbids removing rules.
	switch {
	case len(rep.Managed) > 0:
		rep.Blocked = "仍有受管应用在运行"
	case len(rep.LivePaths) > 0:
		rep.Blocked = "已配置的可执行文件仍在运行"
	case a.cfg == nil:
		rep.Blocked = "配置无法读取"
	case rep.RuleCount > 0 && len(a.cfg.Apps) == 0:
		// Rules exist with no configured applications. That mismatch means the
		// rules were left by an earlier configuration or another profile, and
		// removing them without knowing what they protect is not safe.
		rep.Blocked = "存在 ProcCage 规则但没有对应配置，无法确认其用途"
	}
	return rep, nil
}

// CleanResiduals removes only resources that are provably ProcCage's: its own
// firewall rules and its own scheduled task.
//
// It refuses whenever the safe state cannot be established. The check is
// intentionally stricter than "is a managed process running": a process the user
// started is unprotected by definition, and deleting the rules that keep it
// contained would be worse than leaving a stale rule behind.
func (a *App) CleanResiduals() (ViewState, error) {
	rep, err := a.InspectResiduals()
	if err != nil {
		return a.GetState(), err
	}
	if rep.Blocked != "" {
		return a.GetState(), fmt.Errorf("已拒绝清理：%s", rep.Blocked)
	}
	if err := a.firewall.RemoveAll(); err != nil {
		return a.GetState(), err
	}
	if scheduledTaskExists("ProcCage") {
		if out, err := winexec.Command("schtasks.exe", "/Delete", "/TN", "ProcCage", "/F").CombinedOutput(); err != nil {
			return a.GetState(), fmt.Errorf("删除开机任务失败: %s", strings.TrimSpace(string(out)))
		}
	}
	// Re-check instead of reporting success: a rule that survives the delete
	// would otherwise go unnoticed.
	after, err := a.InspectResiduals()
	if err != nil {
		return a.GetState(), err
	}
	if after.RuleCount > 0 || after.TaskFound {
		return a.GetState(), fmt.Errorf("清理未完成：仍有 %d 条规则、任务存在=%v", after.RuleCount, after.TaskFound)
	}
	a.reconcile()
	return a.GetState(), nil
}

func scheduledTaskExists(name string) bool {
	out, err := winexec.Command("schtasks.exe", "/Query", "/TN", name).CombinedOutput()
	return err == nil && len(out) > 0
}

// ---- quit ----

// Quit shuts ProcCage down without destroying protection it cannot vouch for.
//
// If a managed application is still hosted, this refuses and returns an error:
// the user needs to see the warning and decide, and a message written
// immediately before runtime.Quit would never be read. The guard rules stay,
// because deleting them would turn a blocked application into one with
// unrestricted network access.
func (a *App) legacyQuit() error {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	hosted := a.hostedNames()
	if len(hosted) > 0 {
		return fmt.Errorf("仍有受管应用在运行（%s）。请先保存工作并正常关闭它们，再退出。防火墙规则已保留。",
			strings.Join(hosted, "、"))
	}
	if err := a.ensureNoProtectedProcesses(); err != nil {
		return err
	}
	return a.shutdown()
}

// ForceQuit is the confirmed path.
//
// Confirmation changes who decides to try closing, not whether the safety check
// runs. It asks every managed application to close, then checks the OS process
// table: if any managed executable or its configured helper paths are still
// alive, ProcCage refuses to exit and keeps running with its rules intact.
// Exiting anyway while a blocked process survived would leave that process with
// no guard and no relay - the worst of both states.
func (a *App) legacyForceQuit() error {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.mu.Lock()
	procs := make([]*launcher.Process, 0, len(a.managed))
	for _, p := range a.managed {
		procs = append(procs, p)
	}
	a.mu.Unlock()

	for _, p := range procs {
		engine.RequestGracefulStop(uint32(p.PID()))
	}
	for _, p := range procs {
		engine.WaitForExit(uint32(p.PID()), gracefulStopTimeout)
	}

	// Verify against the process table, not the bookkeeping: a process that
	// ignored the close request is still running even though a handle says it
	// was asked to stop.
	if err := a.ensureNoProtectedProcesses(); err != nil {
		return err
	}

	return a.shutdown()
}

func (a *App) ensureNoProtectedProcesses() error {
	a.mu.Lock()
	cfg := *a.cfg
	cfg.Apps = append([]config.App(nil), a.cfg.Apps...)
	a.mu.Unlock()
	// A disabled entry may still have a persistent rule from an earlier run.
	for i := range cfg.Apps {
		cfg.Apps[i].Enabled = true
	}
	alive, err := engine.LivePathsChecked(managedPaths(&cfg))
	if err != nil {
		return fmt.Errorf("无法确认受管进程状态，已取消退出并保留防护: %w", err)
	}
	if len(alive) == 0 {
		return nil
	}
	names := make([]string, 0, len(alive))
	for _, p := range alive {
		names = append(names, filepath.Base(p))
	}
	return fmt.Errorf("受管进程仍在运行（%s），已取消退出并保留防火墙规则。请先保存工作并正常关闭。", strings.Join(names, "、"))
}

// hostedNames returns the applications ProcCage is currently hosting.
func (a *App) hostedNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, 0, len(a.managed))
	for name := range a.managed {
		out = append(out, name)
	}
	return out
}

// shutdown performs the exit.
//
// Both callers have already established that no managed process is alive, which
// is what makes removing the guard rules safe. A process that outlives a close
// request never reaches here, so its rules are never deleted underneath it.
func (a *App) legacyShutdown() error {
	if !a.closing.CompareAndSwap(false, true) {
		return nil
	}
	a.refreshMu.Lock()
	a.dedicatedMu.Lock()
	coreErr := a.dedicated.Stop()
	if coreErr == nil {
		a.dedicatedPort = 0
		a.dedicatedNode = ""
	}
	a.dedicatedMu.Unlock()
	if coreErr != nil {
		a.refreshMu.Unlock()
		a.closing.Store(false)
		return fmt.Errorf("停止专用核心失败，已取消退出: %w", coreErr)
	}
	// Do not report a successful exit or tear down the relay when cleanup
	// failed. Some rules may already have been removed, so their state is unknown.
	if err := a.firewall.RemoveAll(); err != nil {
		a.refreshMu.Unlock()
		a.closing.Store(false)
		return fmt.Errorf("清理防火墙规则失败，已取消退出: %w", err)
	}
	close(a.stopCh)
	a.applyMu.Lock()
	if a.relay != nil {
		_ = a.relay.Stop()
		a.relay = nil
	}
	a.applyMu.Unlock()
	a.refreshMu.Unlock()

	a.mu.Lock()
	a.managed = map[string]*launcher.Process{}
	a.mu.Unlock()

	if a.tray != nil {
		a.tray.Stop()
	}
	// A nil context means the Wails runtime was never initialised (headless test,
	// or startup failed earlier). Everything above has already been torn down, so
	// there is nothing left for runtime.Quit to do.
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
	return nil
}

// ConfigPath 返回配置文件路径
func (a *App) ConfigPath() string {
	return a.store.Path()
}

// discoveryRunning wraps discovery.Running so api.go does not need the import
// in two places.
func discoveryRunning() []config.App { return discovery.Running() }

// execStartExplorer opens a folder in Explorer.
func execStartExplorer(dir string) error {
	return exec.Command("explorer.exe", dir).Start()
}

// requestQuitFromTray routes the tray's exit through the guarded quit. When the
// quit is refused the window is brought forward carrying the reason, because a
// tray click that silently does nothing looks like a broken menu.
func (a *App) requestQuitFromTray() {
	if err := a.Quit(); err != nil {
		a.setError(err.Error())
		a.showWindow()
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "navigate", "main")
		}
	}
}

// ExtensionScript returns the Clash Verge extension script for the UI to copy.
//
// It is served from the backend so the script the user pastes and the group name
// the backend looks for cannot drift apart. The port follows the configured
// dedicated port, because a script that opens 7898 while ProcCage dials another
// port would produce a channel that never comes up.
func (a *App) ExtensionScript() string {
	a.mu.Lock()
	port := a.cfg.NodePort
	a.mu.Unlock()
	if port == 0 {
		port = mihomo.ManagedPort
	}
	return mihomo.ExtensionScriptForPort(port)
}
