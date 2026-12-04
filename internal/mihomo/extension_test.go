package mihomo

import (
	"gopkg.in/yaml.v3"
	"testing"
)

func TestBuildCandidatePreservesAndSeparates(t *testing.T) {
	src := []byte("proxies: [{name: A, type: socks5}, {name: B, type: socks5}]\nmixed-port: 7897\nmode: rule\ntun:\n  enable: false\nproxy-groups:\n  - name: Host\n    type: select\n    proxies: [A, B]\nrules: [MATCH,DIRECT]\n")
	out, err := BuildIsolatedConfig(src, []Node{{"A", "Socks5"}, {"B", "Vmess"}, {"DIRECT", "Direct"}}, "B", 17890)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err = yaml.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["mixed-port"] != 7897 || cfg["mode"] != "rule" {
		t.Fatalf("host settings changed")
	}
	groups := cfg["proxy-groups"].([]any)
	if len(groups) != 2 || mappingName(groups[0]) != "Host" || mappingName(groups[1]) != "ProcCage" {
		t.Fatal("bad groups")
	}
	l := cfg["listeners"].([]any)[0].(map[string]any)
	if l["listen"] != "127.0.0.1" || l["proxy"] != "ProcCage" || l["port"] != 17890 {
		t.Fatalf("bad dedicated listener")
	}
	group := groups[1].(map[string]any)
	if group["default-selected"] != "B" || len(group["proxies"].([]any)) != 2 {
		t.Fatal("unsafe selector")
	}
}
func TestRejectsUnsafeInputs(t *testing.T) {
	nodes := []Node{{"A", "Socks5"}, {"DIRECT", "Direct"}}
	for _, tt := range []struct {
		config, choice string
		port           int
	}{{"mixed-port: 7897\n", "A", 7897}, {"proxy-groups: [{name: ProcCage}]\n", "A", 17890}, {"listeners: [{name: proccage-socks}]\n", "A", 17890}, {"{}", "DIRECT", 17890}, {"{}", "missing", 17890}, {"{}", "A", 0}} {
		if _, err := BuildIsolatedConfig([]byte(tt.config), nodes, tt.choice, tt.port); err == nil {
			t.Fatalf("unsafe case accepted")
		}
	}
}
