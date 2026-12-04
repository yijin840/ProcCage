package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ProcCage/internal/config"
	"ProcCage/internal/control"
	"ProcCage/internal/discovery"
	"ProcCage/internal/engine"
	"ProcCage/internal/fallback"
	"ProcCage/internal/launcher"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/relay"
	"ProcCage/internal/tray"
	"ProcCage/internal/winexec"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// ViewState 是前端三态：online / offline / drift
type ViewState struct {
	Mode            string       `json:"mode"` // online | offline | drift
	Badge           string       `json:"badge"`
	ClashText       string       `json:"clashText"`
	ClashOK         bool         `json:"clashOK"`
	Region          string       `json:"region"`
	IPLocked        bool         `json:"ipLocked"`
	SystemProxy     bool         `json:"systemProxy"`
	TUN             bool         `json:"tun"`
	Apps            []config.App `json:"apps"`
	EngineAlive     bool         `json:"engineAlive"`
	DriftFrom       string       `json:"driftFrom"`
	DriftTo         string       `json:"driftTo"`
	LastError       string       `json:"lastError"`
	ClashPort       int          `json:"clashPort"`
	KillSwitch      bool         `json:"killSwitch"`
	BlockUDP        bool         `json:"blockUDP"`
	BlockIPv6       bool         `json:"blockIPv6"`
	SilentStart     bool         `json:"silentStart"`
	EgressIP        string       `json:"egressIP"`
	EgressRegion    string       `json:"egressRegion"`
	EgressCity      string       `json:"egressCity"`
	EgressOrg       string       `json:"egressOrg"`
	EgressTimezone  string       `json:"egressTimezone"`
	EgressSource    string       `json:"egressSource"`
	EgressCheckedAt string       `json:"egressCheckedAt"`
	EgressError     string       `json:"egressError"`
}

// App 是绑定到前端的后端对象
type App struct {
	ctx          context.Context
	mu           sync.Mutex
	applyMu      sync.Mutex
	refreshMu    sync.Mutex
	egressMu     sync.Mutex
	cfgDir       string
	binDir       string
	store        *config.Store
	cfg          *config.AppConfig
	relay        *relay.Relay
	launcher     *launcher.Launcher
	firewall     *fallback.Firewall
	tray         *tray.Tray
	state        ViewState
	lastIP       string
	driftLatched bool
	stopCh       chan struct{}
	winVisible   atomic.Bool
	closing      atomic.Bool
	// managed tracks the processes ProcCage launched, so shutdown can stop them
	// and the UI can show what is currently under management.
	managed map[string]*launcher.Process
}

