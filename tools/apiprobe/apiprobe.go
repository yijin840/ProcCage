//go:build ignore

// Read-only probe for the local Mihomo connections API.
//
// It exists to answer one question with evidence instead of assumption: what
// does /connections actually return on this machine, and can a single connection
// be closed by id. It never closes anything - the DELETE path is deliberately
// left out until the shape is known and a disposable connection exists.
//
// Run with: go run apiprobe.go
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
)

const pipe = `\\.\pipe\verge-mihomo-sidecar-release-91d99410ff5c882041e04adc1f03eb753b53ce81bf193836bb85f57d523f95fa`

func client() *http.Client {
	return &http.Client{
		Timeout: 5e9,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return winio.DialPipeContext(ctx, pipe)
			},
		},
	}
}

func get(path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, "http://localhost"+path, nil)
	if err != nil {
		return err
	}
	resp, err := client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func main() {
	// 1. Version, to know which API surface we are talking to.
	var ver map[string]any
	if err := get("/version", &ver); err != nil {
		fmt.Println("version failed:", err)
		os.Exit(1)
	}
	fmt.Printf("version: %v\n", ver)

	// 2. /connections shape. Only the fields we would actually depend on are
	// decoded, so a schema change shows up as a zero value rather than a silent
	// success.
	var conns struct {
		DownloadTotal int `json:"downloadTotal"`
		UploadTotal   int `json:"uploadTotal"`
		Connections   []struct {
			ID       string   `json:"id"`
			Chains   []string `json:"chains"`
			Rule     string   `json:"rule"`
			RulePayload string `json:"rulePayload"`
			Metadata struct {
				Network  string `json:"network"`
				Type     string `json:"type"`
				Host     string `json:"host"`
				DestPort string `json:"destinationPort"`
				Process  string `json:"process"`
				ProcessPath string `json:"processPath"`
			} `json:"metadata"`
		} `json:"connections"`
	}
	if err := get("/connections", &conns); err != nil {
		fmt.Println("connections failed:", err)
		os.Exit(1)
	}

	fmt.Printf("connections: total=%d\n", len(conns.Connections))

	// Field presence is the real question: if chains or processPath are empty on
	// every row, routing evidence and ownership cannot be derived from here.
	withChains, withProcess, withPath := 0, 0, 0
	chainSets := map[string]int{}
	for _, c := range conns.Connections {
		if len(c.Chains) > 0 {
			withChains++
			chainSets[strings.Join(c.Chains, " > ")]++
		}
		if c.Metadata.Process != "" {
			withProcess++
		}
		if c.Metadata.ProcessPath != "" {
			withPath++
		}
	}
	fmt.Printf("field coverage: chains=%d process=%d processPath=%d\n", withChains, withProcess, withPath)

	// Show at most five distinct chains, truncated: enough to see the shape
	// without dumping the user's browsing history into a log.
	shown := 0
	for k, n := range chainSets {
		if shown >= 5 {
			break
		}
		if len(k) > 90 {
			k = k[:90] + "..."
		}
		fmt.Printf("  chain[%d]: %s\n", n, k)
		shown++
	}

	if len(conns.Connections) > 0 {
		c := conns.Connections[0]
		fmt.Printf("sample: id=%q rule=%q network=%q host=%q port=%q\n",
			c.ID, c.Rule, c.Metadata.Network, c.Metadata.Host, c.Metadata.DestPort)
	}
}
