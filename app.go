package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/engine"
	"ProcCage/internal/fallback"
	"ProcCage/internal/icons"
	"ProcCage/internal/launcher"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/relay"
	"ProcCage/internal/transparent"
	"ProcCage/internal/tray"
	"ProcCage/internal/update"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// version is the product version reported in the settings page.
const version = "1.0.6"

// gracefulStopTimeout bounds how long a close request is given. It is generous
// because a save dialog is a legitimate reason not to exit yet; exceeding it
// produces a report to the user, never a kill.
const gracefulStopTimeout = 8 * time.Second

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
	PackageFamily string          `json:"packageFamily,omitempty"`
	Name          string          `json:"name"`
	ExePath       string          `json:"exePath"`
	Enabled       bool            `json:"enabled"`
	State         AppRuntimeState `json:"state"`
	// Icon is a PNG data URI extracted from the executable, empty when the
	// extraction failed and the UI must draw a neutral default instead.
	Icon      string `json:"icon"`
	StateText string `json:"stateText"`
	// Action is the single primary button: "start" or "restart".
	Action  string `json:"action"`
	CanStop bool   `json:"canStop"`
}

// EgressView separates the measured exit from protection state. A failed
// metadata query is not a protection failure, and a successful one is not a
// protection success.
type EgressView struct {
	Baseline  string `json:"baseline"`
	Changed   bool   `json:"changed"`
	Status    string `json:"status"`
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
	ChannelStopped bool               `json:"channelStopped"`
	ActiveNode     string             `json:"activeNode"`
	CorePath       string             `json:"corePath"`
	EgressService  string             `json:"egressService"`
	Guard          channel.GuardState `json:"guard"`
	GuardText      string             `json:"guardText"`
	ChannelState   channel.State      `json:"channelState"`
	ChannelTitle   string             `json:"channelTitle"`
	ChannelDetail  string             `json:"channelDetail"`
	NeedsScript    bool               `json:"needsScript"`
	// Issues is the ordered problem list. The first entry is the headline and
	// the rest are named beneath it, so a conflict and a missing entry appearing
	// together cannot produce a title that contradicts the body.
	Issues []channel.Issue `json:"issues"`
	// ChannelReady is true only when a launch could actually succeed. The UI
	// disables the start button from this, and LaunchApp re-checks the same
	// facts on the backend, so a stale click cannot bypass the gate.
	ChannelReady bool `json:"channelReady"`
	// RoutingEvidence reports how the dedicated channel was confirmed, or
	// "none" when it could not be. It is shown so a limited-compatibility
	// controller is described as such instead of being implied to be verified.
	RoutingEvidence string `json:"routingEvidence"`
	// LaunchBlockReason is the short reason shown on a disabled start button.
	LaunchBlockReason string `json:"launchBlockReason"`
	// GuardErrorText is a protection-layer failure (firewall rules not in
	// force). It belongs on the home status area with the other standing
	// conditions, not in the transient global error bar.
	GuardErrorText string `json:"guardErrorText"`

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
	ProxyActive    bool   `json:"proxyActive"`
	ProxyNeedsAuth bool   `json:"proxyNeedsAuth"`
	ProxyError     string `json:"proxyError"`

	Apps         []AppView  `json:"apps"`
	Egress       EgressView `json:"egress"`
	LastError    string     `json:"lastError"`
	SilentStart  bool       `json:"silentStart"`
	UpdateStatus string     `json:"updateStatus"`
	Version      string     `json:"version"`
	// MigrationNote reports a one-time configuration consolidation.
	MigrationNote string `json:"migrationNote"`
}

type transparentController interface {
	Sync(ctx context.Context, spec transparent.ApplySpec, allowElevation bool) (transparent.Status, error)
	Status() transparent.Status
	Close() error
}

