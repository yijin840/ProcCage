//go:build windows

package main

import (
	"bufio"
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
	"strconv"
	"strings"
	"time"

	"ProcCage/internal/engine"
	"ProcCage/internal/mihomo"
	"ProcCage/internal/transparent"
)

const (
	edgeExe     = `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`
	codexDir    = `C:\Program Files\WindowsApps\OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0\app`
	codexCliExe = `C:\Program Files\WindowsApps\OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0\app\resources\codex.exe`
)

func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		u := strings.ToUpper(kv)
		if strings.HasPrefix(u, "HTTP_PROXY=") || strings.HasPrefix(u, "HTTPS_PROXY=") || strings.HasPrefix(u, "ALL_PROXY=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

func runEdgeTrace(timeout time.Duration) string {
	tmpProfile, err := os.MkdirTemp("", "proccage-edge-step2-*")
	if err != nil {
		return "ERR_TMP:" + err.Error()
	}
	defer os.RemoveAll(tmpProfile)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Plain real Edge launch: NO --proxy-server, NO proxy env vars.
	cmd := exec.CommandContext(ctx, edgeExe,
		"--headless=new", "--disable-gpu", "--no-first-run",
		"--user-data-dir="+tmpProfile,
		"--dump-dom", "https://1.1.1.1/cdn-cgi/trace",
	)
	cmd.Env = cleanEnv()
	out, err := cmd.Output()
	s := string(out)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ip=") {
			return "OK:" + strings.TrimPrefix(line, "ip=")
		}
	}
	if ctx.Err() != nil {
		return "TIMEOUT_OR_BLOCKED"
	}
	if err != nil {
		return "ERR:" + err.Error()
	}
	// Edge renders an error page DOM when blocked/unreachable.
	if strings.Contains(s, "ERR_") || strings.Contains(s, "main-frame-error") || !strings.Contains(s, "ip=") {
		return "BLOCKED_OR_ERROR_PAGE"
	}
	return "UNEXPECTED"
}

func runCodexChat(timeout time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, codexCliExe, "exec", "--skip-git-repo-check", "Reply with the single word PONG and nothing else.")
	cmd.Env = cleanEnv()
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if ctx.Err() != nil {
		return "TIMEOUT_OR_BLOCKED", false
	}
	ok := err == nil && strings.Contains(strings.ToUpper(text), "PONG")
	// Compact summary (last non-empty lines)
	lines := strings.Split(text, "\n")
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < 3; i-- {
		l := strings.TrimSpace(lines[i])
		if l != "" {
			tail = append([]string{l}, tail...)
		}
	}
	summary := strings.Join(tail, " | ")
	if len(summary) > 220 {
		summary = summary[:220] + "..."
	}
	if err != nil {
		return fmt.Sprintf("FAIL(err=%v): %s", err, summary), false
	}
	return fmt.Sprintf("OK: %s", summary), ok
}

func probeDailyDirect() string {
	cl := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := cl.Get("https://1.1.1.1/cdn-cgi/trace")
	if err != nil {
		return "ERR:" + err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "ip=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "ip="))
		}
	}
	return "UNKNOWN"
}

func freePort() int {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return p
}

func probeProxyIP(port int) (string, error) {
	u, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	cl := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}}
	resp, err := cl.Get("https://1.1.1.1/cdn-cgi/trace")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "ip=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "ip=")), nil
		}
	}
	return "", fmt.Errorf("no ip")
}