func NewApp() *App {
	exe, err := os.Executable()
	if err != nil {
		exe = "."
	}
	base := filepath.Dir(exe)
	cfgDir := filepath.Join(base, "data")
	binDir := filepath.Join(base, "bin")
	_ = os.MkdirAll(cfgDir, 0755)
	_ = os.MkdirAll(binDir, 0755)

	a := &App{
		cfgDir:   cfgDir,
		binDir:   binDir,
		store:    config.NewStore(cfgDir),
		firewall: fallback.New(),
		state:    ViewState{Apps: []config.App{}},
		stopCh:   make(chan struct{}),
		managed:  map[string]*launcher.Process{},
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
		cfg = &config.AppConfig{ClashPort: 7890, KillSwitch: true, BlockUDP: true, BlockIPv6: true, Apps: []config.App{}}
	}
	if os.IsNotExist(configStatErr) && err == nil {
		cfg.Apps = discovery.Running()
		for i := range cfg.Apps {
			if cfg.Apps[i].ScanDir {
				cfg.Apps[i].Processes = engine.ScanProcesses(cfg.Apps[i].ExePath, 3)
			}
		}
		// Probe common Clash ports only on first launch; explicit settings are preserved.
		for _, port := range []int{7890, 7897, 7891, 1080} {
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
	// 托盘：点击切换窗口显示
	a.winVisible.Store(true)
	a.tray = tray.New(a.toggleWindow, a.toggleWindow)
	go func() { _ = a.tray.Run() }()

	// 控制面轮询 + 出口信息
	go a.pollLoop()
	go a.watchClash()
	go a.egressInfoLoop()

	// Start the relay before announcing readiness: the hook refuses to redirect
	// anything until the shared block says the relay is up, so this ordering is
	// what keeps the first launched process from leaking.
	go func() {
		if err := a.startRelay(); err != nil {
			a.setError(err.Error())
			a.mu.Lock()
			a.state.Mode = "offline"
			a.state.Badge = "中继未就绪"
			a.mu.Unlock()
		}
		if err := a.ensureGuard(); err != nil {
			a.setError(err.Error())
		}
		a.refresh()
	}()
}

// startRelay brings up the local relay pointed at the configured Clash port.
func (a *App) startRelay() error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if a.relay != nil {
		return nil
	}
	a.mu.Lock()
	port := a.cfg.ClashPort
	opts := relay.Options{
		Upstream:  fmt.Sprintf("127.0.0.1:%d", port),
		BlockUDP:  a.cfg.BlockUDP,
		BlockIPv6: a.cfg.BlockIPv6,
		FakeDNS:   true,
	}
	a.mu.Unlock()

	r, err := relay.Start(opts)
	if err != nil {
		return fmt.Errorf("启动本地中继失败: %w", err)
	}
	a.mu.Lock()
	a.relay = r
	a.state.EngineAlive = true
	a.state.ClashText = fmt.Sprintf("中继 :%d → Clash :%d", r.Port(), port)
	a.mu.Unlock()
	return nil
}

// stopRelay tears the relay down. After this the hook has nothing to talk to,
// so managed applications fail closed.
func (a *App) stopRelay() {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if a.relay != nil {
		_ = a.relay.Stop()
		a.relay = nil
	}
	a.mu.Lock()
	a.state.EngineAlive = false
	a.mu.Unlock()
}

// ensureGuard installs the permanent outbound block for every managed executable.
// This is the layer that holds even if a process is started without the hook.
func (a *App) ensureGuard() error {
	if !a.cfg.KillSwitch {
		return a.firewall.RemoveAll()
	}
	a.mu.Lock()
	cfgCopy := *a.cfg
	cfgCopy.Apps = append([]config.App(nil), a.cfg.Apps...)
	a.mu.Unlock()
	return a.firewall.EnsureBlocked(managedPaths(&cfgCopy))
}

func (a *App) toggleWindow() {
	// 托盘单击总是显示窗口；隐藏通过点 X（HideWindowOnClose）实现
	runtime.WindowShow(a.ctx)
	a.winVisible.Store(true)
}

func (a *App) setError(msg string) {
	a.mu.Lock()
	a.state.LastError = msg
	a.mu.Unlock()
}

// pollLoop 每 2 秒检测状态变化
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

// egressInfoLoop collects optional display metadata independently of protection.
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
func (a *App) updateEgressInfo() {
	a.egressMu.Lock()
	defer a.egressMu.Unlock()
	a.mu.Lock()
	port := a.cfg.ClashPort
	a.mu.Unlock()
	info, err := control.ProbeEgress(port)
	a.mu.Lock()
	if port != a.cfg.ClashPort {
		a.mu.Unlock()
		return
	}
	if err != nil {
		a.state.EgressError = "查询失败，显示上次结果"
		if a.state.EgressCheckedAt == "" {
			a.state.EgressError = "暂无出口信息"
		}
	} else {
		a.state.EgressIP = info.IP
		a.state.EgressRegion = info.Region
		a.state.EgressCity = info.City
		a.state.EgressOrg = info.Org
		a.state.EgressTimezone = info.Timezone
		a.state.EgressSource = info.Source
		a.state.EgressCheckedAt = time.Now().Format("2006-01-02 15:04:05")
		a.state.EgressError = ""
	}
	a.mu.Unlock()
	a.notifyFrontend()
}

// RefreshEgress requests a fresh proxy-only metadata sample.
func (a *App) RefreshEgress() ViewState { a.updateEgressInfo(); return a.GetState() }

// watchClash is independent of the slower public-IP probe. It blocks managed
// paths as soon as a SOCKS health check fails and serializes with engine changes.
func (a *App) watchClash() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	failed := false
	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
		}
		a.mu.Lock()
		port, enabled := a.cfg.ClashPort, a.cfg.KillSwitch
		a.mu.Unlock()
		if !enabled {
			failed = false
			continue
		}
		ok, _ := control.ClashAlive(port)
		if ok {
			failed = false
			continue
		}
		if failed {
			continue
		}
		failed = true
		a.mu.Lock()
		a.state.Mode = "offline"
		a.state.ClashOK = false
		a.state.Badge = "上游离线"
		a.state.ClashText = fmt.Sprintf("Clash :%d 无响应", port)
		if a.state.EgressCheckedAt != "" {
			a.state.EgressError = "代理离线 · 显示上次结果"
		} else {
			a.state.EgressError = "代理离线 · 暂无出口信息"
		}
		a.mu.Unlock()
		_ = a.ApplyState("offline")
		a.notifyFrontend()
	}
}

