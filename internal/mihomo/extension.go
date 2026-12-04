package mihomo

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// GroupName is the dedicated proxy group ProcCage is allowed to touch. Every
// selector call is scoped to this name; the user's own groups are never read
// for switching and never written.
const GroupName = "ProcCage-Node"

// ManagedPort is the dedicated mixed/socks port the extension script opens.
// It must differ from the port the user's existing applications use.
const ManagedPort = 7898

const managedName = GroupName
const managedListener = "proccage-socks"

// BuildIsolatedConfig builds an in-memory candidate only; it never changes the
// running core or writes the (potentially secret) input to disk.
func BuildIsolatedConfig(original []byte, nodes []Node, chosen string, port int) ([]byte, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("专用端口无效")
	}
	var cfg map[string]any
	if err := yaml.Unmarshal(original, &cfg); err != nil || cfg == nil {
		return nil, errors.New("无法解析 Clash 配置")
	}
	groups, err := sequence(cfg, "proxy-groups")
	if err != nil {
		return nil, err
	}
	listeners, err := sequence(cfg, "listeners")
	if err != nil {
		return nil, err
	}
	for _, item := range groups {
		if mappingName(item) == managedName {
			return nil, errors.New("专用策略组名称已存在，未更改配置")
		}
	}
	for _, item := range listeners {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if mappingName(m) == managedListener {
			return nil, errors.New("专用监听器名称已存在，未更改配置")
		}
		if v, ok := m["port"]; ok && fmt.Sprint(v) == fmt.Sprint(port) {
			return nil, errors.New("专用端口已被现有监听器使用")
		}
	}
	for _, key := range []string{"mixed-port", "socks-port", "port", "redir-port", "tproxy-port"} {
		if v, ok := cfg[key]; ok && fmt.Sprint(v) == fmt.Sprint(port) {
			return nil, errors.New("专用端口与现有代理端口冲突")
		}
	}
	// A controller may include provider/runtime-only names not present in this
	// snapshot. Do not generate references that would make a reload fail.
	rawProxies, err := sequence(cfg, "proxies")
	if err != nil {
		return nil, err
	}
	staticNames := map[string]bool{}
	for _, item := range rawProxies {
		if n := mappingName(item); n != "" {
			staticNames[n] = true
		}
	}
	seen := map[string]bool{}
	names := []string{}
	found := false
	for _, node := range nodes {
		n := strings.TrimSpace(node.Name)
		if n == "" || !usable(node.Type) || !staticNames[n] || seen[n] {
			continue
		}
		seen[n] = true
		names = append(names, n)
		if n == chosen {
			found = true
		}
	}
	if !found {
		return nil, errors.New("请选择可用的独立代理节点")
	}
	group := map[string]any{"name": managedName, "type": "select", "proxies": names, "default-selected": chosen}
	listener := map[string]any{"name": managedListener, "type": "socks", "listen": "127.0.0.1", "port": port, "proxy": managedName, "users": []any{}}
	cfg["proxy-groups"] = append(groups, group)
	cfg["listeners"] = append(listeners, listener)
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return nil, errors.New("无法生成 Clash 配置")
	}
	return out, nil
}
func sequence(cfg map[string]any, key string) ([]any, error) {
	v, ok := cfg[key]
	if !ok || v == nil {
		return []any{}, nil
	}
	values, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("Clash 配置中的 %s 格式不受支持", key)
	}
	return values, nil
}
func mappingName(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m["name"].(string)
	return s
}
