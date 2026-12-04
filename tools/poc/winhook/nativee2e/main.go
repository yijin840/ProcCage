// Local verification driver: launches a non-Go program through the production
// launcher so the connect()/GetAddrInfoW paths are exercised, not just Go's
// ConnectEx. Mirrors tools/poc/winhook/e2e but takes the target executable as an
// argument. Kept in tools/ because it is a manual check, not part of the build.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ProcCage/internal/launcher"
	"ProcCage/internal/relay"
)

func main() {
	target := flag.String("exe", "", "executable to launch")
	upstream := flag.String("upstream", "127.0.0.1:17788", "SOCKS5 upstream")
	flag.Parse()
	if *target == "" || len(flag.Args()) == 0 {
		fmt.Fprintln(os.Stderr, "usage: native-e2e -exe <program> -- <args...>")
		os.Exit(2)
	}

	r, err := relay.Start(relay.Options{
		Upstream:  *upstream,
		BlockUDP:  true,
		BlockIPv6: true,
		FakeDNS:   true,
	})
	if err != nil {
		fatal("relay: %v", err)
	}
	defer func() { _ = r.Stop() }()
	fmt.Printf("[native-e2e] relay :%d dns :%d -> %s\n", r.Port(), r.DNSPort(), *upstream)

	l, err := launcher.New(filepath.Join("build", "bin", "bin", "hook64.dll"))
	if err != nil {
		fatal("launcher: %v", err)
	}
	proc, err := l.Start(*target, flag.Args())
	if err != nil {
		fatal("launch: %v", err)
	}
	fmt.Printf("[native-e2e] launched pid=%d\n", proc.PID())

	done := make(chan struct{})
	go func() { proc.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(40 * time.Second):
		fmt.Println("[native-e2e] target timed out, killing")
		proc.Kill()
	}

	st := r.Stats()
	fmt.Printf("[native-e2e] stats accepted=%d proxied=%d upstreamFail=%d noMapping=%d\n",
		st.Accepted, st.Proxied, st.UpstreamFail, st.NoMapping)
	switch {
	case st.Proxied > 0:
		fmt.Println("[native-e2e] RESULT=PASS")
	case st.Accepted > 0 && st.UpstreamFail > 0:
		fmt.Println("[native-e2e] RESULT=FAIL-CLOSED")
	case st.Accepted > 0:
		fmt.Println("[native-e2e] RESULT=UNEXPECTED")
	default:
		fmt.Println("[native-e2e] RESULT=FAIL (no connections reached the relay)")
	}
}

func fatal(format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "[native-e2e] "+strings.TrimSpace(format)+"\n", a...)
	os.Exit(1)
}
