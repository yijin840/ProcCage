package mihomo

import (
	"errors"
	"strings"
)

// Only expose a pool's visible choices when each selector wraps exactly one
// static fallback. Rebuild the fallback without importing routing or providers.
type poolGroup struct {
	Name       string
	Type       string
	Hidden     bool
	Proxies    []string
	URL        string
	Interval   int
	Timeout    int
	Lazy       bool
	Expected   string   `yaml:"expected-status,omitempty"`
	Use        []string `yaml:"use,omitempty"`
	IncludeAll bool     `yaml:"include-all,omitempty"`
}
type nodeSource struct {
	Proxies []map[string]any
	Groups  []poolGroup `yaml:"proxy-groups"`
}

func (cfg nodeSource) pool() ([]poolGroup, error) {

	groups := map[string]poolGroup{}
	counts := map[string]int{}
	for _, g := range cfg.Groups {
		groups[g.Name] = g
		counts[g.Name]++
	}
	// A single visible selector must own the entire set of choices.
	// Leave unrelated or mixed profiles on the normal node discovery path.
	var top poolGroup
	for _, g := range cfg.Groups {
		if g.Hidden || g.Type != "select" || len(g.Proxies) == 0 {
			continue
		}
		if top.Name != "" {
			return nil, nil
		}
		top = g
	}
	if top.Name == "" || top.IncludeAll || len(top.Use) > 0 {
		return nil, nil
	}
	for _, name := range top.Proxies {
		s := groups[name]
		if !s.Hidden || s.Type != "select" || len(s.Proxies) != 1 {
			return nil, nil
		}
		f := groups[s.Proxies[0]]
		if !f.Hidden || f.Type != "fallback" {
			return nil, nil
		}
	}
	root := top.Name
	leaves := map[string]bool{}
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		typ, _ := p["type"].(string)
		counts[name]++
		leaves[name] = usable(typ) && p["dialer-proxy"] == nil && validPolicy(name)
	}
	invalid := errors.New("线路组存在无效或不安全的引用，请刷新订阅")
	if counts[root] != 1 || top.Type != "select" || len(top.Proxies) == 0 {
		return nil, invalid
	}
	seen := map[string]bool{}
	var routes []poolGroup
	for _, name := range top.Proxies {
		s := groups[name]
		if !validPolicy(name) || seen[name] || counts[name] != 1 || s.Type != "select" || len(s.Proxies) != 1 || len(s.Use) > 0 || s.IncludeAll {
			return nil, invalid
		}
		seen[name] = true
		f := groups[s.Proxies[0]]
		if counts[f.Name] != 1 || f.Type != "fallback" || len(f.Proxies) == 0 || len(f.Use) > 0 || f.IncludeAll {
			return nil, invalid
		}
		for _, id := range f.Proxies {
			if counts[id] != 1 || !leaves[id] {
				return nil, invalid
			}
		}
		f.Name = name
		f.Hidden = false
		routes = append(routes, f)
	}
	return routes, nil
}

func validPolicy(name string) bool {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, ",\r\n") {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "GLOBAL", "COMPATIBLE":
		return false
	}
	return true
}
