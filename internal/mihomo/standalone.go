package mihomo

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// StaticNodes returns names and protocol types only; credentials stay in the
// local source. Duplicate names are excluded because they cannot be selected
// safely without a stable identity.
func StaticNodes(source []byte) ([]Node, error) {
	var cfg nodeSource
	if err := yaml.Unmarshal(source, &cfg); err != nil {
		return nil, errors.New("无法解析节点来源")
	}
	routes, err := cfg.pool()
	if err != nil {
		return nil, err
	}
	var nodes []Node
	if routes != nil {
		for _, r := range routes {
			nodes = append(nodes, Node{Name: r.Name, Type: "Fallback"})
		}
		return nodes, nil
	}
	counts := map[string]int{}
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		counts[name]++
	}
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		typ, _ := p["type"].(string)
		if name != "" && counts[name] == 1 && usable(typ) {
			nodes = append(nodes, Node{Name: name, Type: typ})
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	return nodes, nil
}

// StandaloneConfig copies one static outbound or validated pool route from an authorized local
// configuration. The result contains credentials and must be handled as a secret.
// It deliberately does not copy providers, rules, selectors, controllers or TUN.
func StandaloneConfig(source []byte, chosen string, port int) ([]byte, error) {
	return StandaloneConfigForInterface(source, chosen, port, "")
}

// StandaloneConfigForInterface optionally binds the selected outbound to a
// physical interface; callers must independently verify the effective route.
func StandaloneConfigForInterface(source []byte, chosen string, port int, iface string) ([]byte, error) {
	if strings.TrimSpace(chosen) == "" || strings.ContainsAny(chosen, ",\r\n") || port < 1 || port > 65535 {
		return nil, errors.New("节点名称或专用端口无效")
	}
	switch strings.ToUpper(chosen) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "GLOBAL", "COMPATIBLE":
		return nil, errors.New("节点名称与内置策略冲突")
	}
	var cfg nodeSource
	if err := yaml.Unmarshal(source, &cfg); err != nil {
		return nil, errors.New("无法解析节点来源")
	}
	routes, err := cfg.pool()
	if err != nil {
		return nil, err
	}
	var group *poolGroup
	required := []string{chosen}
	if routes != nil {
		for i := range routes {
			if routes[i].Name == chosen {
				group = &routes[i]
				required = group.Proxies
				break
			}
		}
		if group == nil {
			return nil, errors.New("请重新选择线路组")
		}
	}
	wanted := map[string]bool{}
	for _, name := range required {
		wanted[name] = true
	}
	var selected []map[string]any
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		if !wanted[name] {
			continue
		}
		typ, _ := p["type"].(string)
		if !usable(typ) {
			return nil, errors.New("指定节点协议不受支持")
		}
		if via, ok := p["dialer-proxy"]; ok && strings.TrimSpace(fmt.Sprint(via)) != "" {
			return nil, errors.New("节点依赖其他代理，无法建立独立出口")
		}
		if iface != "" {
			p["interface-name"] = iface
		}
		selected = append(selected, p)
	}
	if len(selected) != len(wanted) {
		return nil, errors.New("指定节点不存在或名称不唯一")
	}
	out := map[string]any{
		"mixed-port":   port,
		"bind-address": "127.0.0.1",
		"allow-lan":    false,
		"mode":         "rule",
		"log-level":    "warning",
		"tun":          map[string]any{"enable": false},
		"proxies":      selected,
		"rules":        []string{"MATCH," + chosen},
	}
	if group != nil {
		out["proxy-groups"] = []poolGroup{*group}
	}
	b, err := yaml.Marshal(out)
	if err != nil {
		return nil, errors.New("无法生成专用节点配置")
	}
	return b, nil
}

// LatencyConfig builds a lightweight multi-node configuration for concurrent
// delay testing via Mihomo's native controller API. It keeps TUN disabled and
// binds only a loopback controller protected by secret.
func LatencyConfig(source []byte, controllerAddr, secret, iface string) ([]byte, error) {
	if strings.TrimSpace(controllerAddr) == "" {
		return nil, errors.New("测速控制地址无效")
	}
	var cfg nodeSource
	if err := yaml.Unmarshal(source, &cfg); err != nil {
		return nil, errors.New("无法解析节点来源")
	}
	counts := map[string]int{}
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		if name != "" {
			counts[name]++
		}
	}
	proxies := make([]any, 0, len(cfg.Proxies))
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		typ, _ := p["type"].(string)
		if name == "" || counts[name] != 1 || !usable(typ) {
			continue
		}
		if via, ok := p["dialer-proxy"]; ok && strings.TrimSpace(fmt.Sprint(via)) != "" {
			continue
		}
		if iface != "" {
			p["interface-name"] = iface
		}
		proxies = append(proxies, p)
	}
	if len(proxies) == 0 {
		return nil, errors.New("没有可供测速的节点")
	}
	out := map[string]any{
		"external-controller": controllerAddr,
		"secret":              secret,
		"allow-lan":           false,
		"mode":                "rule",
		"log-level":           "warning",
		"ipv6":                true,
		"tun":                 map[string]any{"enable": false},
		"dns": map[string]any{
			"enable":                  true,
			"ipv6":                    true,
			"enhanced-mode":           "normal",
			"default-nameserver":      []string{"223.5.5.5", "119.29.29.29"},
			"proxy-server-nameserver": []string{"223.5.5.5", "119.29.29.29"},
			"nameserver":              []string{"223.5.5.5", "119.29.29.29", "8.8.8.8"},
		},
		"proxies": proxies,
		"rules":   []string{"MATCH,DIRECT"},
	}
	routes, err := cfg.pool()
	if err != nil {
		return nil, err
	}
	if routes != nil {
		out["proxy-groups"] = routes
	}
	b, err := yaml.Marshal(out)
	if err != nil {
		return nil, errors.New("无法生成测速配置")
	}
	return b, nil
}
