package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/discovery"
	"ProcCage/internal/engine"
	"ProcCage/internal/mihomo"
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

// ToggleApp enables or disables an application. Disabling removes its guard
// rules on the next reconcile, so a disabled app is never silently protected.
func (a *App) ToggleApp(name string, enabled bool) ViewState {
	a.mu.Lock()
	for i := range a.cfg.Apps {
		if a.cfg.Apps[i].Name == name {
			a.cfg.Apps[i].Enabled = enabled
			break
		}
	}
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	a.mu.Unlock()
	_ = a.ensureGuard()
	a.refresh()
	return a.GetState()
}

// AddApp 添加应用（含目录扫描）。It only stores configuration; it never
// starts the application, which the UI states explicitly.
func (a *App) AddApp(name, exePath string, scanDir bool) ViewState {
	if _, err := os.Stat(exePath); err != nil {
		a.setError("应用路径不存在: " + err.Error())
		return a.GetState()
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))
	}
	procs := []string{filepath.Base(exePath)}
	if scanDir {
		procs = engine.ScanProcesses(exePath, 3)
	}
	a.mu.Lock()
	// A duplicate path would produce a second row managing the same files.
	for _, existing := range a.cfg.Apps {
		if strings.EqualFold(existing.ExePath, exePath) {
			a.state.LastError = "该应用已在列表中"
			a.mu.Unlock()
			return a.GetState()
		}
	}
	a.cfg.Apps = append(a.cfg.Apps, config.App{
		Name: name, ExePath: exePath, Enabled: true, ScanDir: scanDir, Processes: procs,
	})
	if err := a.store.Save(a.cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	a.mu.Unlock()
	_ = a.ensureGuard()
	a.refresh()
	return a.GetState()
}

// RemoveApp removes an application. If it is hosted, its processes are stopped
// first so the removal cannot leave a running process behind a rule set that no
// longer covers it.
func (a *App) RemoveApp(name string) ViewState {
	a.mu.Lock()
	proc := a.managed[name]
	delete(a.managed, name)
	a.mu.Unlock()

	if proc != nil {
		proc.Kill()
		proc.Wait()
	}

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
	}
	a.mu.Unlock()
	_ = a.ensureGuard()
	a.refresh()
	return a.GetState()
}

