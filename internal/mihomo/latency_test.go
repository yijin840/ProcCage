package mihomo

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNodeDelayUsesSpecifiedNodeAndCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies/日本 02/delay" || r.URL.Query().Get("url") != latencyURL || r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"delay":147}`)
	}))
	defer server.Close()
	cfg := LocalConfig{Manual: true, Controller: strings.TrimPrefix(server.URL, "http://"), Secret: "secret"}
	ms, reached, err := NodeDelay(cfg, "日本 02")
	if err != nil || !reached || ms != 147 {
		t.Fatalf("delay=%d reached=%v err=%v", ms, reached, err)
	}
}

func TestNodeDelayReportsTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "timeout", http.StatusGatewayTimeout) }))
	defer server.Close()
	_, reached, err := NodeDelay(LocalConfig{Manual: true, Controller: strings.TrimPrefix(server.URL, "http://")}, "test")
	if !reached || err == nil {
		t.Fatalf("reached=%v err=%v", reached, err)
	}
}

func TestLatencyConfigBuildsMultiNodeController(t *testing.T) {
	source := []byte(`
proxies:
  - name: node-a
    type: trojan
    server: 1.2.3.4
    port: 443
  - name: node-b
    type: hysteria2
    server: 5.6.7.8
    port: 20000
  - name: chain-node
    type: vless
    server: 9.9.9.9
    port: 443
    dialer-proxy: node-a
`)
	out, err := LatencyConfig(source, "127.0.0.1:19090", "secret123", "以太网")
	if err != nil {
		t.Fatalf("LatencyConfig failed: %v", err)
	}
	text := string(out)
	for _, want := range []string{"127.0.0.1:19090", "secret123", "node-a", "node-b", "interface-name: 以太网", "proxy-server-nameserver"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in config:\n%s", want, text)
		}
	}
	if strings.Contains(text, "chain-node") {
		t.Fatalf("dialer-proxy node should be excluded:\n%s", text)
	}
}
