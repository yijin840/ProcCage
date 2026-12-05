package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"ProcCage/internal/mihomo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	node := flag.String("node", "", "exact selected node")
	iface := flag.String("interface", "", "physical interface")
	compare := flag.Bool("compare-daily", false, "compare with the existing local daily proxy")
	flag.Parse()
	if *node == "" || *iface == "" {
		return fmt.Errorf("node and interface are required")
	}
	source, err := os.ReadFile(filepath.Join(os.Getenv("APPDATA"), "io.github.clash-verge-rev.clash-verge-rev", "clash-verge.yaml"))
	if err != nil {
		return err
	}
	interfaces := []string{*iface}
	if *iface == "auto" {
		interfaces, err = mihomo.PhysicalDefaultInterfaces()
		if err != nil {
			return err
		}
	}
	for _, candidate := range interfaces {
		fmt.Println("Testing physical interface:", candidate)
		if err = tryInterface(source, *node, candidate, *compare); err == nil {
			return nil
		}
		fmt.Println("Interface test failed:", err)
	}
	return fmt.Errorf("no candidate established the authorized exit")
}

func tryInterface(source []byte, node, iface string, compare bool) (result error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	var core mihomo.DedicatedCore
	if err = core.Start(`D:\Clash Verge\verge-mihomo.exe`, source, node, port, iface); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, core.Stop()) }()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ready := false
	for i := 0; i < 50; i++ {
		c, e := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if e == nil {
			c.Close()
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		return fmt.Errorf("core did not open test listener")
	}
	owned, err := core.OwnsListener(uint16(port))
	if err != nil {
		return fmt.Errorf("listener ownership query: %w", err)
	}
	if !owned {
		return fmt.Errorf("listener is not owned by the dedicated core")
	}
	proxy, _ := url.Parse("http://" + addr)
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
	r, err := client.Get("https://api.ipify.org")
	if err != nil {
		return fmt.Errorf("exit request: %w", err)
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 128))
	r.Body.Close()
	if err != nil || r.StatusCode != 200 || net.ParseIP(string(b)) == nil {
		return fmt.Errorf("invalid exit response")
	}
	if compare {
		dailyURL, _ := url.Parse("http://127.0.0.1:7897")
		daily := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(dailyURL)}}
		resp, e := daily.Get("https://api.ipify.org")
		if e != nil {
			fmt.Println("Daily proxy comparison unavailable.")
		} else {
			data, e := io.ReadAll(io.LimitReader(resp.Body, 128))
			resp.Body.Close()
			if e == nil && resp.StatusCode == 200 && net.ParseIP(string(data)) != nil {
				fmt.Printf("Dedicated and daily observed exits equal: %t\n", string(data) == string(b))
			} else {
				fmt.Println("Daily proxy comparison unavailable.")
			}
		}
	}
	if err = core.Stop(); err != nil {
		return err
	}
	if c, e := net.DialTimeout("tcp", addr, time.Second); e == nil {
		c.Close()
		return fmt.Errorf("listener still active after stop")
	}
	fmt.Println("Managed dedicated core started, reached an exit, and stopped.")
	return nil
}
