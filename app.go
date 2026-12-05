package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/discovery"
	"ProcCage/internal/engine"
	"ProcCage/internal/fallback"
	"ProcCage/internal/icons"
	"ProcCage/internal/launcher"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/relay"
	"ProcCage/internal/tray"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// version is the product version reported in the settings page.
const version = "1.0.0"

// AppRuntimeState is the four-way state each configured application can be in.
// It is derived from real process and guard checks on every poll, never from a
// stored flag, so a stale UI cannot claim protection that is not there.
type AppRuntimeState string

const (
	// AppStopped means no process of this application is running.
	AppStopped AppRuntimeState = "stopped"
	// AppIsolated means ProcCage launched it and its guard rules are in force.
	AppIsolated AppRuntimeState = "isolated"
	// AppUnmanaged means the application is running but was not launched by
	// ProcCage, so no hook is installed and traffic is blocked rather than
	// proxied. The user must close it and start it through ProcCage.
	AppUnmanaged AppRuntimeState = "unmanaged"
	// AppBlocked means the application cannot reach the network right now:
	// the channel is paused, a conflict is in force, or the channel is down.
	AppBlocked AppRuntimeState = "blocked"
)

// AppView is one row of the application list, with the single primary action
// the UI should offer.
type AppView struct {
	Name      string          `json:"name"`
	ExePath   string          `json:"exePath"`
	Enabled   bool            `json:"enabled"`
	State     AppRuntimeState `json:"state"`
	// Icon is a PNG data URI extracted from the executable, empty when the
	// extraction failed and the UI must draw a neutral default instead.
	Icon string `json:"icon"`
	StateText string          `json:"stateText"`
	// Action is the single primary button: "start" or "restart".
	Action  string `json:"action"`
	CanStop bool   `json:"canStop"`
}

// EgressView separates the measured exit from protection state. A failed
// metadata query is not a protection failure, and a successful one is not a
// protection success.
type EgressView struct {
	IP        string `json:"ip"`
	Region    string `json:"region"`
	City      string `json:"city"`
	Country   string `json:"country"`
	Org       string `json:"org"`
	ASN       string `json:"asn"`
	NetType   string `json:"netType"`
	Source    string `json:"source"`
	CheckedAt string `json:"checkedAt"`
	// Stale marks values from an earlier successful sample after a failed
	// query. Unknown (never sampled) is a different case with an empty IP.
	Stale bool `json:"stale"`
	// Error explains why the latest metadata query failed.
	Error string `json:"error"`
	// VerifyError is a channel verification failure, which is not the same
	// condition as a metadata query failure.
	VerifyError string `json:"verifyError"`
}

// ViewState 是前端唯一的状态来源
type ViewState struct {
	Guard         channel.GuardState `json:"guard"`
	GuardText     string             `json:"guardText"`
	ChannelState  channel.State      `json:"channelState"`
	ChannelTitle  string             `json:"channelTitle"`
	ChannelDetail string             `json:"channelDetail"`
	NeedsScript   bool               `json:"needsScript"`

	NodeSelected string   `json:"nodeSelected"`
	NodePending  string   `json:"nodePending"`
	NodeMembers  []string `json:"nodeMembers"`
	NodePort     int      `json:"nodePort"`
	NodeError    string   `json:"nodeError"`

	ClashConnected bool   `json:"clashConnected"`
	ClashPort      int    `json:"clashPort"`
	ConnectMode    string `json:"connectMode"`
	ControllerAddr string `json:"controllerAddr"`
	Conflict       string `json:"conflict"`
	TUN            bool   `json:"tun"`
	SystemProxy    bool   `json:"systemProxy"`
	EngineAlive    bool   `json:"engineAlive"`
	GuardRules     int    `json:"guardRules"`

	Apps        []AppView  `json:"apps"`
	Egress      EgressView `json:"egress"`
	LastError   string     `json:"lastError"`
	SilentStart bool       `json:"silentStart"`
	Version     string     `json:"version"`
}