func startDistinctMihomo(dailyIP string) (*mihomo.DedicatedCore, int, uint32, string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, 0, 0, "", err
	}
	dir := filepath.Join(base, "io.github.clash-verge-rev.clash-verge-rev")
	source, err := os.ReadFile(filepath.Join(dir, "clash-verge.yaml"))
	if err != nil {
		return nil, 0, 0, "", err
	}
	nodes, err := mihomo.StaticNodes(source)
	if err != nil {
		return nil, 0, 0, "", err
	}
	coreBin, err := mihomo.LocateVergeCore()
	if err != nil {
		return nil, 0, 0, "", err
	}
	ifaces, err := mihomo.PhysicalDefaultInterfaces()
	if err != nil || len(ifaces) == 0 {
		return nil, 0, 0, "", fmt.Errorf("no physical iface")
	}
	iface := ifaces[0]
	tried := 0
	for _, n := range nodes {
		low := strings.ToLower(n.Name)
		if strings.Contains(low, "流量") || strings.Contains(low, "到期") || strings.Contains(low, "重置") || strings.Contains(low, "http") {
			continue
		}
		tried++
		if tried > 15 {
			break
		}
		dc := &mihomo.DedicatedCore{}
		port := freePort()
		if err := dc.Start(coreBin, source, n.Name, port, iface); err != nil {
			continue
		}
		owned := false
		for i := 0; i < 40; i++ {
			owned, _ = dc.OwnsListener(uint16(port))
			if owned {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !owned {
			_ = dc.Stop()
			continue
		}
		ip, e := probeProxyIP(port)
		if e == nil && ip != "" && ip != dailyIP {
			_, pid := dc.ProcessState()
			return dc, port, uint32(pid), ip, nil
		}
		_ = dc.Stop()
	}
	return nil, 0, 0, "", fmt.Errorf("no distinct node found")
}

func runChild(binDir string) {
	mgr := transparent.NewManager(binDir, filepath.Join(binDir, "step2-helper.log"))
	fmt.Printf("READY pid=%d\n", os.Getpid())
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		parts := strings.Split(strings.TrimSpace(sc.Text()), "\t")
		if len(parts) == 0 || parts[0] == "" {
			continue
		}
		switch parts[0] {
		case "sync":
			clashP, _ := strconv.Atoi(parts[1])
			dedP, _ := strconv.Atoi(parts[2])
			exclP, _ := strconv.Atoi(parts[3])
			mode := parts[4]
			allowUAC := parts[5] == "1"
			var paths []string
			if len(parts) > 6 && parts[6] != "" {
				paths = strings.Split(parts[6], ";")
			}
			st, err := mgr.Sync(context.Background(), transparent.ApplySpec{
				ClashPort:     uint16(clashP),
				DedicatedPort: uint16(dedP),
				ExcludedPID:   uint32(exclP),
				Mode:          mode,
				Paths:         paths,
			}, allowUAC)
			fmt.Printf("OK=%v HELPER_PID=%d STARTED=%v RULES=%d ERR=%v\n",
				err == nil, st.HelperPID, st.EngineStarted, st.ActiveRules, err)
		case "flows":
			flows, err := mgr.Flows()
			if err != nil {
				fmt.Printf("FLOWS_ERR=%v\n", err)
			} else {
				var names []string
				for _, f := range flows {
					names = append(names, fmt.Sprintf("%s->%s:%d", f.Process, f.Host, f.Port))
				}
				fmt.Printf("FLOWS=%d [%s]\n", len(flows), strings.Join(names, ", "))
			}
		case "close":
			_ = mgr.Close()
			fmt.Println("CLOSED")
			return
		}
	}
}

