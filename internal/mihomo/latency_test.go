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