// App 是绑定到前端的后端对象
type App struct {
	ctx       context.Context
	mu        sync.Mutex
	applyMu   sync.Mutex
	refreshMu sync.Mutex
	egressMu  sync.Mutex
	launchMu  sync.Mutex
	cfgDir    string
	binDir    string
	store     *config.Store
	cfg       *config.AppConfig
	relay     *relay.Relay
	launcher  *launcher.Launcher
	firewall  *fallback.Firewall
	tray      *tray.Tray
	state     ViewState
	lastIP    string

	driftLatched bool
	// relayUpstream records the port the running relay dials, so egress samples
	// can be discarded when the upstream changed mid-probe.
	relayUpstream int
	// verifySeq counts channel verifications. A sample that started before a
	// switch is discarded rather than published as the new exit.
	verifySeq atomic.Int64
	stopCh    chan struct{}
	winVisible atomic.Bool
	closing    atomic.Bool
	// managed tracks the processes ProcCage launched.
	managed map[string]*launcher.Process
	// switching blocks the poll while a node change is applied, so a
	// half-applied transition is never reported.
	switching atomic.Bool
	// pendingNode is the node highlighted in the picker but not yet applied.
	pendingNode string
	// icons extracts real executable icons for the app list, with its own cache.
	icons *icons.Library
}

func NewApp() *App {
	exe, err := os.Executable()
	if err != nil {
		exe = "."
	}
	base := filepath.Dir(exe)
	cfgDir := filepath.Join(base, "data")
	binDir := filepath.Join(base, "bin")
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(binDir, 0o755)

	a := &App{
		cfgDir:   cfgDir,
		binDir:   binDir,
		store:    config.NewStore(cfgDir),
		firewall: fallback.New(),
		state:    ViewState{Apps: []AppView{}, NodeMembers: []string{}},
		stopCh:   make(chan struct{}),
		managed:  map[string]*launcher.Process{},
		icons:    icons.New(),
	}
	if l, err := launcher.New(filepath.Join(binDir, "hook64.dll")); err == nil {
		a.launcher = l
	}
	return a
}

// startup 由 Wails 在窗口就绪时调用
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	_, configStatErr := os.Stat(a.store.Path())
	cfg, err := a.store.Load()
	if err != nil {
		a.setError(err.Error())
	}
	a.mu.Lock()
	if cfg == nil {
		cfg = &config.AppConfig{ClashPort: 7897, ConnectMode: config.ModeAuto, Apps: []config.App{}}
		config.Normalize(cfg)
	}
	if os.IsNotExist(configStatErr) && err == nil {
		cfg.Apps = discovery.Running()
		for i := range cfg.Apps {
			if cfg.Apps[i].ScanDir {
				cfg.Apps[i].Processes = engine.ScanProcesses(cfg.Apps[i].ExePath, 3)
			}
		}
		// Probe common Clash ports only on first launch, and only to report
		// whether Clash runs; the value is never used as an upstream.
		for _, port := range []int{7897, 7890, 7891, 1080} {
			if ok, _ := control.ClashAlive(port); ok {
				cfg.ClashPort = port
				break
			}
		}
		if saveErr := a.store.Save(cfg); saveErr != nil {
			a.state.LastError = "保存初始配置失败: " + saveErr.Error()
		}
	}
	a.cfg = cfg
	a.mu.Unlock()

	for _, arg := range os.Args[1:] {
		if arg == "--silent" {
			runtime.WindowHide(ctx)
		}
	}
	a.winVisible.Store(true)
	a.tray = tray.New(a.showWindow, a.showWindow, a.openSettings, a.Quit)
	go func() { _ = a.tray.Run() }()

	go a.pollLoop()
	go a.egressInfoLoop()

	go func() {
		if err := a.startRelay(); err != nil {
			a.setError(err.Error())
		}
		a.refresh()
	}()
}

// ---- channel ----

// channelTarget decides the single port managed traffic may dial.
//
// There is no fallback to the user's own mixed port. When the dedicated
// listener is absent this returns 0 and protection is refused, because dialling
// the main port would carry managed traffic on a channel where the dedicated
// node selection has no effect. That is a silent loss of isolation, so it is a
// failure rather than a degraded success.
func (a *App) channelTarget() int {
	a.mu.Lock()
	cached := a.relayUpstream
	configured := a.cfg.NodePort
	a.mu.Unlock()

	if configured > 0 {
		return configured
	}
	if cached > 0 {
		return cached
	}
	if ok, _ := control.ClashAlive(mihomo.ManagedPort); ok {
		return mihomo.ManagedPort
	}
	return 0
}

// vergeConfig loads the controller configuration using the current mode.
func (a *App) vergeConfig() (mihomo.LocalConfig, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return mihomo.LocalConfig{}, fmt.Errorf("无法找到 Clash 配置目录")
	}
	a.mu.Lock()
	manual := a.cfg.ConnectMode == config.ModeManual
	addr := a.cfg.ControllerAddr
	secret := a.cfg.ControllerSecret
	a.mu.Unlock()
	return mihomo.Resolve(filepath.Join(dir, "io.github.clash-verge-rev.clash-verge-rev"), manual, addr, secret)
}

