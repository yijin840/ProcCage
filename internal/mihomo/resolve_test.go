package mihomo

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// In manual mode the address the user typed must be used as given, without
// reading the Verge config at all. This is the case where automatic discovery
// failed, so falling back to the file would reproduce the failure.
func TestResolveManualUsesTypedAddress(t *testing.T) {
	dir := t.TempDir() // deliberately contains no clash-verge.yaml
	cfg, err := Resolve(dir, true, "127.0.0.1:19090", "s3cret")
	if err != nil {
		t.Fatalf("manual resolve must not require the config file: %v", err)
	}
	if !cfg.Manual || cfg.Controller != "127.0.0.1:19090" || cfg.Secret != "s3cret" {
		t.Fatalf("manual values not honoured: %+v", cfg)
	}
}

// A manual entry that points off-machine is refused, because the control
// secret must never be sent to a host the user did not intend.
func TestResolveManualRejectsNonLoopback(t *testing.T) {
	if _, err := Resolve(t.TempDir(), true, "192.0.2.10:9090", "s"); err == nil {
		t.Fatal("non-loopback controller accepted")
	}
}

// A blank manual address must not disable discovery; it falls back to the file.
func TestResolveManualBlankFallsBackToFile(t *testing.T) {
	dir := t.TempDir()
	body := "external-controller: 127.0.0.1:9999\nsecret: file-secret\n"
	if err := os.WriteFile(filepath.Join(dir, "clash-verge.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Resolve(dir, true, "   ", "")
	if err != nil {
		t.Fatalf("blank manual entry should still discover: %v", err)
	}
	if cfg.Controller != "127.0.0.1:9999" || cfg.Secret != "file-secret" {
		t.Fatalf("file values not used: %+v", cfg)
	}
	if !cfg.Manual {
		t.Fatal("a fallback discovery in manual mode must stay marked manual")
	}
}

// Automatic mode ignores manual fields entirely, so a stale typed address
// cannot override the running configuration.
func TestResolveAutoIgnoresManualFields(t *testing.T) {
	dir := t.TempDir()
	body := "external-controller-pipe: \\\\.\\pipe\\verge-mihomo\nsecret: real\n"
	if err := os.WriteFile(filepath.Join(dir, "clash-verge.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Resolve(dir, false, "127.0.0.1:1", "stale")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Manual {
		t.Fatal("auto mode must not be marked manual")
	}
	if cfg.Secret != "real" || cfg.Pipe == "" {
		t.Fatalf("auto mode must read the file: %+v", cfg)
	}
}

// With manual mode set, the typed controller is tried before any discovered
// pipe. Otherwise a pipe that exists but answers the wrong core would win.
func TestListNodesPrefersManualController(t *testing.T) {
	hits := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, `{"proxies":{"n":{"name":"n","type":"Trojan"}}}`)
	}))
	defer s.Close()
	addr := strings.TrimPrefix(s.URL, "http://")

	nodes, err := ListNodes(LocalConfig{Controller: addr, Manual: true})
	if err != nil {
		t.Fatalf("manual list failed: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Name != "n" {
		t.Fatalf("unexpected nodes: %+v", nodes)
	}
	if hits == 0 {
		t.Fatal("manual controller was never queried")
	}
}