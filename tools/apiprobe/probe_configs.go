//go:build ignore

// Read-only probe of the local Mihomo API.
// Only GET requests. Never deletes a connection, never changes config.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
)

func main() {
	cfgPath := os.Getenv("APPDATA") + `\io.github.clash-verge-rev.clash-verge-rev\clash-verge.yaml`
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Println("read config:", err)
		os.Exit(1)
	}
	pipe := ""
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "external-controller-pipe:") {
			v := strings.TrimSpace(strings.TrimPrefix(t, "external-controller-pipe:"))
			v = strings.ReplaceAll(v, "'", "")
			v = strings.ReplaceAll(v, "\"", "")
			pipe = v
			_ = v
		}
	}
	if pipe == "" {
		fmt.Println("no external-controller-pipe")
		os.Exit(1)
	}
	fmt.Println("pipe:", pipe)

	// The generated Verge config names a "sidecar" pipe, but the running
	// instance in service mode publishes "production". Try the configured name
	// first, then the observed variants, and use whichever handshakes.
	candidates := []string{
		pipe,
		strings.Replace(pipe, "-sidecar-release-", "-production-", 1),
		strings.Replace(pipe, "-release-", "-", 1),
	}

	c := &http.Client{
		Timeout: 5 * 1e9,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var lastErr error
				for _, p := range candidates {
					conn, err := winio.DialPipeContext(ctx, p)
					if err == nil {
						fmt.Println("DIAL-OK:", p)
						return conn, nil
					}
					fmt.Println("DIAL-FAIL:", p, err)
					lastErr = err
				}
				return nil, lastErr
			},
		},
	}
	get := func(path string) ([]byte, int) {
		req, _ := http.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		resp, err := c.Do(req)
		if err != nil {
			return []byte(err.Error()), 0
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return b, resp.StatusCode
	}

	if b, code := get("/version"); code == 200 {
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		fmt.Printf("VERSION: %v\n", v)
	}

	b, code := get("/configs")
	if code != 200 {
		fmt.Printf("/configs failed %d: %s\n", code, b)
		os.Exit(1)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		fmt.Println("/configs not object:", err)
		os.Exit(1)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	fmt.Printf("/configs keys (%d): %v\n", len(keys), keys)
	if v, ok := raw["listeners"]; ok {
		s := string(v)
		if len(s) > 300 {
			s = s[:300] + "..."
		}
		fmt.Printf("LISTENERS FIELD PRESENT: %s\n", s)
	} else {
		fmt.Println("LISTENERS FIELD ABSENT -> PC-05 primary evidence unavailable")
	}

	b2, code2 := get("/connections")
	if code2 != 200 {
		fmt.Printf("/connections failed %d\n", code2)
		return
	}
	var conns struct {
		Connections []map[string]any `json:"connections"`
	}
	_ = json.Unmarshal(b2, &conns)
	fmt.Printf("/connections live=%d\n", len(conns.Connections))
	if len(conns.Connections) > 0 {
		c0 := conns.Connections[0]
		if md, ok := c0["metadata"].(map[string]any); ok {
			for _, k := range []string{"inboundIP", "inboundPort", "inboundName", "process", "processPath", "specialProxy", "network", "host", "destinationPort"} {
				if v, has := md[k]; has {
					fmt.Printf("  md.%-16s = %v\n", k, v)
				} else {
					fmt.Printf("  md.%-16s = <absent>\n", k)
				}
			}
		}
		if ch, ok := c0["chains"].([]any); ok {
			fmt.Printf("  chains = %v\n", ch)
		}
		if rid, ok := c0["rule"]; ok {
			fmt.Printf("  rule = %v\n", rid)
		}
	}
}
