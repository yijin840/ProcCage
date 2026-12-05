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
	var cfg struct {
		Proxies []struct {
			Name string `yaml:"name"`
			Type string `yaml:"type"`
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(source, &cfg); err != nil {
		return nil, errors.New("无法解析节点来源")
	}
	counts := map[string]int{}
	for _, p := range cfg.Proxies {
		counts[p.Name]++
	}
	var nodes []Node
	for _, p := range cfg.Proxies {
		if p.Name != "" && counts[p.Name] == 1 && usable(p.Type) {
			nodes = append(nodes, Node{Name: p.Name, Type: p.Type})
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	return nodes, nil
}

// StandaloneConfig copies exactly one static outbound from an authorized local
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
	var cfg struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(source, &cfg); err != nil {
		return nil, errors.New("无法解析节点来源")
	}
	var selected map[string]any
	for _, p := range cfg.Proxies {
		name, _ := p["name"].(string)
		if name != chosen {
			continue
		}
		if selected != nil {
			return nil, errors.New("节点名称不唯一")
		}
		selected = p
	}
	if selected == nil {
		return nil, errors.New("指定节点不在此静态配置中")
	}
	typ, _ := selected["type"].(string)
	if !usable(typ) {
		return nil, errors.New("指定节点协议不受支持")
	}
	// Referencing another outbound would silently introduce dependencies and
	// potentially route through an unauthorized node.
	if via, ok := selected["dialer-proxy"]; ok && strings.TrimSpace(fmt.Sprint(via)) != "" {
		return nil, errors.New("节点依赖其他代理，无法建立独立出口")
	}
	if iface != "" {
		selected["interface-name"] = iface
	}
	out := map[string]any{
		"mixed-port":   port,
		"bind-address": "127.0.0.1",
		"allow-lan":    false,
		"mode":         "rule",
		"log-level":    "warning",
		"tun":          map[string]any{"enable": false},
		"proxies":      []any{selected},
		"rules":        []string{"MATCH," + chosen},
	}
	b, err := yaml.Marshal(out)
	if err != nil {
		return nil, errors.New("无法生成专用节点配置")
	}
	return b, nil
}