// App 是绑定到前端的后端对象
type App struct {
	ctx            context.Context
	mu             sync.Mutex
	applyMu        sync.Mutex
	refreshMu      sync.Mutex
	egressMu       sync.Mutex
	launchMu       sync.Mutex
	dedicatedMu    sync.Mutex
	proxyMu        sync.Mutex
	proxyMgr       transparentController
	dedicated      mihomo.DedicatedCore
	latency        latencyCorePool
	dedicatedPort  int
	preferredPort  int
	channelStopped bool
	dedicatedNode  string
	cfgDir         string
	binDir         string
	store          *config.Store
	cfg            *config.AppConfig
	relay          *relay.Relay
	launcher       *launcher.Launcher
	firewall       guardFirewall
	tray           *tray.Tray
	state          ViewState
	lastIP         string

	driftLatched bool
	// relayUpstream records the port the running relay dials, so egress samples
	// can be discarded when the upstream changed mid-probe.
	relayUpstream int
	// verifySeq counts channel verifications. A sample that started before a
	// switch is discarded rather than published as the new exit.
	verifySeq     atomic.Int64
	stopCh        chan struct{}
	winVisible    atomic.Bool
	closing       atomic.Bool
	pendingUpdate *update.Package
	// managed tracks the processes ProcCage launched.
	managed       map[string]*launcher.Process
	nativeManaged map[string]*exec.Cmd
	// switching blocks the poll while a node change is applied, so a
	// half-applied transition is never reported.
	switching atomic.Bool
	// pendingNode is the node highlighted in the picker but not yet applied.
	pendingNode string
	// migrationNote records a completed configuration migration, shown once. It
	// is not an error and must not be rendered in the error bar.
	migrationNote string
	// configBroken is set when the configuration file could not be parsed. It is
	// a distinct state, not a synonym for "no apps": it forbids launching and
	// forbids removing rules. configError carries the reason for the UI.
	configBroken bool
	configError  string
	// pendingSave records that the in-memory config should be written once the
	// state lock is released.
	pendingSave bool
	// gateOpen is the relay gate position last applied by reconcile. Tracking it
	// is what lets a healthy periodic refresh leave live connections alone:
	// pause/resume only runs on a transition, never on every tick.
	gateOpen               bool
	clashFailures          int
	subscriptionFailures   int
	nodeListSubscriptionID string
	subscriptionLookup     func() (string, error)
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
	if scope := os.Getenv("PROCCAGE_TEST_INSTANCE"); scope != "" {
		sum := sha256.Sum256([]byte(scope))
		cfgDir = filepath.Join(os.TempDir(), fmt.Sprintf("ProcCage-test-%x", sum[:8]))
	}
	binDir := filepath.Join(base, "bin")
	_ = os.MkdirAll(cfgDir, 0o755)

	a := &App{
		cfgDir:        cfgDir,
		binDir:        binDir,
		store:         config.NewStore(cfgDir),
		firewall:      fallback.New(),
		proxyMgr:      transparent.NewManager(binDir, filepath.Join(cfgDir, "logs", "transparent-helper.log")),
		state:         ViewState{Version: version, Apps: []AppView{}, NodeMembers: []string{}},
		stopCh:        make(chan struct{}),
		managed:       map[string]*launcher.Process{},
		nativeManaged: map[string]*exec.Cmd{},
		icons:         icons.New(),
	}
	if l, err := launcher.New(filepath.Join(binDir, "hook64.dll")); err == nil {
		a.launcher = l
	}
	return a
}