// watchRelay keeps the local relay alive. There is no external engine process
// to crash any more: if the relay dies, managed applications fail closed
// because their hook has nothing to connect to, and the guard rules stay in
// force. The watchdog only restarts the relay so the application recovers.
func (a *App) watchRelay() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.stopCh:
			return
		case <-ticker.C:
			if a.closing.Load() {
				return
			}
			a.mu.Lock()
			missing := a.relay == nil
			a.mu.Unlock()
			if missing {
				if err := a.startRelay(); err != nil {
					a.setError(err.Error())
				}
			}
		}
	}
}

// relayUnavailable reports whether protection is currently degraded.
func (a *App) relayUnavailable() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.relay == nil
}

// refresh 检测 Clash / 系统代理 / TUN / 出口 IP，决定状态机
func (a *App) refresh() {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	a.mu.Lock()
	cfgCopy := *a.cfg
	cfgCopy.Apps = append([]config.App(nil), a.cfg.Apps...)
	cfg := &cfgCopy
	prevMode := a.state.Mode
	driftLatched := a.driftLatched
	a.mu.Unlock()
	if cfg == nil {
		return
	}

	alive, _ := control.ClashAlive(cfg.ClashPort)
	var egress *control.EgressInfo
	if alive && cfg.LockedIP != "" {
		egress, _ = control.ProbeEgress(cfg.ClashPort)
	}

	systemProxy := control.SystemProxyOn()
	tun := control.TunOn()

	egressIP := ""
	if egress != nil {
		egressIP = egress.IP
	}
	newMode, badge, latch := decideMode(alive, cfg.KillSwitch, cfg.LockedIP, egressIP, driftLatched)
	if latch {
		a.mu.Lock()
		a.driftLatched = true
		a.mu.Unlock()
	}

	a.mu.Lock()
	st := &a.state
	st.ClashOK = alive
	st.SystemProxy = systemProxy
	st.TUN = tun
	st.EngineAlive = a.relay != nil
	if !st.EngineAlive {
		badge = "中继未就绪"
	}
	st.IPLocked = cfg.LockedIP != ""
	st.Region = cfg.LockedRegion
	if egress != nil {
		a.lastIP = egress.IP
	}
	if cfg.LockedIP != "" {
		st.ClashText = fmt.Sprintf("Clash :%d", cfg.ClashPort)
	}
	if newMode == "online" {
		st.ClashText = fmt.Sprintf("Clash :%d", cfg.ClashPort)
	} else if newMode == "offline" && !alive {
		st.ClashText = fmt.Sprintf("Clash :%d 无响应", cfg.ClashPort)
	} else if newMode == "offline" {
		st.ClashText = "出口检测失败，已暂停放行"
	} else if newMode == "drift" {
		st.DriftFrom = cfg.LockedRegion + " · " + cfg.LockedIP
		st.DriftTo = egress.Region + " · " + egress.IP
	}
	st.Mode = newMode
	st.Badge = badge
	st.Apps = cfg.Apps
	st.ClashPort = cfg.ClashPort
	st.KillSwitch = cfg.KillSwitch
	st.BlockUDP = cfg.BlockUDP
	st.BlockIPv6 = cfg.BlockIPv6
	st.SilentStart = cfg.SilentStart
	a.mu.Unlock()

	if newMode != prevMode || a.relayUnavailable() {
		_ = a.ApplyState(newMode)
	}
	a.notifyFrontend()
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

// ApplyState reconciles the two protection layers for the given mode.
//
// With the inline hook the layers no longer conflict: the hook rewrites the
// destination to loopback before the packet reaches WFP, so a permanent
// outbound block can stay in force during normal operation and still let the
// relay traffic through. There is therefore nothing to toggle per mode; this
// function only ensures the relay is running and the guard rules match the
// current application set.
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

// decideMode maps observed network facts to a display mode. It is pure so the
// state machine can be unit tested without a live Clash or engine.
// It returns the mode, the badge text, and whether drift should be latched.
func decideMode(alive, killSwitch bool, lockedIP, egressIP string, driftLatched bool) (mode, badge string, latch bool) {
	if !alive {
		if killSwitch {
			return "offline", "代理离线", false
		}
		return "offline", "Clash 未运行", false
	}
	if lockedIP == "" {
		return "online", "规则未验证", false
	}
	if egressIP == "" {
		// A failed probe must not be read as "still matching the lock".
		return "offline", "出口检测失败", false
	}
	if egressIP != lockedIP || driftLatched {
		return "drift", "IP 漂移", true
	}
	return "online", "规则未验证", false
}

// managedPaths maps the scanned process names back to actual files for firewall rules.
func managedPaths(cfg *config.AppConfig) []string {
	paths := []string{}
	seen := map[string]bool{}
	for _, app := range cfg.Apps {
		if !app.Enabled {
			continue
		}
		wanted := map[string]bool{}
		for _, name := range app.Processes {
			wanted[strings.ToLower(name)] = true
		}
		add := func(path string) {
			key := strings.ToLower(path)
			if !seen[key] {
				seen[key] = true
				paths = append(paths, path)
			}
		}
		add(app.ExePath)
		if app.ScanDir {
			_ = filepath.WalkDir(filepath.Dir(app.ExePath), func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				rel, err := filepath.Rel(filepath.Dir(app.ExePath), path)
				if err != nil {
					return nil
				}
				depth := len(strings.Split(filepath.ToSlash(rel), "/"))
				if entry.IsDir() {
					if path != filepath.Dir(app.ExePath) && depth >= 3 {
						return filepath.SkipDir
					}
					return nil
				}
				if depth <= 3 && wanted[strings.ToLower(entry.Name())] {
					add(path)
				}
				return nil
			})
		}
	}
	return paths
}

