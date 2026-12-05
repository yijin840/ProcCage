// Standalone probe: generates a temporary secret configuration, starts a
// private Mihomo and removes its own files and process on normal termination.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"ProcCage/internal/mihomo"
)

func main() {
	iface := flag.String("interface", "", "optional physical interface for experiment")
	node := flag.String("node", "", "exact node name")
	port := flag.Int("port", 0, "test listener port; zero chooses a free port")
	hold := flag.Duration("hold", 0, "keep test core alive after a successful exit probe")
	flag.Parse()
	if *node == "" {
		fmt.Fprintln(os.Stderr, "-node is required")
		os.Exit(2)
	}
	if err := run(*node, *iface, *port, *hold); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(node, iface string, requestedPort int, hold time.Duration) error {
	source, err := os.ReadFile(filepath.Join(os.Getenv("APPDATA"), "io.github.clash-verge-rev.clash-verge-rev", "clash-verge.yaml"))
	if err != nil {
		return fmt.Errorf("read effective source: %w", err)
	}
	if requestedPort < 0 || requestedPort > 65535 || hold < 0 || hold > 2*time.Minute {
		return fmt.Errorf("invalid probe options")
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", requestedPort))
	if err != nil {
		return err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	b, err := mihomo.StandaloneConfigForInterface(source, node, port, iface)
	if err != nil {
		return err
	}
	b = bytes.Replace(b, []byte("log-level: warning"), []byte("log-level: debug"), 1)
	dir, err := os.MkdirTemp("", "proccage-probe-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	config := filepath.Join(dir, "config.yaml")
	if err = os.WriteFile(config, b, 0600); err != nil {
		return err
	}
	core := `D:\Clash Verge\verge-mihomo.exe`
	check := exec.Command(core, "-t", "-d", dir, "-f", config)
	if err = check.Run(); err != nil {
		return fmt.Errorf("dedicated core rejected configuration: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second+hold)
	defer cancel()
	cmd := exec.CommandContext(ctx, core, "-d", dir, "-f", config)
	var coreLog bytes.Buffer
	cmd.Stdout = &coreLog
	cmd.Stderr = &coreLog
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("start dedicated core: %w", err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			stopped = true
		}
	}
	defer func() { stop(); fmt.Println("Test core stopped.") }()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ready := false
	for i := 0; i < 40; i++ {
		conn, e := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if e == nil {
			conn.Close()
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		return fmt.Errorf("dedicated core listener did not start")
	}
	proxy, _ := url.Parse("http://" + addr)
	client := &http.Client{Timeout: 25 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
	resp, err := client.Get("https://api.ipify.org")
	if err != nil {
		stop()
		// Never print the raw core log: it can contain node addresses.
		log := strings.ToLower(coreLog.String())
		for _, category := range []string{"timeout", "timed out", "deadline exceeded", "no such host", "network is unreachable", "no route to host", "connection refused", "connection reset", "access is denied", "forbidden", "handshake", "certificate", "dns", "quic", "hysteria", "dial", "eof", "failed", "error"} {
			if strings.Contains(log, category) {
				fmt.Println("Core diagnostic category:", category)
			}
		}
		return fmt.Errorf("dedicated exit request failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil || resp.StatusCode != 200 || net.ParseIP(string(data)) == nil {
		return fmt.Errorf("dedicated exit response invalid (HTTP %d)", resp.StatusCode)
	}
	fmt.Println("Dedicated selected outbound: configuration accepted, proxy request returned an IP.")
	if hold > 0 {
		fmt.Println("Holding test core open.")
		time.Sleep(hold)
	}
	return nil
}
