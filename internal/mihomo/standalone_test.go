package mihomo

import (
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
)

func TestStandaloneConfigSelectsOnlyOneOutbound(t *testing.T) {
	source := []byte("proxies:\n  - {name: node-a, type: hysteria2, server: example.org, port: 443, password: secret-a}\n  - {name: node-b, type: trojan, server: other.org, password: secret-b}\nproxy-groups:\n  - {name: fallback, type: select, proxies: [node-a, node-b]}\nexternal-controller: 127.0.0.1:9090\n")
	b, err := StandaloneConfig(source, "node-a", 17898)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret-b") || strings.Contains(string(b), "fallback") || strings.Contains(string(b), "external-controller") {
		t.Fatal("copied unrelated configuration")
	}
	var got struct {
		Proxies []map[string]any `yaml:"proxies"`
		Rules   []string         `yaml:"rules"`
		Tun     struct {
			Enable bool `yaml:"enable"`
		} `yaml:"tun"`
	}
	if err := yaml.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Proxies) != 1 || got.Proxies[0]["name"] != "node-a" || len(got.Rules) != 1 || got.Rules[0] != "MATCH,node-a" || got.Tun.Enable {
		t.Fatal("unexpected outbound configuration")
	}
}

func TestStandaloneConfigRejectsAmbiguityAndDependencies(t *testing.T) {
	for _, source := range []string{
		"proxies: [{name: x, type: trojan}, {name: x, type: trojan}]",
		"proxies: [{name: x, type: trojan, dialer-proxy: other}]",
		"proxies: [{name: x, type: direct}]",
		"proxies: []",
	} {
		if _, err := StandaloneConfig([]byte(source), "x", 17898); err == nil {
			t.Errorf("unexpectedly accepted %q", source)
		}
	}
	if _, err := StandaloneConfig([]byte("proxies: [{name: DIRECT, type: trojan}]"), "DIRECT", 17898); err == nil {
		t.Fatal("accepted a built-in policy name")
	}
}

func TestStaticNodesExcludesAmbiguousAndNonProxyEntries(t *testing.T) {
	nodes, err := StaticNodes([]byte("proxies: [{name: duplicate, type: ss}, {name: duplicate, type: ss}, {name: valid, type: ss, password: private}, {name: forbidden, type: direct}]"))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].Name != "valid" || nodes[0].Type != "ss" {
		t.Fatalf("unexpected static nodes: %#v", nodes)
	}
}

func TestStandaloneInterfaceIsBoundToSelectedOutbound(t *testing.T) {
	b, err := StandaloneConfigForInterface([]byte("proxies: [{name: x, type: hysteria2, server: example.org, password: private}]"), "x", 17898, "Ethernet")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Proxies) != 1 || doc.Proxies[0]["interface-name"] != "Ethernet" {
		t.Fatal("physical interface not bound to selected outbound")
	}
}
