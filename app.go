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
	"ProcCage/internal/engine"
	"ProcCage/internal/fallback"
	"ProcCage/internal/tray"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// ViewState 是前端三态：online / offline / drift
type ViewState struct {
	Mode        string       `json:"mode"` // online | offline | drift
	Badge       string       `json:"badge"`
	ClashText   string       `json:"clashText"`
	ClashOK     bool         `json:"clashOK"`
	Region      string       `json:"region"`
	IPLocked    bool         `json:"ipLocked"`
	SystemProxy bool         `json:"systemProxy"`
	TUN         bool         `json:"tun"`
	Apps        []config.App `json:"apps"`
	EngineAlive bool         `json:"engineAlive"`
	DriftFrom   string       `json:"driftFrom"`
	DriftTo     string       `json:"driftTo"`
	LastError   string       `json:"lastError"`
	ClashPort   int          `json:"clashPort"`
	KillSwitch  bool         `json:"killSwitch"`
	BlockUDP    bool         `json:"blockUDP"`
	BlockIPv6   bool         `json:"blockIPv6"`
	SilentStart bool         `json:"silentStart"`
}

// App 是绑定到前端的后端对象
type App struct {
	ctx          context.Context
	mu           sync.Mutex
	applyMu      sync.Mutex
	refreshMu    sync.Mutex
	cfgDir       string
	binDir       string
	store        *config.Store
	cfg          *config.AppConfig
	engine       *engine.Manager
	firewall     *fallback.Firewall
	tray         *tray.Tray
	state        ViewState
	lastIP       string
	driftLatched bool
	stopCh       chan struct{}
	winVisible   atomic.Bool
}

func NewApp() *App {
	exe, err := os.Executable()
	if err != nil {
		exe = "."
	}
	base := filepath.Dir(exe)
	cfgDir := filepath.Join(base, "data")
	binDir := filepath.Join(base, "bin")
	if _, err := os.Stat(filepath.Join(binDir, "ProxyBridge_CLI.exe")); err != nil {
		installed := filepath.Join(os.Getenv("ProgramFiles"), "ProxyBridge")
		if _, err := os.Stat(filepath.Join(installed, "ProxyBridge_CLI.exe")); err == nil {
			binDir = installed
		}
	}
	_ = os.MkdirAll(cfgDir, 0755)
	_ = os.MkdirAll(binDir, 0755)

	a := &App{
		cfgDir:   cfgDir,
		binDir:   binDir,
		store:    config.NewStore(cfgDir),
		engine:   engine.NewManager(binDir, cfgDir),
		firewall: fallback.New(),
		state:    ViewState{Apps: []config.App{}},
		stopCh:   make(chan struct{}),
	}
	return a
}