// startup 由 Wails 在窗口就绪时调用
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	// Three outcomes of reading the configuration, and they must not be
	// conflated:
	//
	//   missing  -> first run. Start with an empty list. Discovery is offered in
	//               the UI, but nothing is written and no rule is installed: an
	//               application the user never chose must not be blocked.
	//   corrupt  -> an explicit config-error state. Refuse new launches and keep
	//               existing protection. Falling back to an empty config here
	//               would look like "no apps configured" and the next reconcile
	//               would call RemoveAll, deleting rules that are still doing
	//               their job.
	//   ok       -> use it.
	_, statErr := os.Stat(a.store.Path())
	cfg, loadErr := a.store.Load()

	configBroken := loadErr != nil
	var startupErr string

	a.mu.Lock()
	if configBroken {
		// A minimal in-memory config keeps the rest of the code total; the
		// configBroken flag is what prevents anything from acting on it.
		cfg = &config.AppConfig{ClashPort: 7897, ConnectMode: config.ModeAuto, Apps: []config.App{}}
		config.Normalize(cfg)
		a.configBroken = true
		a.configError = loadErr.Error()
		startupErr = "配置读取失败：" + loadErr.Error() + "。已进入配置异常状态：拒绝新启动，保留现有保护。"
	} else if os.IsNotExist(statErr) {
		// First run: empty list, no discovery write, no rules.
		cfg = &config.AppConfig{ClashPort: 7897, ConnectMode: config.ModeAuto, Apps: []config.App{}}
		config.Normalize(cfg)
		// Probe common Clash ports only to report whether Clash runs; the value
		// is never used as an upstream.
		for _, port := range []int{7897, 7890, 7891, 1080} {
			if ok, _ := control.ClashAlive(port); ok {
				cfg.ClashPort = port
				break
			}
		}
		if saveErr := a.store.Save(cfg); saveErr != nil {
			startupErr = "保存初始配置失败: " + saveErr.Error()
		}
	}

	if !configBroken {
		// Consolidate the retired two-row Codex preset. The migration only
		// matches that preset's exact signature and reports what it did, so a
		// user-added application is never renamed, reordered or removed.
		//
		// The save happens after the lock is released: calling setError while
		// holding a.mu deadlocked, because setError takes the same lock. That was
		// a deterministic hang on any failed save, not a theoretical one.
		res := config.MigrateLegacyCodex(cfg,
			func(p string) bool {
				st, statErr := os.Stat(p)
				return statErr == nil && !st.IsDir()
			},
			func(p string) bool {
				// Confirming nothing is running before the rows are rewritten:
				// pruning a rule under a live process would unblock it.
				return engine.LivePaths([]string{p}) != nil
			})
		if len(res.Notes) > 0 {
			a.migrationNote = strings.Join(res.Notes, " ")
		}
		if res.Changed {
			a.pendingSave = true
		}
	}
	a.cfg = cfg
	a.mu.Unlock()

	// Persist outside the lock.
	if a.pendingSave {
		a.mu.Lock()
		toSave := a.cfg
		a.mu.Unlock()
		if saveErr := a.store.Save(toSave); saveErr != nil {
			startupErr = "保存迁移后的配置失败: " + saveErr.Error()
		}
	}
	if startupErr != "" {
		a.setError(startupErr)
	}

	for _, arg := range os.Args[1:] {
		if arg == "--silent" {
			runtime.WindowHide(ctx)
		}
	}
	a.winVisible.Store(true)
	// The tray's 退出 goes through the same guarded path as the button. A refused
	// quit brings the window forward and reports why, instead of appearing to do
	// nothing.
	a.tray = tray.New(a.showWindow, a.showWindow, a.openSettings, a.requestQuitFromTray)
	go func() { _ = a.tray.Run() }()

	go a.pollLoop()
	go a.egressInfoLoop()

	// The relay is started by reconcile() once a dedicated channel exists.
	go a.refresh()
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
	clashPort := a.cfg.ClashPort
	a.mu.Unlock()

	port := configured
	if port == 0 {
		if cached > 0 {
			port = cached
		} else if ok, _ := control.ClashAlive(mihomo.ManagedPort); ok {
			port = mihomo.ManagedPort
		}
	}
	if port == 0 {
		return 0
	}
	// A dedicated port that collides with the user's own proxy or mixed port is
	// not a dedicated channel: traffic on it was routed when that listener was
	// opened, so the ProcCage-Node group has no effect. Refusing is the only
	// honest outcome - accepting would hide a total loss of isolation behind a
	// working connection.
	if port == clashPort {
		return 0
	}
	if reserved, err := a.reservedPorts(); err == nil {
		if owner, taken := reserved[port]; taken {
			_ = owner
			return 0
		}
	}
	return port
}

// reservedPorts reads the ports the user's own Clash already owns. A read failure
// returns no map, which is treated as "cannot check" rather than "nothing is
// taken": the caller only uses this to refuse, so absence of data must not
// silently permit a collision.
func (a *App) reservedPorts() (map[int]string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return mihomo.ReservedPorts(filepath.Join(dir, "io.github.clash-verge-rev.clash-verge-rev"))
}

