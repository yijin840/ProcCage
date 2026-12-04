package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// AppConfig 是 ProcCage 的持久化配置
type AppConfig struct {
	ClashPort int `json:"clash_port"`
	// NodePort is the dedicated listener opened by the Clash Verge extension
	// script. 0 means "auto": try the well-known dedicated port, else fall back
	// to ClashPort. A dedicated port is what lets ProcCage switch nodes without
	// touching the group the user's other applications use.
	NodePort     int    `json:"node_port"`
	LockedIP     string `json:"locked_ip"`
	LockedRegion string `json:"locked_region"`
	KillSwitch   bool   `json:"kill_switch"`
	BlockUDP     bool   `json:"block_udp"`
	BlockIPv6    bool   `json:"block_ipv6"`
	SilentStart  bool   `json:"silent_start"`
	Apps         []App  `json:"apps"`
}

// App 是一个被托管的应用
type App struct {
	Name      string   `json:"name"`
	ExePath   string   `json:"exe_path"`
	Enabled   bool     `json:"enabled"`
	ScanDir   bool     `json:"scan_dir"`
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
	if cfg.ClashPort == 0 {
		cfg.ClashPort = 7890
	}
	if cfg.Apps == nil {
		cfg.Apps = []App{}
	}
	return cfg, nil
}

func (s *Store) Save(cfg *AppConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func defaultConfig() *AppConfig {
	return &AppConfig{
		ClashPort:    7890,
		LockedIP:     "",
		LockedRegion: "",
		KillSwitch:   true,
		BlockUDP:     true,
		BlockIPv6:    true,
		SilentStart:  false,
		Apps:         []App{},
	}
}