func (a *App) startRelay() error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if a.relay != nil {
		return nil
	}
	port := a.channelTarget()
	if port == 0 {
		return fmt.Errorf("专用入口未建立，拒绝启动中继")
	}
	r, err := relay.Start(relay.Options{
		Upstream:  fmt.Sprintf("127.0.0.1:%d", port),
		BlockUDP:  true,
		BlockIPv6: true,
		FakeDNS:   true,
	})
	if err != nil {
		return fmt.Errorf("启动本地中继失败: %w", err)
	}
	a.mu.Lock()
	a.relay = r
	a.relayUpstream = port
	a.state.EngineAlive = true
	a.mu.Unlock()
	return nil
}

// stopRelay tears the relay down; managed applications then fail closed.
func (a *App) stopRelay() {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if a.relay != nil {
		_ = a.relay.Stop()
		a.relay = nil
	}
	a.mu.Lock()
	a.relayUpstream = 0
	a.state.EngineAlive = false
	a.mu.Unlock()
}

// pauseRelay drops live connections and stops forwarding.
func (a *App) pauseRelay() {
	a.applyMu.Lock()
	r := a.relay
	a.applyMu.Unlock()
	if r != nil {
		r.Pause()
	}
}

func (a *App) resumeRelay() {
	a.applyMu.Lock()
	r := a.relay
	a.applyMu.Unlock()
	if r != nil {
		r.Resume()
	}
}

// ---- guard rules ----

func (a *App) guardPaths() []string {
	a.mu.Lock()
	cfg := *a.cfg
	cfg.Apps = append([]config.App(nil), a.cfg.Apps...)
	a.mu.Unlock()
	return managedPaths(&cfg)
}

// managedPaths expands the configured applications into blockable paths.
//
// Only paths inside an application's own install directory are returned, and
// shared tools are excluded by name, so a generated rule can never cut an
// unrelated program that happens to use the same interpreter.
func managedPaths(cfg *config.AppConfig) []string {
	paths := []string{}
	seen := map[string]bool{}
	for _, app := range cfg.Apps {
		if !app.Enabled {
			continue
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

// ensureGuard installs the permanent outbound block and confirms it is in
// force. Installing and being in force are different claims, and only the
// second one may be shown to the user.
func (a *App) ensureGuard() error {
	paths := a.guardPaths()
	if len(paths) == 0 {
		return a.firewall.RemoveAll()
	}
	if err := a.firewall.EnsureBlocked(paths); err != nil {
		return err
	}
	return a.firewall.VerifyBlocked(paths)
}

func (a *App) showWindow() {
	runtime.WindowShow(a.ctx)
	a.winVisible.Store(true)
}

func (a *App) openSettings() {
	a.showWindow()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "navigate", "settings")
	}
}

func (a *App) setError(msg string) {
	a.mu.Lock()
	a.state.LastError = msg
	a.mu.Unlock()
}

func (a *App) pollLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
			a.refresh()
		}
	}
}

func (a *App) egressInfoLoop() {
	a.updateEgressInfo()
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
			a.updateEgressInfo()
		}
	}
}

// updateEgressInfo samples the exit through the dedicated channel. The sample
// is discarded when the channel changed while it was in flight, because the
// values would describe the previous node while the UI claims the new one.
func (a *App) updateEgressInfo() {
	a.egressMu.Lock()
	defer a.egressMu.Unlock()

	port := a.channelTarget()
	if port == 0 {
		a.mu.Lock()
		a.state.Egress.VerifyError = "专用入口不可用"
		a.state.Egress.Error = ""
		a.mu.Unlock()
		a.notifyFrontend()
		return
	}
	seq := a.verifySeq.Load()
	info, err := control.ProbeEgress(port)
	if a.verifySeq.Load() != seq {
		return
	}

	a.mu.Lock()
	if err != nil {
		// Distinguish "never succeeded" from "this sample failed": showing old
		// data without marking it is how a stale exit masquerades as current.
		if a.state.Egress.IP == "" {
			a.state.Egress.Error = "未知：尚未成功获取出口信息"
		} else {
			a.state.Egress.Error = "查询失败，显示上次成功结果"
			a.state.Egress.Stale = true
		}
		a.mu.Unlock()
		a.notifyFrontend()
		return
	}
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
	a.lastIP = info.IP
	a.mu.Unlock()
	a.notifyFrontend()
}

