// End-to-end check for Stage B: drives the production relay and launcher
// packages, not the PoC copies.
//
// It starts a controlled upstream, brings up internal/relay, launches a test
// program through internal/launcher with hook64.dll injected, and reports what
// the upstream observed. No firewall rules are touched, so no elevation needed.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ProcCage/internal/launcher"
	"ProcCage/internal/relay"
)

func main() {
	binDir := filepath.Join("tools", "poc", "winhook", "bin")
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		binDir = os.Args[1]
	}
	abs, err := filepath.Abs(binDir)
	if err != nil {
		fatal("resolve bin dir: %v", err)
	}
	binDir = abs

	// -upstream points the relay somewhere else; a closed port simulates an
	// upstream outage without touching the real Clash.
	upstreamAddr := "127.0.0.1:17788"
	startUpstream := true
	for i, a := range os.Args {
		if a == "-upstream" && i+1 < len(os.Args) {
			upstreamAddr = os.Args[i+1]
			startUpstream = false
		}
	}

	// 1. controlled upstream (skipped when a custom upstream was supplied)
	if startUpstream {
		up := exec.Command(filepath.Join(binDir, "upstream.exe"), upstreamAddr)
		up.Stdout = os.Stdout
		up.Stderr = os.Stderr
		if err := up.Start(); err != nil {
			fatal("start upstream: %v", err)
		}
		defer func() { _ = up.Process.Kill() }()
		time.Sleep(800 * time.Millisecond)
	}

	// 2. production relay
	r, err := relay.Start(relay.Options{
		Upstream:  upstreamAddr,
		BlockUDP:  true,
		BlockIPv6: true,
		FakeDNS:   true,
	})
	if err != nil {
		fatal("start relay: %v", err)
	}
	defer func() { _ = r.Stop() }()
	fmt.Printf("[e2e] relay on 127.0.0.1:%d, dns :%d, upstream %s\n",
		r.Port(), r.DNSPort(), upstreamAddr)

	// 3. launcher with the production DLL. Resolve the repo root from this
	// executable rather than the working directory, which may be the bin folder.
	root, err := repoRoot()
	if err != nil {
		fatal("locate repo root: %v", err)
	}
	dllPath := filepath.Join(root, "build", "bin", "bin", "hook64.dll")
	l, err := launcher.New(dllPath)
	if err != nil {
		fatal("launcher: %v", err)
	}
	proc, err := l.Start(filepath.Join(binDir, "testprog.exe"),
		[]string{"-url", "http://example.com/"})
	if err != nil {
		fatal("launch: %v", err)
	}
	fmt.Printf("[e2e] launched pid=%d with hook injected\n", proc.PID())
	proc.Wait()

	st := r.Stats()
	fmt.Printf("[e2e] relay stats: accepted=%d proxied=%d upstreamFail=%d noMapping=%d\n",
		st.Accepted, st.Proxied, st.UpstreamFail, st.NoMapping)

	switch {
	case st.Proxied > 0:
		fmt.Println("[e2e] RESULT=PASS (traffic went through the relay)")
	case st.Accepted > 0 && st.UpstreamFail > 0:
		// Expected when the upstream is down: the client was refused rather
		// than falling back to a direct connection.
		fmt.Println("[e2e] RESULT=FAIL-CLOSED (client refused, no direct fallback)")
	case st.Accepted > 0:
		fmt.Println("[e2e] RESULT=UNEXPECTED (connections reached the relay but neither proxied nor failed)")
	default:
		fmt.Println("[e2e] RESULT=FAIL (relay saw no connections)")
	}
}

func fatal(format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "[e2e] "+format+"\n", a...)
	os.Exit(1)
}

// repoRoot walks up from the running executable until go.mod is found, so the
// paths do not depend on the caller's working directory.
func repoRoot() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(exe)
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("go.mod not found above %s", filepath.Dir(exe))
}
