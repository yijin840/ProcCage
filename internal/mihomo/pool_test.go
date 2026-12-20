package mihomo

import (
	"strings"
	"testing"
)

const poolSample = `
proxies:
 - {name: a, type: trojan}
 - {name: b, type: vless}
 - {name: c, type: ss, password: unrelated}
proxy-groups:
 - {name: Routes, type: select, proxies: [Route-A]}
 - {name: Route-A, type: select, hidden: true, proxies: ["\u2060"]}
 - {name: "\u2060", type: fallback, hidden: true, proxies: [b,a], interval: 300, url: https://www.gstatic.com/generate_204}
`

func TestPoolRoute(t *testing.T) {
	nodes, e := StaticNodes([]byte(poolSample))
	if e != nil || len(nodes) != 1 || nodes[0].Name != "Route-A" {
		t.Fatal("list", e)
	}
	b, e := StandaloneConfigForInterface([]byte(poolSample), "Route-A", 12345, "Ethernet")
	if e != nil || strings.Contains(string(b), "unrelated") || strings.Count(string(b), "interface-name: Ethernet") != 2 || !strings.Contains(string(b), "MATCH,Route-A") {
		t.Fatal("route", e)
	}
	for _, bad := range []string{"DIRECT", "unknown", "Route-A"} {
		if _, e := StandaloneConfig([]byte(strings.Replace(poolSample, "[b,a]", "[b,"+bad+"]", 1)), "Route-A", 12345); e == nil {
			t.Fatal("invalid member accepted")
		}
	}
}
func TestPoolLatency(t *testing.T) {
	b, err := LatencyConfig([]byte(poolSample), "127.0.0.1:9090", "test", "")
	if err != nil || !strings.Contains(string(b), "name: Route-A") || !strings.Contains(string(b), "type: fallback") {
		t.Fatal("missing latency route", err)
	}
}
func TestOrdinaryGroupsKeepStaticNodes(t *testing.T) {
	nodes, e := StaticNodes([]byte(strings.ReplaceAll(poolSample, "hidden: true", "hidden: false")))
	if e != nil || len(nodes) != 3 || nodes[0].Name != "a" {
		t.Fatal("unexpected node list", e)
	}
}