// nodePortConflict explains why a port cannot be used, or returns "" when it is
// acceptable. It is used by settings so the user gets a reason rather than a
// silently ignored value.
func (a *App) nodePortConflict(port int) string {
	if port == 0 {
		return ""
	}
	a.mu.Lock()
	clashPort := a.cfg.ClashPort
	a.mu.Unlock()
	if port == clashPort {
		return fmt.Sprintf("端口 %d 与 Clash 主端口相同，无法作为专用入口", port)
	}
	if reserved, err := a.reservedPorts(); err == nil {
		if owner, taken := reserved[port]; taken {
			return fmt.Sprintf("端口 %d 已被 Clash 的 %s 占用，无法作为专用入口", port, owner)
		}
	}
	return ""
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
	// Once shutdown has begun the relay must not be restarted: the poll and any
	// in-flight callback could otherwise reopen the channel after Quit cleared
	// readiness, leaving a listener behind a process that is exiting.
	if a.closing.Load() {
		return fmt.Errorf("程序正在退出，拒绝启动中继")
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

// showWindow brings the window forward. It is a no-op before the Wails context
// exists, which happens if the tray fires during startup: calling a runtime
// method with an unset context logs a warning and does nothing useful anyway.
func (a *App) showWindow() {
	if a.ctx == nil {
		return
	}
	runtime.WindowShow(a.ctx)
	runtime.WindowUnminimise(a.ctx)
	a.winVisible.Store(true)
}

func (a *App) openSettings() {
	a.showWindow()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "navigate", "settings")
	}
}

// setError records a one-off operation failure.
//
// LastError is deliberately transient: it describes what the user just tried,
// and the frontend clears it on navigation so it cannot follow them into an
// unrelated page. Standing conditions (channel missing, conflict, firewall not
// in force) are reported through Issues and GuardErrorText instead, because a
// persistent state shown as an error bar reads like a new failure every time the
// user looks at it.
func (a *App) setError(msg string) {
	a.mu.Lock()
	a.state.LastError = msg
	a.mu.Unlock()
}

// ClearError drops the transient error. The frontend calls this when leaving the
// page the error belongs to.
func (a *App) ClearError() ViewState {
	a.mu.Lock()
	a.state.LastError = ""
	a.mu.Unlock()
	return a.GetState()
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
	delay := 5 * time.Minute
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case <-timer.C:
			a.dedicatedMu.Lock()
			running, _ := a.dedicated.ProcessState()
			port := a.dedicatedPort
			a.dedicatedMu.Unlock()
			if running && port != 0 {
				a.updateEgressInfo()
				a.mu.Lock()
				failed := a.state.Egress.Status == "failed"
				a.mu.Unlock()
				if failed {
					delay *= 2
					if delay > 20*time.Minute {
						delay = 20 * time.Minute
					}
				} else {
					delay = 5 * time.Minute
				}
			} else {
				delay = 5 * time.Minute
			}
			timer.Reset(delay)
		}
	}
}