// PickExe 使用原生文件对话框，返回真实绝对路径。
func (a *App) PickExe() (string, error) {
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title:   "选择应用程序",
		Filters: []runtime.FileFilter{{DisplayName: "应用程序 (*.exe)", Pattern: "*.exe"}},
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
			Name:    app.Name,
			ExePath: app.ExePath,
			Enabled: true,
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
func (a *App) LaunchApp(name string) (ViewState, error) {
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

	// 1. No TUN / system proxy conflict.
	conflict := channel.Conflict{TUN: control.TunOn(), SystemProxy: control.SystemProxyOn()}
	if conflict.Any() {
		return a.GetState(), fmt.Errorf("%s 已开启，请先关闭后再启动受管应用", conflict.Describe())
	}

	// 2. Dedicated channel and selected node are valid.
	clashRunning, _ := control.ClashAlive(a.currentClashPort())
	port := a.channelTarget()
	entryAlive := false
	if port > 0 {
		entryAlive, _ = control.ClashAlive(port)
	}
	facts := channel.Facts{ClashRunning: clashRunning, EntryAlive: entryAlive}
	if entryAlive {
		if group, err := a.readManagedGroup(); err == nil {
			facts.GroupFound = true
			facts.GroupIsSelector = strings.EqualFold(group.Type, "Selector")
			facts.GroupMembers = len(group.All)
			facts.GroupCurrent = group.Current
		}
	}
	if dec := channel.Decide(facts); !dec.Ready {
		return a.GetState(), fmt.Errorf("专用通道未就绪: %s", dec.Title)
	}

	// 3. Guard rules are really in force for this application.
	if err := a.ensureGuard(); err != nil {
		return a.GetState(), fmt.Errorf("防火墙保护未生效: %w", err)
	}

	// 4. Relay runs, then the process is created and the hook confirmed loaded.
	if err := a.startRelay(); err != nil {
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

// StopApp stops a managed application after asking the user to save work. It
// never kills an unmanaged process: that would destroy work ProcCage did not
// create.
func (a *App) StopApp(name string) ViewState {
	a.mu.Lock()
	proc := a.managed[name]
	a.mu.Unlock()
	if proc == nil {
		return a.GetState()
	}

	// A graceful close first: the window gets a chance to prompt for unsaved
	// work. Only if it does not exit does the process get terminated.
	if pid := proc.PID(); pid > 0 {
		_ = winexec.Command("taskkill.exe", "/PID", fmt.Sprint(pid)).Run()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !engine.PIDAlive(uint32(pid)) {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	proc.Kill()
	a.mu.Lock()
	delete(a.managed, name)
	a.mu.Unlock()
	a.refresh()
	return a.GetState()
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

// GetNodeGroup re-reads the dedicated group and publishes it.
func (a *App) GetNodeGroup() ViewState {
	a.refreshNodeGroup()
	return a.GetState()
}

func (a *App) refreshNodeGroup() {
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
			a.state.NodeError = "该节点不属于专用组"
			a.mu.Unlock()
			return a.GetState()
		}
	}
	a.mu.Lock()
	a.pendingNode = name
	a.state.NodePending = name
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
func (a *App) ApplyNode() (ViewState, error) {
	a.switching.Store(true)
	defer a.switching.Store(false)

	a.mu.Lock()
	name := a.pendingNode
	a.mu.Unlock()
	if name == "" {
		return a.GetState(), fmt.Errorf("未选择要应用的节点")
	}

	// 1. Pause and drop.
	a.pauseRelay()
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

	// 3. Verify the new channel before letting anything through. The node is
	// read back from Clash rather than assumed: a switch the core ignored must
	// not be reported as applied.
	group, gerr := a.readManagedGroup()
	if gerr != nil || !strings.EqualFold(group.Current, name) {
		a.mu.Lock()
		a.state.NodeError = "切换后无法确认节点已生效，保持阻断"
		a.mu.Unlock()
		// Deliberately no resume here: an unconfirmed switch keeps the channel
		// paused, and reconcile reports it as blocking rather than as healthy.
		a.reconcile()
		return a.GetState(), fmt.Errorf("切换后无法确认节点已生效")
	}

	// 4. Resume and take a fresh sample for the new exit. reconcile is used
	// because refresh is guarded against running during a switch, and this is
	// the switch itself finishing.
	a.resumeRelay()
	a.verifySeq.Add(1)
	a.updateEgressInfo()
	a.reconcile()
	return a.GetState(), nil
}

// ---- settings ----

// SetConfig applies a settings change. The protection switches are not
// settable: they are forced on and any attempt to change them is ignored.
func (a *App) SetConfig(patch map[string]interface{}) ViewState {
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
	Managed   []string `json:"managed"`
}

// InspectResiduals checks the ProcCage-owned leftovers without changing them.
func (a *App) InspectResiduals() (ResidualReport, error) {
	rep := ResidualReport{}
	n, err := a.firewall.CountRules()
	if err != nil {
		return rep, err
	}
	rep.RuleCount = n
	rep.TaskFound = scheduledTaskExists("ProcCage")
	a.mu.Lock()
	for name := range a.managed {
		rep.Managed = append(rep.Managed, name)
	}
	a.mu.Unlock()
	return rep, nil
}

// CleanResiduals removes only resources that are provably ProcCage's: its own
// firewall rules and its own scheduled task. It refuses while a managed process
// is still running, because deleting the rules then would leave that process
// unprotected.
func (a *App) CleanResiduals() (ViewState, error) {
	a.mu.Lock()
	running := len(a.managed) > 0
	a.mu.Unlock()
	if running {
		return a.GetState(), fmt.Errorf("仍有受管应用在运行，请先正常关闭后再清理")
	}
	if err := a.firewall.RemoveAll(); err != nil {
		return a.GetState(), err
	}
	if scheduledTaskExists("ProcCage") {
		if out, err := winexec.Command("schtasks.exe", "/Delete", "/TN", "ProcCage", "/F").CombinedOutput(); err != nil {
			return a.GetState(), fmt.Errorf("删除开机任务失败: %s", strings.TrimSpace(string(out)))
		}
	}
	a.refresh()
	return a.GetState(), nil
}

func scheduledTaskExists(name string) bool {
	out, err := winexec.Command("schtasks.exe", "/Query", "/TN", name).CombinedOutput()
	return err == nil && len(out) > 0
}

// ---- quit ----

// Quit shuts ProcCage down without destroying protection it cannot vouch for.
//
// If a managed application is still hosted, this refuses and returns an error
// instead of quitting: the user needs to see the warning and decide, and a
// message written immediately before runtime.Quit would never be read. The
// guard rules are left in place, because deleting them would turn a blocked
// application into one with unrestricted network access.
//
// ForceQuit is the explicit override. It still keeps the rules whenever a
// managed process is alive.
func (a *App) Quit() error {
	a.mu.Lock()
	hosted := make([]string, 0, len(a.managed))
	for name := range a.managed {
		hosted = append(hosted, name)
	}
	a.mu.Unlock()

	if len(hosted) > 0 {
		// Refuse, keep everything as it is, and let the UI ask for confirmation.
		return fmt.Errorf("仍有受管应用在运行（%s）。请先保存工作并正常关闭它们，再退出。防火墙规则已保留。",
			strings.Join(hosted, "、"))
	}
	a.shutdown(false)
	return nil
}

// ForceQuit is the confirmed path: the user has been told about the hosted
// applications and chose to exit anyway. Guard rules are still preserved when a
// managed process could not be closed, because removing them would unblock it.
func (a *App) ForceQuit() {
	a.shutdown(true)
}

// shutdown performs the exit. keepRules is forced on whenever a managed process
// may still be alive, regardless of what the caller asked for.
func (a *App) shutdown(force bool) {
	if !a.closing.CompareAndSwap(false, true) {
		return
	}
	close(a.stopCh)

	a.mu.Lock()
	managed := len(a.managed) > 0
	a.mu.Unlock()

	a.applyMu.Lock()
	if a.relay != nil {
		_ = a.relay.Stop()
		a.relay = nil
	}
	// Removing the rules is only safe when nothing is hosted: no process is
	// relying on them to stay blocked.
	if !managed && !force {
		_ = a.firewall.RemoveAll()
	}
	a.applyMu.Unlock()

	a.mu.Lock()
	for name, proc := range a.managed {
		// A graceful close is attempted. Force-killing the user's editor is not
		// acceptable, so a process that does not exit is left running - and
		// blocked, because its rules were kept.
		_ = winexec.Command("taskkill.exe", "/PID", fmt.Sprint(proc.PID())).Run()
		delete(a.managed, name)
	}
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