func main() {
	child := flag.Bool("child", false, "child controller mode")
	binDir := flag.String("bin-dir", "", "helper bin dir")
	clashPort := flag.Int("clash-port", 7897, "daily Clash port")
	flag.Parse()

	if *binDir == "" {
		*binDir = filepath.Dir(os.Args[0])
	}
	if *child {
		runChild(*binDir)
		return
	}

	dailyIP := probeDailyDirect()
	fmt.Printf("=== STEP 2 REAL APPS BASELINE: DAILY_IP=%s ===\n", dailyIP)
	fmt.Println("  [Baseline Edge]     :", runEdgeTrace(20*time.Second))

	dc, dedPort, dedPID, dedIP, err := startDistinctMihomo(dailyIP)
	if err != nil {
		fmt.Printf("FATAL mihomo: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if dc != nil {
			_ = dc.Stop()
		}
	}()
	fmt.Printf("=== DEDICATED MIHOMO: port=%d pid=%d exit_ip=%s ===\n", dedPort, dedPID, dedIP)

	// Start child controller (single UAC prompt).
	cmd := exec.Command(os.Args[0], "--child", "--bin-dir", *binDir)
	in, _ := cmd.StdinPipe()
	outPipe, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Printf("FATAL child start: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	sc := bufio.NewScanner(outPipe)
	sc.Scan()
	fmt.Println("  child:", sc.Text())
	ask := func(s string) string {
		_, _ = io.WriteString(in, s+"\n")
		if sc.Scan() {
			return sc.Text()
		}
		return "EOF"
	}

	codexPaths := []string{
		filepath.Join(codexDir, "ChatGPT.exe"),
		filepath.Join(codexDir, "Codex.exe"),
		codexCliExe,
		filepath.Join(codexDir, "resources", "codex-code-mode-host.exe"),
	}
	allManaged := append([]string{edgeExe}, codexPaths...)
	allJoined := strings.Join(allManaged, ";")

	fmt.Println("\n=== 1. Add real Edge + Codex -> verify dedicated exit & real Codex AI chat ===")
	r1 := ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t1\t%s", *clashPort, dedPort, dedPID, allJoined))
	fmt.Println("  sync_proxy:", r1)
	var helperPID int
	for _, f := range strings.Fields(r1) {
		if strings.HasPrefix(f, "HELPER_PID=") {
			helperPID, _ = strconv.Atoi(strings.TrimPrefix(f, "HELPER_PID="))
		}
	}
	if !strings.Contains(r1, "OK=true") {
		fmt.Println("FATAL elevation/sync failed")
		os.Exit(2)
	}
	time.Sleep(1200 * time.Millisecond)

	fmt.Println("  [1a Real Edge managed]    :", runEdgeTrace(25*time.Second))
	fmt.Println("  [1b Unmanaged daily ctrl] :", probeDailyDirect())
	codexRes1, codexOK1 := runCodexChat(35 * time.Second)
	fmt.Printf("  [1c Real Codex AI chat]   : ok=%v %s\n", codexOK1, codexRes1)
	fmt.Println("  [1d Active flows]         :", ask("flows"))

	fmt.Println("\n=== 2. Disconnect channel (BLOCK) -> verify Edge & Codex cannot fallback ===")
	fmt.Println("  sync_block:", ask(fmt.Sprintf("sync\t%d\t0\t0\tblock\t0\t%s", *clashPort, allJoined)))
	time.Sleep(600 * time.Millisecond)
	fmt.Println("  [2a Real Edge blocked]    :", runEdgeTrace(15*time.Second))
	codexRes2, codexOK2 := runCodexChat(18 * time.Second)
	fmt.Printf("  [2b Real Codex blocked]   : ok=%v %s\n", codexOK2, codexRes2)
	fmt.Println("  [2c Unmanaged daily ctrl] :", probeDailyDirect())

	fmt.Println("\n=== 3. Reconnect channel (PROXY) -> verify Edge & Codex recover ===")
	fmt.Println("  sync_recover:", ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t0\t%s", *clashPort, dedPort, dedPID, allJoined)))
	time.Sleep(800 * time.Millisecond)
	fmt.Println("  [3a Real Edge recovered]  :", runEdgeTrace(25*time.Second))
	codexRes3, codexOK3 := runCodexChat(35 * time.Second)
	fmt.Printf("  [3b Real Codex recovered] : ok=%v %s\n", codexOK3, codexRes3)

	fmt.Println("\n=== 4. Remove Edge from rules -> verify Edge restores daily exit ===")
	fmt.Println("  sync_codex_only:", ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t0\t%s", *clashPort, dedPort, dedPID, strings.Join(codexPaths, ";"))))
	time.Sleep(800 * time.Millisecond)
	fmt.Println("  [4a Real Edge removed]    :", runEdgeTrace(25*time.Second))

	fmt.Println("\n=== 5. Force-kill parent while BLOCKED -> verify helper auto-exit & Edge restores ===")
	fmt.Println("  sync_block_all:", ask(fmt.Sprintf("sync\t%d\t0\t0\tblock\t0\t%s", *clashPort, allJoined)))
	time.Sleep(500 * time.Millisecond)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	cmd.Process = nil

	gone := false
	for i := 0; i < 40; i++ {
		if helperPID == 0 || !engine.PIDAlive(uint32(helperPID)) {
			gone = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	fmt.Printf("  [5a Helper auto-exited]   : helper_pid=%d gone=%v\n", helperPID, gone)
	time.Sleep(500 * time.Millisecond)
	fmt.Println("  [5b Real Edge restored]   :", runEdgeTrace(25*time.Second))
	fmt.Printf("\nSTEP2_SUMMARY: daily=%s dedicated=%s codex_proxy_ok=%v codex_blocked=%v codex_recover_ok=%v helper_gone=%v\n",
		dailyIP, dedIP, codexOK1, !codexOK2, codexOK3, gone)
}
