package main

import (
	"ProcCage/internal/mihomo"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Microsoft/go-winio"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: verify_node <node-name>")
		os.Exit(2)
	}
	wanted := os.Args[1]
	dir := filepath.Join(os.Getenv("APPDATA"), "io.github.clash-verge-rev.clash-verge-rev")
	if source, err := os.ReadFile(filepath.Join(dir, "clash-verge.yaml")); err == nil {
		_, err = mihomo.StandaloneConfig(source, wanted, 17898)
		if err != nil {
			fmt.Println("effective static configuration:", err)
		} else {
			fmt.Println("effective static configuration contains the selected outbound")
		}
	}
	cfg, err := mihomo.Resolve(dir, false, "", "")
	if err != nil {
		fmt.Println("controller configuration unavailable:", err)
		os.Exit(1)
	}
	nodes, err := mihomo.ListNodes(cfg)
	if err != nil {
		fmt.Println("verified controller unavailable; probing discovered pipes without credentials")
		entries, _ := os.ReadDir(`\\.\pipe\`)
		for _, e := range entries {
			if !strings.Contains(strings.ToLower(e.Name()), "mihomo") {
				continue
			}
			path := `\\.\pipe\` + e.Name()
			t := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return winio.DialPipeContext(ctx, path) }}
			c := &http.Client{Transport: t, Timeout: 3e9}
			resp, e := c.Get("http://localhost/proxies")
			if e != nil {
				fmt.Println("anonymous pipe query failed")
				continue
			}
			var body struct {
				Proxies map[string]struct {
					Type string `json:"type"`
				} `json:"proxies"`
			}
			if resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&body) == nil {
				for name, p := range body.Proxies {
					if name == wanted {
						fmt.Printf("matched node: %s (type %s)\n", name, p.Type)
					}
				}
				fmt.Printf("anonymous pipe returned %d entries\n", len(body.Proxies))
			} else {
				fmt.Printf("anonymous pipe returned HTTP %d\n", resp.StatusCode)
			}
			resp.Body.Close()
		}
		return
	}
	var matches int
	for _, node := range nodes {
		if node.Name == wanted {
			matches++
			fmt.Printf("matched node: %s (type %s)\n", node.Name, node.Type)
		}
	}
	fmt.Printf("usable nodes: %d; matching nodes: %d\n", len(nodes), matches)
}