// RefreshEgress requests a fresh proxy-only metadata sample.
func (a *App) RefreshEgress() ViewState { a.updateEgressInfo(); return a.GetState() }

// refresh reconciles every real observation into one consistent state.
func (a *App) refresh() {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if a.switching.Load() {
		return
	}

	a.mu.Lock()
	cfgCopy := *a.cfg
	cfgCopy.Apps = append([]config.App(nil), a.cfg.Apps...)
	cfg := &cfgCopy
	driftLatched := a.driftLatched
	a.mu.Unlock()

	clashRunning, _ := control.ClashAlive(cfg.ClashPort)
	target := a.channelTarget()
	entryAlive := false
	if target > 0 {
		entryAlive, _ = control.ClashAlive(target)
	}

	facts := channel.Facts{ClashRunning: clashRunning, EntryAlive: entryAlive}
	if entryAlive {
		if group, err := a.readManagedGroup(); err != nil {
			facts.GroupFound = false
		} else {
			facts.GroupFound = true
			facts.GroupIsSelector = strings.EqualFold(group.Type, "Selector")
			facts.GroupMembers = len(group.All)
			facts.GroupCurrent = group.Current
		}
	}
	dec := channel.Decide(facts)
	conflict := channel.Conflict{TUN: control.TunOn(), SystemProxy: control.SystemProxyOn()}

	// A conflict blocks protection without touching the user's machine: the
	// channel is paused, not stopped, so the selected node and the last exit
	// stay visible while nothing is forwarded.
	guardState := channel.GuardActive
	verifyErr := ""
	if conflict.Any() {
		a.pauseRelay()
		guardState = channel.GuardBlocking
	} else {
		a.resumeRelay()
	}

	guardRules := 0
	if a.relay != nil && dec.Ready && !conflict.Any() {
		if err := a.ensureGuard(); err != nil {
			guardState = channel.GuardError
			verifyErr = err.Error()
			a.setError(err.Error())
		}
	} else {
		// Fail closed: without a verified channel the guard rules must still be
		// in force so nothing escapes unproxied.
		if err := a.firewall.EnsureBlocked(a.guardPaths()); err != nil {
			a.setError(err.Error())
		}
		if conflict.Any() || !dec.Ready || a.relay == nil {
			guardState = channel.GuardBlocking
		}
	}
	if n, err := a.firewall.CountRules(); err == nil {
		guardRules = n
	}

	if guardState == channel.GuardActive && cfg.LockedIP != "" {
		if ip := a.state.Egress.IP; ip != "" {
			if ip != cfg.LockedIP || driftLatched {
				a.driftLatched = true
				guardState = channel.GuardBlocking
			}
		} else {
			// A lock cannot be confirmed without a measured exit.
			guardState = channel.GuardError
			verifyErr = "出口验证失败"
		}
	}

	a.mu.Lock()
	st := &a.state
	st.ChannelState = dec.State
	st.ChannelTitle = dec.Title
	st.ChannelDetail = dec.Detail
	st.NeedsScript = dec.NeedsScript
	st.NodeSelected = facts.GroupCurrent
	st.NodePort = target
	st.ClashConnected = clashRunning
	st.ClashPort = cfg.ClashPort
	st.ConnectMode = cfg.ConnectMode
	st.ControllerAddr = cfg.ControllerAddr
	st.TUN = conflict.TUN
	st.SystemProxy = conflict.SystemProxy
	st.Conflict = conflict.Describe()
	st.EngineAlive = anatomyAlive(a.relay)
	st.SilentStart = cfg.SilentStart
	st.Version = version
	st.Guard = guardState
	st.GuardRules = guardRules
	st.Egress.VerifyError = verifyErr
	st.GuardText = guardText(guardState, st.Conflict, dec.Title, clashRunning, st.EngineAlive)
	st.Apps = a.appViewsLocked(cfg)
	a.mu.Unlock()

	a.notifyFrontend()
}

// anatomyAlive reports whether the relay object exists. It is a small helper so
// the relay pointer is read under the state lock rather than bare.
func anatomyAlive(r *relay.Relay) bool { return r != nil }