// startup 由 Wails 在窗口就绪时调用
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	cfg, err := a.store.Load()
	if err != nil {
		a.setError(err.Error())
	}
	a.mu.Lock()
	if cfg == nil {
		cfg = &config.AppConfig{ClashPort: 7890, KillSwitch: true, BlockUDP: true, BlockIPv6: true, Apps: []config.App{}}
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

	// 控制面轮询 + 引擎监控
	go a.pollLoop()
	go a.watchEngine()

	// 启动时先检测上游，再决定规则。
	go func() { _ = a.ApplyState("offline"); a.refresh() }()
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

// watchEngine 监控引擎异常退出，触发防火墙兜底
func (a *App) watchEngine() {
	ch, _ := a.engine.Exited()
	for {
		select {
		case <-a.stopCh:
			return
		case <-ch:
			a.applyMu.Lock()
			a.mu.Lock()
			cfg := *a.cfg
			cfg.Apps = append([]config.App(nil), a.cfg.Apps...)
			a.mu.Unlock()
			if cfg.KillSwitch {
				for _, path := range managedPaths(&cfg) {
					if err := a.firewall.Block(path); err != nil {
						a.setError(err.Error())
					}
				}
			}
			a.mu.Lock()
			a.state.EngineAlive = false
			a.state.Badge = "引擎异常"
			a.state.LastError = "转发引擎异常退出，请检查防火墙与引擎"
			a.mu.Unlock()
			a.applyMu.Unlock()
			a.notifyFrontend()
		}
	}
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
	if alive {
		egress, _ = control.ProbeEgress(cfg.ClashPort)
	}

	systemProxy := control.SystemProxyOn()
	tun := control.TunOn()

	newMode := "online"
	badge := "规则未验证"
	if !alive {
		if cfg.KillSwitch {
			newMode = "offline"
			badge = "已熔断"
		} else {
			newMode = "offline"
			badge = "Clash 未运行"
		}
	} else if cfg.LockedIP != "" && egress == nil {
		newMode = "offline"
		badge = "出口检测失败"
	} else if cfg.LockedIP != "" && egress != nil && (egress.IP != cfg.LockedIP || driftLatched) {
		newMode = "drift"
		badge = "IP 漂移"
		a.mu.Lock()
		a.driftLatched = true
		a.mu.Unlock()
	}

	a.mu.Lock()
	st := &a.state
	st.ClashOK = alive
	st.SystemProxy = systemProxy
	st.TUN = tun
	st.EngineAlive = a.engine.Running()
	if !st.EngineAlive {
		badge = "引擎未运行"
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

	if newMode != prevMode || !a.engine.Running() {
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

// ApplyState 按状态机重写 profile 并重启引擎；恢复时先删应急防火墙规则
func (a *App) ApplyState(mode string) error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	a.mu.Lock()
	cfgCopy := *a.cfg
	cfgCopy.Apps = append([]config.App(nil), a.cfg.Apps...)
	cfg := &cfgCopy
	a.mu.Unlock()
	// Windows Firewall blocks remain in force through the engine restart.
	if cfg.KillSwitch || mode == "drift" {
		for _, path := range managedPaths(cfg) {
			if err := a.firewall.Block(path); err != nil {
				a.setError(err.Error())
				return err
			}
		}
	}
	if cfg == nil {
		return fmt.Errorf("config not loaded")
	}

	engineMode := engine.ModeOnline
	if (mode == "offline" && cfg.KillSwitch) || mode == "drift" {
		engineMode = engine.ModeBlocked
	}
	if _, err := a.engine.RenderAndApply(cfg, engineMode); err != nil {
		a.setError(err.Error())

		return err
	}

	// A live process is necessary but does not prove successful packet interception.
	time.Sleep(800 * time.Millisecond)
	if !a.engine.Running() {
		err := fmt.Errorf("转发引擎启动后退出，保留防火墙阻断")
		a.setError(err.Error())
		return err
	}
	if mode == "offline" && cfg.KillSwitch || mode == "drift" {
		if err := a.firewall.Retain(managedPaths(cfg)); err != nil {
			a.setError(err.Error())
			return err
		}
	}
	if mode == "online" || (mode == "offline" && !cfg.KillSwitch) {
		if err := a.firewall.UnblockAll(); err != nil {
			a.setError(err.Error())
			return err
		}
	}
	a.mu.Lock()
	a.state.LastError = ""
	a.mu.Unlock()
	return nil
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
		out, err := exec.Command("schtasks.exe", "/Delete", "/TN", "ProcCage", "/F").CombinedOutput()
		if err != nil {
			return fmt.Errorf("关闭开机启动失败: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	out, err := exec.Command("schtasks.exe", "/Create", "/TN", "ProcCage", "/SC", "ONLOGON", "/RL", "HIGHEST", "/TR", `"`+exe+`" --silent`, "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("设置开机启动失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// OpenConfigDir 打开配置目录
func (a *App) OpenConfigDir() {
	_ = exec.Command("explorer.exe", a.cfgDir).Start()
}

// Quit 退出程序（先停引擎，再删应急规则）
func (a *App) Quit() {
	_ = a.engine.Stop()
	_ = a.firewall.UnblockAll()
	close(a.stopCh)
	if a.tray != nil {
		a.tray.Stop()
	}
	runtime.Quit(a.ctx)
}

// ConfigPath 返回配置文件路径
func (a *App) ConfigPath() string {
	return a.store.Path()
}
