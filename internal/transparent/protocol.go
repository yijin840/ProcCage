package transparent

import (
	"path/filepath"
	"sort"
	"strings"
)

const (
	ModeProxy = "proxy"
	ModeBlock = "block"
)

// ApplySpec describes the exact transparent proxy policy to enforce.
type ApplySpec struct {
	ClashPort     uint16   `json:"clash_port"`
	DedicatedPort uint16   `json:"dedicated_port"`
	ExcludedPID   uint32   `json:"excluded_pid"`
	Mode          string   `json:"mode"`
	Paths         []string `json:"paths"`
}

// Request is a single JSON-line command sent from the unprivileged main process
// to the elevated ProcCageHelper over the private named pipe.
type Request struct {
	Cmd  string     `json:"cmd"`
	Spec *ApplySpec `json:"spec,omitempty"`
}

// FlowItem represents one active proxied TCP/UDP flow reported by ProxyBridgeCore.
type FlowItem struct {
	ID       uint64 `json:"id"`
	PID      uint32 `json:"pid"`
	Port     uint16 `json:"port"`
	IsUDP    bool   `json:"is_udp"`
	IsIPv6   bool   `json:"is_ipv6"`
	Process  string `json:"process"`
	Host     string `json:"host"`
	Sent     uint64 `json:"sent"`
	Received uint64 `json:"received"`
}

// Response is a single JSON-line reply from ProcCageHelper.
type Response struct {
	OK           bool       `json:"ok"`
	Error        string     `json:"error,omitempty"`
	HelperPID    uint32     `json:"helper_pid,omitempty"`
	Started      bool       `json:"started"`
	ActiveRules  int        `json:"active_rules"`
	TCPRelayPort uint16     `json:"tcp_relay_port,omitempty"`
	UDPRelayPort uint16     `json:"udp_relay_port,omitempty"`
	Flows        []FlowItem `json:"flows,omitempty"`
}

// Status is the observable runtime state of the transparent proxy manager.
type Status struct {
	HelperRunning  bool
	HelperPID      uint32
	EngineStarted  bool
	ActiveRules    int
	Mode           string
	DedicatedPort  uint16
	ClashPort      uint16
	TCPRelayPort   uint16
	UDPRelayPort   uint16
	NeedsElevation bool
	LastError      string
}

// NormalizeSpec deduplicates and sorts executable paths case-insensitively and
// clamps mode to ModeProxy/ModeBlock (fail-closed when DedicatedPort == 0).
func NormalizeSpec(s ApplySpec) ApplySpec {
	mode := s.Mode
	if mode != ModeProxy || s.DedicatedPort == 0 {
		mode = ModeBlock
	}
	seen := make(map[string]struct{}, len(s.Paths))
	paths := make([]string, 0, len(s.Paths))
	for _, raw := range s.Paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		key := strings.ToLower(p)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		paths = append(paths, p)
	}
	sort.Slice(paths, func(i, j int) bool {
		return strings.ToLower(paths[i]) < strings.ToLower(paths[j])
	})
	dedPort := s.DedicatedPort
	if mode == ModeBlock {
		dedPort = 0
	}
	return ApplySpec{
		ClashPort:     s.ClashPort,
		DedicatedPort: dedPort,
		ExcludedPID:   s.ExcludedPID,
		Mode:          mode,
		Paths:         paths,
	}
}

// SpecEqual reports whether two normalized specs are equivalent.
func SpecEqual(a, b ApplySpec) bool {
	na := NormalizeSpec(a)
	nb := NormalizeSpec(b)
	if na.ClashPort != nb.ClashPort ||
		na.DedicatedPort != nb.DedicatedPort ||
		na.ExcludedPID != nb.ExcludedPID ||
		na.Mode != nb.Mode ||
		len(na.Paths) != len(nb.Paths) {
		return false
	}
	for i := range na.Paths {
		if !strings.EqualFold(na.Paths[i], nb.Paths[i]) {
			return false
		}
	}
	return true
}
