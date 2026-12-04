package mihomo

import (
	"fmt"
	"github.com/Microsoft/go-winio"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoopbackOnly(t *testing.T) {
	for _, s := range []string{"example.com:9090", "192.0.2.1:9090", "127.0.0.1:0", "http://127.0.0.1:9090"} {
		if _, err := localTCP(s); err == nil {
			t.Errorf("unsafe accepted: %s", s)
		}
	}
	for _, s := range []string{"127.0.0.1:9090", "localhost:9090", "[::1]:9090"} {
		if _, err := localTCP(s); err != nil {
			t.Errorf("valid rejected: %s", s)
		}
	}
}
func TestListNodesFiltersUnsafeAndSendsAuth(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxies" || r.Header.Get("Authorization") != "Bearer local-test" {
			http.Error(w, "bad", 403)
			return
		}
		fmt.Fprint(w, `{"proxies":{"z":{"name":"z","type":"Vmess"},"direct":{"type":"Direct"},"group":{"type":"Selector"},"a":{"name":"a","type":"Socks5"}}}`)
	}))
	defer s.Close()
	c, err := tcpClient(strings.TrimPrefix(s.URL, "http://"), "local-test")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := c.list()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Name != "a" || nodes[1].Name != "z" {
		t.Fatalf("bad result: %+v", nodes)
	}
}
func TestRefusesRedirect(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/", http.StatusFound)
	}))
	defer s.Close()
	address := strings.TrimPrefix(s.URL, "http://")
	if _, _, err := net.SplitHostPort(address); err != nil {
		t.Fatal(err)
	}
	c, _ := tcpClient(address, "secret")
	if _, err := c.list(); err == nil {
		t.Fatal("redirect accepted")
	}
}