// ---- 前端绑定 API ----

// GetState 返回当前状态
func (a *App) GetState() ViewState {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.state
	st.Apps = append([]config.App{}, a.cfg.Apps...)
	return st
}

// Refresh 手动触发状态刷新
func (a *App) Refresh() ViewState {
	a.refresh()
	return a.GetState()
}

// ToggleApp 切换应用开关
func (a *App) ToggleApp(name string, enabled bool) ViewState {
	a.mu.Lock()
	cfg := a.cfg
	for i := range cfg.Apps {
		if cfg.Apps[i].Name == name {
			cfg.Apps[i].Enabled = enabled
			break
		}
	}
	if err := a.store.Save(cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	mode := a.state.Mode
	a.mu.Unlock()
	_ = a.ApplyState(mode)
	return a.GetState()
}

// AddApp 添加应用（含目录扫描）
func (a *App) AddApp(name, exePath string, scanDir bool) ViewState {
	if _, err := os.Stat(exePath); err != nil {
		a.setError("应用路径不存在: " + err.Error())
		return a.GetState()
	}
	procs := []string{filepath.Base(exePath)}
	if scanDir {
		procs = engine.ScanProcesses(exePath, 3)
	}
	a.mu.Lock()
	cfg := a.cfg
	cfg.Apps = append(cfg.Apps, config.App{
		Name: name, ExePath: exePath, Enabled: true, ScanDir: scanDir, Processes: procs,
	})
	if err := a.store.Save(cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	mode := a.state.Mode
	a.mu.Unlock()
	_ = a.ApplyState(mode)
	return a.GetState()
}

// ListClashNodes reads node names from the local Clash Verge controller.
// It does not select a node or alter the user's Clash configuration.
func (a *App) ListClashNodes() ([]mihomo.Node, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("无法找到 Clash 配置目录")
	}
	cfg, err := mihomo.LoadVergeConfig(filepath.Join(dir, "io.github.clash-verge-rev.clash-verge-rev"))
	if err != nil {
		return nil, err
	}
	return mihomo.ListNodes(cfg)
}

// PickExe 使用原生文件对话框，返回真实绝对路径。
func (a *App) PickExe() (string, error) {
	return runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "选择应用程序", Filters: []runtime.FileFilter{{DisplayName: "应用程序 (*.exe)", Pattern: "*.exe"}},
	})
}

// ScanPreview 预览扫描到的进程（添加页用）
func (a *App) ScanPreview(exePath string, scanDir bool) []string {
	if !scanDir {
		return []string{filepath.Base(exePath)}
	}
	return engine.ScanProcesses(exePath, 3)
}

