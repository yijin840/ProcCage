package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ConnectMode selects how ProcCage finds its Clash channel.
const (
	// ModeAuto discovers the local Clash controller and the dedicated
	// listener automatically. It is the default and exposes no extra fields.
	ModeAuto = "auto"
	// ModeManual is for the two cases auto cannot cover: a dedicated port that
	// differs from the well-known one, and a controller that cannot be
	// discovered automatically.
	ModeManual = "manual"
)

// AppConfig 是 ProcCage 的持久化配置
type AppConfig struct {
	SubscriptionID string `json:"subscription_id,omitempty"`
	CorePath       string `json:"core_path,omitempty"`
	EgressService  string `json:"egress_service,omitempty"`
	// DedicatedNode is a local node name, not a copied credential. The actual
	// outbound definition is loaded from the authorized source at startup.
	DedicatedNode string `json:"dedicated_node,omitempty"`
	// DedicatedInterface records the physical interface selected for the
	// independent core; reachability must be verified again before use.
	DedicatedInterface string `json:"dedicated_interface,omitempty"`
	// DedicatedPort is the last verified listener port, retained for recovery
	// even after the core stops. It contains no node credentials.
	DedicatedPort int `json:"dedicated_port,omitempty"`
	// ClashPort is the user's own mixed port. It is used only to report
	// whether Clash itself is running; ProcCage never dials it as an upstream,
	// because doing so would silently move managed traffic onto a channel where
	// the dedicated node selection has no effect.
	ClashPort int `json:"clash_port"`

	// ConnectMode is "auto" or "manual". An empty value is treated as auto so
	// an existing config file keeps working.
	ConnectMode string `json:"connect_mode"`

	// NodePort is the dedicated listener opened by the Clash Verge extension
	// script. 0 means the well-known dedicated port. A dedicated port is what
	// lets ProcCage switch nodes without touching the group the user's other
	// applications use.
	NodePort int `json:"node_port"`

	// ControllerAddr and ControllerSecret are only consulted in manual mode,
	// for a controller that automatic discovery cannot reach. The secret is
	// never returned to the frontend.
	ControllerAddr   string `json:"controller_addr"`
	ControllerSecret string `json:"controller_secret"`

	LockedIP     string `json:"locked_ip"`
	LockedRegion string `json:"locked_region"`
	// KillSwitch, BlockUDP and BlockIPv6 are always on. They are persisted so
	// an old file that turned them off is rewritten on load, but no API can
	// turn them off.
	KillSwitch  bool  `json:"kill_switch"`
	BlockUDP    bool  `json:"block_udp"`
	BlockIPv6   bool  `json:"block_ipv6"`
	SilentStart bool  `json:"silent_start"`
	Apps        []App `json:"apps"`
}

// App 是一个被托管的应用
type App struct {
	PackageFamily string `json:"package_family,omitempty"`
	Name          string `json:"name"`
	ExePath       string `json:"exe_path"`
	Enabled       bool   `json:"enabled"`
	// ScanDir enables the directory scan that finds sibling executables.
	ScanDir bool `json:"scan_dir"`
	// Processes holds process names discovered for this app. Only paths inside
	// the application's own install directory are ever turned into firewall
	// rules; shared interpreters are excluded by name.
	Processes []string `json:"processes"`
}

// Store 负责配置读写，带文件锁避免并发写坏
type Store struct {
	mu   sync.Mutex
	path string
}

func NewStore(dir string) *Store {
	return &Store{path: filepath.Join(dir, "config.json")}
}

func (s *Store) Path() string { return s.path }

func (s *Store) Load() (*AppConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg := &AppConfig{}
	b, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return defaultConfig(), nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, err
	}
	Normalize(cfg)
	return cfg, nil
}

// Normalize repairs values that must never be absent or disabled. It is the
// single place that enforces the forced protection switches, so a hand-edited
// or downgraded config file cannot quietly turn them back off.
func Normalize(cfg *AppConfig) {
	if cfg.ClashPort == 0 {
		cfg.ClashPort = 7897
	}
	if cfg.ConnectMode != ModeManual {
		cfg.ConnectMode = ModeAuto
	}
	if cfg.Apps == nil {
		cfg.Apps = []App{}
	}
	// Legacy settings must never reactivate the retired firewall/hook path.
	cfg.KillSwitch = false
	cfg.BlockUDP = false
	cfg.BlockIPv6 = false
}

func (s *Store) Save(cfg *AppConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0644); err != nil {
		return fmt.Errorf("写入本地配置文件失败: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("保存本地配置文件失败: %w", err)
	}
	return nil
}

func defaultConfig() *AppConfig {
	cfg := &AppConfig{
		ClashPort:   7897,
		ConnectMode: ModeAuto,
		Apps:        []App{},
	}
	Normalize(cfg)
	return cfg
}