// guardText produces the accurate top-bar sentence. Each distinct cause gets
// its own sentence; a single "隔离环境正常" label hid the case where an
// application was running unmanaged, which is the opposite of protected.
func guardText(g channel.GuardState, conflict, channelTitle string, clashConnected, engineAlive bool) string {
	switch g {
	case channel.GuardActive:
		return "专用通道正常"
	case channel.GuardError:
		return "保护状态异常"
	case channel.GuardBlocking:
		if conflict != "" {
			return "环境冲突 · 已阻断"
		}
		if !clashConnected {
			return "代理离线 · 已阻断"
		}
		if !engineAlive {
			return "中继未就绪 · 已阻断"
		}
		if channelTitle != "" && channelTitle != "专用通道正常" {
			return channelTitle + " · 已阻断"
		}
		return "受管网络已暂停 · 已阻断"
	}
	return "保护状态异常"
}

// appViewsLocked builds the list rows. Caller holds a.mu.
func (a *App) appViewsLocked(cfg *config.AppConfig) []AppView {
	out := make([]AppView, 0, len(cfg.Apps))
	blocking := a.state.Guard == channel.GuardBlocking || a.state.Guard == channel.GuardError
	for _, app := range cfg.Apps {
		view := AppView{Name: app.Name, ExePath: app.ExePath, Enabled: app.Enabled}
		// A zero App (as constructed by tests, or if NewApp failed partway) must
		// still render rows; an icon is decoration, so its absence degrades to
		// the drawn default instead of panicking.
		if a.icons != nil {
			view.Icon = a.icons.DataURI(app.ExePath)
		}
		running := anyProcessRunning(app)
		hosted := a.managed[app.Name] != nil
		switch {
		case !app.Enabled:
			view.State = AppStopped
			view.StateText = "已停用"
			view.Action = "start"
		case hosted && blocking:
			view.State = AppBlocked
			view.StateText = "运行中 · 已阻断"
			view.Action = "restart"
			view.CanStop = true
		case hosted:
			view.State = AppIsolated
			view.StateText = "运行中 · 已隔离"
			view.Action = "restart"
			view.CanStop = true
		case running:
			// A process ProcCage did not start has no hook, so it is blocked by
			// the guard rules rather than proxied. Saying so is the point: it is
			// not isolated and must not be labelled as such.
			view.State = AppUnmanaged
			view.StateText = "运行中 · 未受管"
			view.Action = "restart"
		default:
			view.State = AppStopped
			view.StateText = "未运行"
			view.Action = "start"
		}
		out = append(out, view)
	}
	return out
}

func (a *App) notifyFrontend() {
	if a.ctx == nil {
		return
	}
	a.mu.Lock()
	st := a.state
	a.mu.Unlock()
	runtime.EventsEmit(a.ctx, "state", st)
}

// ApplyState is kept for callers that want an explicit reconciliation.
func (a *App) ApplyState(mode string) error {
	if a.closing.Load() {
		return fmt.Errorf("程序正在退出")
	}
	if err := a.startRelay(); err != nil {
		a.setError(err.Error())
		return err
	}
	if err := a.ensureGuard(); err != nil {
		a.setError(err.Error())
		return err
	}
	a.mu.Lock()
	a.state.LastError = ""
	a.mu.Unlock()
	return nil
}

// decideMode is retained for the existing unit tests. The five-way channel
// state is produced by channel.Decide; this wrapper keeps the older assertions
// meaning the same thing.
func decideMode(alive, killSwitch bool, lockedIP, egressIP string, driftLatched bool) (mode, badge string, latch bool) {
	if !alive {
		if killSwitch {
			return "offline", "代理离线", false
		}
		return "offline", "Clash 未运行", false
	}
	if lockedIP == "" {
		return "online", "专用通道正常", false
	}
	if egressIP == "" {
		return "offline", "出口检测失败", false
	}
	if egressIP != lockedIP || driftLatched {
		return "drift", "IP 漂移", true
	}
	return "online", "出口已锁定", false
}

// ---- 前端绑定 API ----

// GetState 返回当前状态
func (a *App) GetState() ViewState {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.state
	st.Apps = append([]AppView{}, a.state.Apps...)
	st.NodeMembers = append([]string{}, a.state.NodeMembers...)
	return st
}

// Refresh 手动触发状态刷新
func (a *App) Refresh() ViewState {
	a.refresh()
	return a.GetState()
}
// appViewsForTest exposes the row builder to tests without a live system.
func (a *App) appViewsForTest(apps []config.App) []AppView {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := &config.AppConfig{Apps: apps}
	return a.appViewsLocked(cfg)
}