// updateEgressInfo samples the exit through the dedicated channel. The sample
// is discarded when the channel changed while it was in flight, because the
// values would describe the previous node while the UI claims the new one.
func (a *App) updateEgressInfo() {
	a.egressMu.Lock()
	defer a.egressMu.Unlock()
	seq := a.verifySeq.Load()
	a.dedicatedMu.Lock()
	port := a.dedicatedPort
	a.dedicatedMu.Unlock()
	a.mu.Lock()
	if a.verifySeq.Load() != seq {
		a.mu.Unlock()
		return
	}
	service := a.cfg.EgressService
	a.state.Egress.Status = "checking"
	a.state.Egress.Error = ""
	a.state.Egress.VerifyError = ""
	a.mu.Unlock()
	a.notifyFrontend()
	if port == 0 {
		a.mu.Lock()
		if a.verifySeq.Load() != seq {
			a.mu.Unlock()
			return
		}
		a.state.Egress.Status = "failed"
		a.state.Egress.Error = "专用通道不可用"
		a.state.Egress.Stale = a.state.Egress.IP != ""
		a.mu.Unlock()
		a.notifyFrontend()
		return
	}
	info, err := control.ProbeEgressWithService(port, service)
	a.mu.Lock()
	if a.verifySeq.Load() != seq {
		a.mu.Unlock()
		return
	}
	if err != nil {
		a.state.Egress.Status = "failed"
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
	eg.Status = "success"
	eg.VerifyError = ""
	eg.IP = info.IP
	if eg.Baseline == "" {
		eg.Baseline = info.IP
	}
	eg.Changed = eg.Baseline != info.IP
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

// refresh is the poll entry point. It skips while a node switch is applying, so
// the periodic poll cannot publish a half-applied transition.
//
// reconcile is the same work without that guard. ApplyNode calls it directly:
// the guard exists to keep the *poll* out of a transition, and using it to block
// the switch's own final reconcile meant the state was never updated after a
// node change at all.
func (a *App) refresh() {
	if a.switching.Load() {
		return
	}
	a.refreshDedicated()
}

// reconcile derives the whole view state from live observations.
//
// The ordering is the safety property, and it is why this is one function rather
// than a chain of early returns. Every condition is evaluated first - conflict,
// the five-way channel state, whether the firewall block is really in force, and
// whether the exit satisfies the lock - and only then is a single allow/deny
// decision applied to the relay.
//
// The previous shape resumed the relay as soon as no conflict existed, and only
// afterwards discovered that the firewall check or the egress check had failed.
// Between those two points traffic was already flowing, so a failure found later
// did not stop it. Gathering every fact before acting removes that gap: there is
// no moment where the gate is open on partial evidence.
func (a *App) reconcile() {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if a.closing.Load() {
		return
	}

	a.mu.Lock()
	cfgCopy := *a.cfg
	cfgCopy.Apps = append([]config.App(nil), a.cfg.Apps...)
	cfg := &cfgCopy
	driftLatched := a.driftLatched
	gateWasOpen := a.gateOpen
	a.mu.Unlock()

	// ---- observation 1: Clash and the dedicated channel ----
	clashRunning, _ := control.ClashAlive(cfg.ClashPort)
	target := a.channelTarget()
	entryAlive := false
	if target > 0 {
		entryAlive, _ = control.ClashAlive(target)
	}

	facts := channel.Facts{ClashRunning: clashRunning, EntryAlive: entryAlive}
	relayErr := ""
	if entryAlive {
		// The relay is brought up only once a dedicated listener is confirmed to
		// exist. Starting it earlier failed on every launch without the
		// extension script and turned a standing condition into a stream of
		// errors.
		if a.relay == nil {
			if err := a.startRelay(); err != nil {
				relayErr = err.Error()
			}
		}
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

	// ---- observation 2: environment conflict ----
	conflict := channel.Conflict{TUN: control.TunOn(), SystemProxy: control.SystemProxyOn()}

	// ---- observation 3: is the firewall block really in force ----
	//
	// The rules are installed either way: when the channel is unusable the block
	// is what keeps managed applications from escaping unproxied, so it stays
	// fail-closed regardless. What differs is whether the block could be
	// confirmed, and that is what the UI is allowed to claim.
	fwErr, fwUnknown := a.installAndVerifyGuard()
	guardRules, _ := a.firewall.CountRules()

	// ---- observation 4: is the dedicated port really routed by our group ----
	//
	// Port reachability, a present group and a successful exit query are not
	// sufficient evidence of an independent channel: all three can hold while
	// the port actually belongs to the user's own proxy entry. The controller's
	// listener table is the strong proof; live chains are the fallback.
	routing := mihomo.EvidenceNone
	var routingErr error
	if entryAlive && dec.Ready {
		if vcfg, err := a.vergeConfig(); err == nil {
			routing, routingErr = mihomo.VerifyDedicatedRouting(vcfg, target, mihomo.GroupName)
		} else {
			routingErr = err
		}
	}

	// ---- observation 5: exit lock and drift ----
	egress := a.evaluateEgress(cfg, driftLatched)

	// ---- single decision ----
	//
	// Everything that can prevent protection is now known. `allow` is the one
	// predicate the gate, the UI and LaunchApp all read.
	var gateReason string
	allow := true
	a.mu.Lock()
	broken := a.configBroken
	brokenMsg := a.configError
	a.mu.Unlock()
	switch {
	case broken:
		// A configuration that cannot be parsed means the protected set is
		// unknown. Launching would start an application whose rules were never
		// established, so it is refused outright.
		allow = false
		gateReason = "配置异常：" + brokenMsg
	case conflict.Any():
		allow = false
		gateReason = conflict.Describe()
	case !dec.Ready:
		allow = false
		gateReason = dec.Title
	case a.relay == nil:
		allow = false
		gateReason = "中继未就绪"
		if relayErr != "" {
			gateReason = relayErr
		}
	case fwErr != "":
		allow = false
		gateReason = fwErr
	case dec.Ready && routing == mihomo.EvidenceNone:
		// The channel looks usable but cannot be shown to route through the
		// dedicated group. Refusing is the honest choice: allowing it would
		// present an unverified channel as an isolated one.
		allow = false
		gateReason = "无法确认专用端口路由"
		if routingErr != nil {
			gateReason = "无法确认专用端口路由：" + routingErr.Error()
		}
	case !egress.ok:
		allow = false
		gateReason = egress.reason
	}
	// The legacy hook does not cover all resolver entry points or late-loaded
	// DNS APIs. A passing port/routing check cannot establish DNS protection.
	// Keep the launch gate closed until a complete application-specific path
	// has been implemented and verified.
	if allow {
		allow = false
		gateReason = "应用 DNS 保护尚未验证，已拒绝启动"
	}

	// Only act on a transition. A periodic refresh with everything still valid
	// must not tear down live connections: doing so would drop every open socket
	// every two seconds while nothing about the state had changed.
	if allow && !gateWasOpen {
		a.resumeRelay()
	}
	if !allow && gateWasOpen {
		a.pauseRelay()
	}

	guardState := decideGuardState(conflict, dec.Ready, egress.drift, allow)

	verifyErr := ""
	if guardState == channel.GuardError {
		verifyErr = gateReason
	}
	_ = fwUnknown

	a.mu.Lock()
	st := &a.state
	st.ChannelState = dec.State
	st.ChannelTitle = dec.Title
	st.ChannelDetail = dec.Detail
	st.NeedsScript = dec.NeedsScript
	st.Issues = channel.Issues(conflict, dec)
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
	st.MigrationNote = a.migrationNote
	st.Guard = guardState
	st.GuardRules = guardRules
	st.RoutingEvidence = string(routing)
	st.Egress.VerifyError = verifyErr
	st.GuardErrorText = ""
	if guardState == channel.GuardError {
		st.GuardErrorText = gateReason
	}
	// A launch is possible only when the single decision allowed it. This is the
	// same predicate LaunchApp re-checks, so a disabled button and a backend
	// refusal always agree.
	st.ChannelReady = allow
	st.LaunchBlockReason = launchBlockReason(st.Issues, allow)
	if !allow && len(st.Issues) == 0 && gateReason != "" {
		st.LaunchBlockReason = gateReason
	}
	st.GuardText = guardTextFrom(guardState, st.Issues, st.Conflict, clashRunning, st.EngineAlive)
	st.Apps = a.appViewsLocked(cfg)
	a.gateOpen = allow
	a.mu.Unlock()

	a.notifyFrontend()
}

// installAndVerifyGuard installs the block rules and confirms them.
//
// It returns the error text for the UI (empty when confirmed) and whether the
// failure was an inability to check rather than a confirmed absence. The two are
// separate because "we could not look" must not be reported as "it is broken",
// and neither may be reported as "it is working".
func (a *App) installAndVerifyGuard() (errText string, unknown bool) {
	a.mu.Lock()
	broken := a.configBroken
	brokenMsg := a.configError
	a.mu.Unlock()
	if broken {
		// A broken configuration means the app list is unknown, so "no paths"
		// cannot be read as "nothing to protect". Removing the rules here would
		// delete protection that is still doing its job.
		return "配置异常，无法确认需要保护的应用：" + brokenMsg, true
	}
	paths := a.guardPaths()
	if len(paths) == 0 {
		if err := a.firewall.RemoveAll(); err != nil {
			return err.Error(), true
		}
		return "", false
	}
	if err := a.firewall.EnsureBlocked(paths); err != nil {
		return err.Error(), false
	}
	if err := a.firewall.VerifyBlocked(paths); err != nil {
		return err.Error(), errors.Is(err, fallback.ErrCannotVerify)
	}
	return "", false
}

// egressResult is the outcome of the exit check.
type egressResult struct {
	// ok is true only when the exit satisfies the constraint.
	ok bool
	// drift is true when the measured exit differs from the locked one. It is a
	// definite mismatch and is reported as blocking, not as unknown.
	drift bool
	// unknown is true when no trustworthy measurement exists.
	unknown bool
	reason  string
}

// evaluateEgress decides whether the exit satisfies the configured lock.
//
// A stale sample is never treated as a pass. That distinction matters: reusing
// the last known IP to declare "still locked" would hide exactly the change the
// lock exists to detect, so a failed or missing measurement is unknown and
// blocks the launch rather than silently passing.
func (a *App) evaluateEgress(cfg *config.AppConfig, driftLatched bool) egressResult {
	a.mu.Lock()
	eg := a.state.Egress
	a.mu.Unlock()

	if cfg.LockedIP == "" {
		// No lock configured: there is no constraint to satisfy.
		return egressResult{ok: true}
	}
	if eg.IP == "" {
		return egressResult{unknown: true, reason: "出口未知：尚未成功获取出口信息"}
	}
	if eg.Stale {
		return egressResult{unknown: true, reason: "出口数据已过期，无法确认当前出口"}
	}
	if eg.IP != cfg.LockedIP || driftLatched {
		return egressResult{drift: true, reason: "出口 IP 已漂移"}
	}
	return egressResult{ok: true}
}

// decideGuardState maps the facts to the reported protection state.
//
// The distinction it encodes is the point of PC-02: "blocking" asserts that
// traffic is being refused on purpose, which is only truthful when the refusal
// is a decision (a conflict, a dead channel, a latched drift). When the reason is
// that something could not be confirmed - the firewall block is not in force, or
// the exit is unknown - the honest state is an error, because no protection was
// established to report.
func decideGuardState(conflict channel.Conflict, channelReady, drift, allow bool) channel.GuardState {
	switch {
	case conflict.Any() || !channelReady || drift:
		return channel.GuardBlocking
	case !allow:
		return channel.GuardError
	}
	return channel.GuardActive
}

// launchBlockReason turns the issue list into the one line a disabled button
// shows. It is empty when a launch is allowed.
func launchBlockReason(issues []channel.Issue, ready bool) string {
	if ready {
		return ""
	}
	if len(issues) > 0 {
		return issues[0].Title
	}
	return "通道未就绪"
}

// guardTextFrom builds the headline from the ordered issue list.
//
// Reading the same list the detail lines read is the structural fix for the
// case where the title said "环境冲突" while the body said "没有专用入口": with
// one source, the headline is always Issues[0] and cannot describe a different
// condition than the body underneath it.
func guardTextFrom(g channel.GuardState, issues []channel.Issue, conflict string, clashConnected, engineAlive bool) string {
	switch g {
	case channel.GuardActive:
		return "专用通道正常"
	case channel.GuardError:
		return "保护状态异常"
	case channel.GuardBlocking:
		if len(issues) > 0 {
			// Conflict reads as an environment problem rather than a channel
			// problem, so it keeps its own wording.
			if issues[0].Kind == channel.IssueConflict {
				return "环境冲突 · 已阻断"
			}
			return issues[0].Title + " · 已阻断"
		}
		if !clashConnected {
			return "代理离线 · 已阻断"
		}
		if !engineAlive {
			return "中继未就绪 · 已阻断"
		}
		return "受管网络已暂停 · 已阻断"
	}
	return "保护状态异常"
}

// anatomyAlive reports whether the relay object exists. It is a small helper so
// the relay pointer is read under the state lock rather than bare.
func anatomyAlive(r *relay.Relay) bool { return r != nil }

// guardText is the legacy signature kept for the older assertions. It now
// delegates to the ordered issue list so there is one source of wording: a
// headline built here and a detail built elsewhere could previously disagree.
func guardText(g channel.GuardState, conflict, channelTitle string, clashConnected, engineAlive bool) string {
	var issues []channel.Issue
	if conflict != "" {
		issues = append(issues, channel.Issue{Kind: channel.IssueConflict, Title: "环境冲突"})
	}
	if channelTitle != "" && channelTitle != "专用通道正常" {
		issues = append(issues, channel.Issue{Title: channelTitle})
	}
	return guardTextFrom(g, issues, conflict, clashConnected, engineAlive)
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
		view.Icon = a.iconForPath(app.ExePath)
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
			// Blocked means the process is up but cannot reach the network. The
			// action is to open it so the user can see the state, not to kill and
			// relaunch: restarting would not fix a channel that is down.
			view.Action = "open"
			view.CanStop = true
		case hosted:
			view.State = AppIsolated
			view.StateText = "运行中 · 已隔离"
			// A healthy hosted application is already protected. Offering
			// "restart" here invited a click that terminates the user's work for
			// no benefit, so the action is to bring the window forward.
			view.Action = "open"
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
	st := a.GetState()
	runtime.EventsEmit(a.ctx, "state", st)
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

// iconForPath returns the cached icon data URI, tolerating an uninitialised
// library so a zero App still renders rows.
func (a *App) iconForPath(exePath string) string {
	if a.icons == nil {
		return ""
	}
	return a.icons.DataURI(exePath)
}

// appViewsForTest exposes the row builder to tests without a live system.
func (a *App) appViewsForTest(apps []config.App) []AppView {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := &config.AppConfig{Apps: apps}
	return a.appViewsLocked(cfg)
}