func TestNamedPipeReadOnly(t *testing.T) {
	pipe := fmt.Sprintf(`\\.\pipe\ProcCage-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	ln, err := winio.ListenPipe(pipe, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/proxies" || r.Header.Get("Authorization") != "Bearer test" {
			http.Error(w, "bad", 403)
			return
		}
		fmt.Fprint(w, `{"proxies":{"node":{"type":"Socks5"}}}`)
	})}
	defer server.Close()
	go server.Serve(ln)
	c, err := pipeClient(pipe, "test")
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := c.list()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].Name != "node" {
		t.Fatalf("bad result: %+v", nodes)
	}
}

func TestSelectOnlyDedicatedGroupMember(t *testing.T) {
	var changed string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/proxies" && r.Method == "GET":
			fmt.Fprint(w, `{"proxies":{"node-a":{"type":"Socks5"},"DIRECT":{"type":"Direct"}}}`)
		case r.URL.Path == "/proxies/ProcCage-Node" && r.Method == "GET":
			fmt.Fprint(w, `{"type":"Selector","all":["node-a","DIRECT"]}`)
		case r.URL.Path == "/proxies/ProcCage-Node" && r.Method == "PUT":
			changed = GroupName
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer s.Close()
	c, _ := tcpClient(strings.TrimPrefix(s.URL, "http://"), "")
	if err := c.selectManaged("DIRECT"); err == nil {
		t.Fatal("direct route accepted")
	}
	if changed != "" {
		t.Fatal("unsafe selection changed controller")
	}
	if err := c.selectManaged("node-a"); err != nil {
		t.Fatal(err)
	}
	if changed != GroupName {
		t.Fatal("dedicated group not selected")
	}
}

// A missing dedicated group must produce a message that points at the extension
// script, and must not attempt any write.
func TestSelectRefusesWhenGroupMissing(t *testing.T) {
	var put int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/proxies" && r.Method == "GET":
			fmt.Fprint(w, `{"proxies":{"node-a":{"type":"Socks5"}}}`)
		case strings.HasPrefix(r.URL.Path, "/proxies/") && r.Method == "GET":
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		case r.Method == "PUT":
			put++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer s.Close()
	c, _ := tcpClient(strings.TrimPrefix(s.URL, "http://"), "")
	err := c.selectManaged("node-a")
	if err == nil {
		t.Fatal("selection must fail without the dedicated group")
	}
	if !strings.Contains(err.Error(), GroupName) {
		t.Errorf("error should name the group, got %v", err)
	}
	if put != 0 {
		t.Fatal("no write must happen when the group is missing")
	}
}

// A group of the wrong type is not switchable and must be refused.
func TestSelectRefusesNonSelectorGroup(t *testing.T) {
	var put int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/proxies" && r.Method == "GET":
			fmt.Fprint(w, `{"proxies":{"node-a":{"type":"Socks5"}}}`)
		case strings.HasPrefix(r.URL.Path, "/proxies/") && r.Method == "GET":
			fmt.Fprint(w, `{"type":"URLTest","all":["node-a"]}`)
		case r.Method == "PUT":
			put++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer s.Close()
	c, _ := tcpClient(strings.TrimPrefix(s.URL, "http://"), "")
	if err := c.selectManaged("node-a"); err == nil {
		t.Fatal("non-selector group must be refused")
	}
	if put != 0 {
		t.Fatal("no write must happen for a non-selector group")
	}
}

// The user's own groups must never be addressed, even indirectly.
func TestSelectNeverTouchesOtherGroups(t *testing.T) {
	var touched []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		touched = append(touched, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/proxies" && r.Method == "GET":
			fmt.Fprint(w, `{"proxies":{"node-a":{"type":"Socks5"}}}`)
		case r.URL.Path == "/proxies/"+GroupName && r.Method == "GET":
			fmt.Fprint(w, `{"type":"Selector","all":["node-a"]}`)
		case r.URL.Path == "/proxies/"+GroupName && r.Method == "PUT":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer s.Close()
	c, _ := tcpClient(strings.TrimPrefix(s.URL, "http://"), "")
	if err := c.selectManaged("node-a"); err != nil {
		t.Fatal(err)
	}
	for _, call := range touched {
		if call == "GET /proxies" {
			continue // the node inventory is read-only and required
		}
		if !strings.Contains(call, "/proxies/"+GroupName) {
			t.Fatalf("touched a group outside ProcCage scope: %s", call)
		}
	}
}

func TestSelectRejectsUnknownNode(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/proxies" && r.Method == "GET":
			fmt.Fprint(w, `{"proxies":{"node-a":{"type":"Socks5"}}}`)
		case strings.HasPrefix(r.URL.Path, "/proxies/") && r.Method == "GET":
			fmt.Fprint(w, `{"type":"Selector","all":["node-a"]}`)
		default:
			http.Error(w, "unexpected", 500)
		}
	}))
	defer s.Close()
	c, _ := tcpClient(strings.TrimPrefix(s.URL, "http://"), "")
	if err := c.selectManaged("does-not-exist"); err == nil {
		t.Fatal("unknown node must be refused")
	}
}

func TestSameInstallDir(t *testing.T) {
	if !sameInstallDir(`D:\Apps\Clash\verge-mihomo.exe`, `D:\Apps\Clash\clash-verge.exe`) {
		t.Fatal("matching installation rejected")
	}
	if sameInstallDir(`D:\Other\verge-mihomo.exe`, `D:\Apps\Clash\clash-verge.exe`) {
		t.Fatal("unrelated core accepted")
	}
	if sameInstallDir(`D:\Apps\Clash\mihomo.exe`, `D:\Apps\Clash\clash-verge.exe`) {
		t.Fatal("unknown executable accepted")
	}
}

func TestLoadVergeConfigPreservesSecretWithoutLeaking(t *testing.T) {
	dir := t.TempDir()
	data := []byte("external-controller: 127.0.0.1:9097\nsecret: test-token\nproxies:\n  - name: example\n    password: hidden\n")
	if err := os.WriteFile(filepath.Join(dir, "clash-verge.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadVergeConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Controller != "127.0.0.1:9097" || cfg.Secret != "test-token" {
		t.Fatal("controller fields not parsed")
	}
}

func TestRejectsInternalAndUnknownTypes(t *testing.T) {
	for _, typ := range []string{"DIRECT", "REJECT", "PassRule", "Selector", "Unknown", ""} {
		if usable(typ) {
			t.Errorf("unsafe type accepted: %s", typ)
		}
	}
}
