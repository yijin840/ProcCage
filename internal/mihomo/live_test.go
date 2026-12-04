package mihomo

import (
	"gopkg.in/yaml.v3"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// This opt-in test reads only local node metadata and never logs names or credentials.
func TestLiveVergeReadOnly(t *testing.T) {
	if os.Getenv("PROCCAGE_TEST_VERGE") != "1" {
		t.Skip("explicit opt-in required")
	}
	dir := filepath.Join(os.Getenv("APPDATA"), "io.github.clash-verge-rev.clash-verge-rev")
	cfg, err := LoadVergeConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := ListNodes(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("节点查询成功，共 %d 条；未输出节点名称或订阅信息", len(nodes))
	if len(nodes) == 0 {
		t.Fatal("没有可供测试的节点")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "clash-verge.yaml"))
	if err != nil {
		t.Fatal("无法读取配置")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	var parsed struct {
		Proxies []struct {
			Name string `yaml:"name"`
		} `yaml:"proxies"`
		Providers map[string]any `yaml:"proxy-providers"`
	}
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatal("解析配置失败")
	}
	known := map[string]bool{}
	for _, p := range parsed.Proxies {
		known[p.Name] = true
	}
	matched := 0
	unmatchedTypes := map[string]int{}
	for _, n := range nodes {
		if known[n.Name] {
			matched++
		} else {
			unmatchedTypes[n.Type]++
		}
	}
	t.Logf("UNMATCHED_TYPES=%v", unmatchedTypes)
	t.Logf("STATIC_NODES=%d MATCHED=%d PROVIDERS=%d", len(parsed.Proxies), matched, len(parsed.Providers))
	chosen := ""
	for _, n := range nodes {
		if known[n.Name] {
			chosen = n.Name
			break
		}
	}
	if chosen == "" {
		t.Fatal("未找到配置内的可用节点")
	}
	candidate, err := BuildIsolatedConfig(raw, nodes, chosen, port)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidate) == 0 {
		t.Fatal("未生成候选配置")
	}
	t.Log("已在内存生成候选配置，未写入文件或应用")
}