// RemoveApp 删除应用
func (a *App) RemoveApp(name string) ViewState {
	a.mu.Lock()
	cfg := a.cfg
	out := cfg.Apps[:0]
	for _, app := range cfg.Apps {
		if app.Name != name {
			out = append(out, app)
		}
	}
	cfg.Apps = out
	if err := a.store.Save(cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	mode := a.state.Mode
	a.mu.Unlock()
	_ = a.ApplyState(mode)
	return a.GetState()
}

// SetConfig 修改配置（端口/锁IP/killswitch 等）
func (a *App) SetConfig(patch map[string]interface{}) ViewState {
	a.mu.Lock()
	cfg := a.cfg
	if v, ok := patch["clash_port"].(float64); ok && v >= 1 && v <= 65535 && v == float64(int(v)) {
		cfg.ClashPort = int(v)
	}
	if v, ok := patch["locked_ip"].(string); ok {
		cfg.LockedIP = v
		if v == "" {
			a.driftLatched = false
		}
	}
	if v, ok := patch["locked_region"].(string); ok {
		cfg.LockedRegion = v
	}
	if v, ok := patch["kill_switch"].(bool); ok {
		cfg.KillSwitch = v
	}
	if v, ok := patch["block_udp"].(bool); ok {
		cfg.BlockUDP = v
	}
	if v, ok := patch["block_ipv6"].(bool); ok {
		cfg.BlockIPv6 = v
	}
	if v, ok := patch["silent_start"].(bool); ok {
		if err := setAutoStart(v); err != nil {
			a.state.LastError = err.Error()
		} else {
			cfg.SilentStart = v
		}
	}
	if err := a.store.Save(cfg); err != nil {
		a.state.LastError = "保存配置失败: " + err.Error()
	}
	a.mu.Unlock()
	a.refresh()
	a.mu.Lock()
	mode := a.state.Mode
	a.mu.Unlock()
	_ = a.ApplyState(mode)
	return a.GetState()
}

// RelockIP 重锁当前出口 IP
func (a *App) RelockIP() ViewState {
	a.mu.Lock()
	port := a.cfg.ClashPort
	a.mu.Unlock()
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
	out, err := winexec.Command("schtasks.exe", "/Create", "/TN", "ProcCage", "/SC", "ONLOGON", "/RL", "HIGHEST", "/TR", `"`+exe+`" --silent`, "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("设置开机启动失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// LaunchApp starts a configured application with the hook already loaded.
//
// Starting through ProcCage is the supported way in: a process that was already
// running before ProcCage started has no hook installed and is protected only
// by the firewall guard, which blocks it outright rather than proxying it.
func (a *App) LaunchApp(name string) (ViewState, error) {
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
	a.mu.Unlock()
	if target == nil {
		return a.GetState(), fmt.Errorf("应用不存在或未启用: %s", name)
	}
	if _, err := os.Stat(target.ExePath); err != nil {
		return a.GetState(), fmt.Errorf("应用路径不可用: %w", err)
	}

	// The relay must be up first: the hook refuses to redirect until the shared
	// block reports readiness, and a launch without it would fail closed anyway.
	if err := a.startRelay(); err != nil {
		return a.GetState(), err
	}

	proc, err := a.launcher.Start(target.ExePath, nil)
	if err != nil {
		a.setError(err.Error())
		return a.GetState(), err
	}

	a.mu.Lock()
	if old := a.managed[name]; old != nil {
		old.Close()
	}
	a.managed[name] = proc
	a.mu.Unlock()

	go func() {
		proc.Wait()
		a.mu.Lock()
		if a.managed[name] == proc {
			delete(a.managed, name)
		}
		a.mu.Unlock()
		a.notifyFrontend()
	}()

	return a.GetState(), nil
}

// StopApp terminates a managed application that ProcCage launched.
func (a *App) StopApp(name string) ViewState {
	a.mu.Lock()
	proc := a.managed[name]
	delete(a.managed, name)
	a.mu.Unlock()
	if proc != nil {
		proc.Kill()
	}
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

// OpenConfigDir 打开配置目录
func (a *App) OpenConfigDir() {
	_ = exec.Command("explorer.exe", a.cfgDir).Start()
}

// Quit stops the relay and removes guard rules. Managed applications keep
// running but lose their proxy path immediately, which is the intended
// fail-closed behaviour: they must not silently fall back to a direct
// connection after ProcCage is gone.
func (a *App) Quit() {
	if !a.closing.CompareAndSwap(false, true) {
		return
	}
	close(a.stopCh)
	a.applyMu.Lock()
	if a.relay != nil {
		_ = a.relay.Stop()
		a.relay = nil
	}
	_ = a.firewall.RemoveAll()
	a.applyMu.Unlock()

	a.mu.Lock()
	for name, proc := range a.managed {
		proc.Close()
		delete(a.managed, name)
	}
	a.mu.Unlock()

	if a.tray != nil {
		a.tray.Stop()
	}
	runtime.Quit(a.ctx)
}

// ConfigPath 返回配置文件路径
func (a *App) ConfigPath() string {
	return a.store.Path()
}
