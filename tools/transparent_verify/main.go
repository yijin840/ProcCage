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

type procIO struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Scanner
}

func startProc(path string, args ...string) (*procIO, string, error) {
	cmd := exec.Command(path, args...)
	var env []string
	for _, kv := range os.Environ() {
		u := strings.ToUpper(kv)
		if strings.HasPrefix(u, "HTTP_PROXY=") || strings.HasPrefix(u, "HTTPS_PROXY=") || strings.HasPrefix(u, "ALL_PROXY=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", err
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	sc := bufio.NewScanner(outPipe)
	if !sc.Scan() {
		_ = cmd.Process.Kill()
		return nil, "", fmt.Errorf("failed reading READY from %s", path)
	}
	return &procIO{cmd: cmd, in: in, out: sc}, sc.Text(), nil
}

func (p *procIO) ask(line string) string {
	_, _ = io.WriteString(p.in, line+"\n")
	if p.out.Scan() {
		return p.out.Text()
	}
	return "EOF"
}

func (p *procIO) kill() {
	if p != nil && p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	}
}

func parseTraceIP(s string) string {
	for _, part := range strings.Split(s, "|") {
		if strings.HasPrefix(part, "ip=") {
			return strings.TrimSpace(strings.TrimPrefix(part, "ip="))
		}
	}
	return s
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
	cl := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(u),
			DisableKeepAlives: true,
		},
	}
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
	return "", fmt.Errorf("no ip in trace")
}

func findDistinctNode(dailyIP string) (coreBin string, source []byte, nodeName string, iface string, err error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", nil, "", "", err
	}
	dir := filepath.Join(base, "io.github.clash-verge-rev.clash-verge-rev")
	source, err = os.ReadFile(filepath.Join(dir, "clash-verge.yaml"))
	if err != nil {
		return "", nil, "", "", err
	}
	nodes, err := mihomo.StaticNodes(source)
	if err != nil {
		return "", nil, "", "", err
	}
	coreBin, err = mihomo.LocateVergeCore()
	if err != nil {
		return "", nil, "", "", err
	}
	ifaces, err := mihomo.PhysicalDefaultInterfaces()
	if err != nil || len(ifaces) == 0 {
		return "", nil, "", "", fmt.Errorf("no physical iface: %v", err)
	}
	iface = ifaces[0]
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
		_ = dc.Stop()
		if e == nil && ip != "" && ip != dailyIP {
			return coreBin, source, n.Name, iface, nil
		}
	}
	return "", nil, "", "", fmt.Errorf("no distinct dedicated node found")
}

func startMihomoOnPort(coreBin string, source []byte, nodeName, iface string, port int) (*mihomo.DedicatedCore, uint32, string, error) {
	dc := &mihomo.DedicatedCore{}
	if err := dc.Start(coreBin, source, nodeName, port, iface); err != nil {
		return nil, 0, "", err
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
		return nil, 0, "", fmt.Errorf("dedicated listener not ready on %d", port)
	}
	_, pid := dc.ProcessState()
	ip, err := probeProxyIP(port)
	if err != nil {
		_ = dc.Stop()
		return nil, 0, "", err
	}
	return dc, uint32(pid), ip, nil
}

// childController runs as a separate parent process holding transparent.Manager
// so the outer coordinator can force-kill it and verify ProcCageHelper auto-exits.
func runChildController(binDir string) {
	logPath := filepath.Join(binDir, "step1-helper.log")
	mgr := transparent.NewManager(binDir, logPath)
	fmt.Printf("READY pid=%d\n", os.Getpid())

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		parts := strings.Split(strings.TrimSpace(sc.Text()), "\t")
		if len(parts) == 0 || parts[0] == "" {
			continue
		}
		switch parts[0] {
		case "sync":
			// sync\tclashPort\tdedPort\texclPID\tmode\tallowUAC\tpath1;path2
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
			fmt.Printf("OK=%v HELPER_PID=%d STARTED=%v RULES=%d RELAY=%d/%d ERR=%v\n",
				err == nil, st.HelperPID, st.EngineStarted, st.ActiveRules, st.TCPRelayPort, st.UDPRelayPort, err)
		case "flows":
			flows, err := mgr.Flows()
			if err != nil {
				fmt.Printf("FLOWS_ERR=%v\n", err)
			} else {
				fmt.Printf("FLOWS_COUNT=%d\n", len(flows))
			}
		case "close":
			err := mgr.Close()
			fmt.Printf("CLOSED ERR=%v\n", err)
			return
		}
	}
}

func parseField(line, key string) string {
	for _, f := range strings.Fields(line) {
		if strings.HasPrefix(f, key+"=") {
			return strings.TrimPrefix(f, key+"=")
		}
	}
	return ""
}

func main() {
	childMode := flag.Bool("child", false, "run as child controller holding transparent.Manager")
	binDir := flag.String("bin-dir", "", "directory with ProcCageHelper.exe, ProxyBridgeCore.dll, WinDivert")
	clashPort := flag.Int("clash-port", 7897, "daily Clash loopback proxy port")
	flag.Parse()

	if *binDir == "" {
		*binDir = filepath.Dir(os.Args[0])
	}
	if *childMode {
		runChildController(*binDir)
		return
	}

	// Start a local non-Clash HTTP server to verify local IPC is preserved even in BLOCK mode.
	ipcLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		fmt.Printf("FATAL ipc listen: %v\n", err)
		os.Exit(1)
	}
	defer ipcLn.Close()
	ipcAddr := ipcLn.Addr().String()
	go http.Serve(ipcLn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "LOCAL_IPC_OK")
	}))

	managedPath := filepath.Join(*binDir, "probe_managed.exe")
	unmanagedPath := filepath.Join(*binDir, "probe_unmanaged.exe")
	managed, readyM, err := startProc(managedPath)
	if err != nil {
		fmt.Printf("FATAL start managed: %v\n", err)
		os.Exit(1)
	}
	defer managed.kill()
	unmanaged, readyU, err := startProc(unmanagedPath)
	if err != nil {
		fmt.Printf("FATAL start unmanaged: %v\n", err)
		os.Exit(1)
	}
	defer unmanaged.kill()
	fmt.Printf("Probes ready:\n  managed:   %s\n  unmanaged: %s\n", readyM, readyU)

	dailyIP := parseTraceIP(managed.ask("http4 https://1.1.1.1/cdn-cgi/trace"))
	fmt.Printf("=== BASELINE DAILY_IP=%s CLASH_PORT=%d LOCAL_IPC=%s ===\n", dailyIP, *clashPort, ipcAddr)

	coreBin, source, nodeName, iface, err := findDistinctNode(dailyIP)
	if err != nil {
		fmt.Printf("FATAL findDistinctNode: %v\n", err)
		os.Exit(1)
	}

	port1 := freePort()
	dc, dedPID, dedIP, err := startMihomoOnPort(coreBin, source, nodeName, iface, port1)
	if err != nil {
		fmt.Printf("FATAL startMihomoOnPort(%d): %v\n", port1, err)
		os.Exit(1)
	}
	defer func() {
		if dc != nil {
			_ = dc.Stop()
		}
	}()
	fmt.Printf("=== DEDICATED_MIHOMO_1 port=%d pid=%d exit_ip=%s ===\n", port1, dedPID, dedIP)

	// Establish a pre-existing keep-alive connection before applying rules.
	fmt.Println("\n=== TEST 0: Pre-existing keep-alive connection before management ===")
	fmt.Println("  managed keep4 (before) :", parseTraceIP(managed.ask("keep4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  managed sysproxy v4    :", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))

	// Launch child controller (prompts UAC once).
	ctrl, readyC, err := startProc(os.Args[0], "--child", "--bin-dir", *binDir)
	if err != nil {
		fmt.Printf("FATAL start child controller: %v\n", err)
		os.Exit(1)
	}
	defer ctrl.kill()
	fmt.Printf("\n=== TEST 1: On-demand UAC elevation + dynamic add + Clash loopback redirect (%s) ===\n", readyC)
	sync1 := ctrl.ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t1\t%s", *clashPort, port1, dedPID, managedPath))
	fmt.Println("  sync1:", sync1)
	helperPIDStr := parseField(sync1, "HELPER_PID")
	helperPID, _ := strconv.Atoi(helperPIDStr)
	if parseField(sync1, "OK") != "true" || helperPID == 0 {
		fmt.Println("FATAL: helper elevation/sync failed")
		os.Exit(2)
	}
	time.Sleep(1200 * time.Millisecond)

	fmt.Println("  [1a direct IPv4]      managed  :", parseTraceIP(managed.ask("http4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [1b pre-existing KA]  managed  :", parseTraceIP(managed.ask("keep4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [1c sysproxy IPv4]    managed  :", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  [1d sysproxy IPv6]    managed  :", managed.ask(fmt.Sprintf("sysproxy http://[::1]:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  [1e UDP 53 direct]    managed  :", managed.ask("udpdns 1.1.1.1:53 example.com"))
	fmt.Println("  [1f local IPC ok]     managed  :", managed.ask("http4 http://"+ipcAddr+"/"))
	fmt.Println("  [1g unmanaged direct] unmanaged:", parseTraceIP(unmanaged.ask("http4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [1h unmanaged sysprx] unmanaged:", unmanaged.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  [1i helper flows]              :", ctrl.ask("flows"))

	fmt.Println("\n=== TEST 2: Dynamic remove -> restore daily -> re-add ===")
	fmt.Println("  remove:", ctrl.ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t0\t", *clashPort, port1, dedPID)))
	time.Sleep(800 * time.Millisecond)
	fmt.Println("  [2a after remove direct] managed:", parseTraceIP(managed.ask("http4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [2b after remove sysprx] managed:", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  re-add:", ctrl.ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t0\t%s", *clashPort, port1, dedPID, managedPath)))
	time.Sleep(1000 * time.Millisecond)
	fmt.Println("  [2c after re-add direct] managed:", parseTraceIP(managed.ask("http4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [2d after re-add sysprx] managed:", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))

	fmt.Println("\n=== TEST 3: Dedicated core crash/stop -> no fallback (incl. sysproxy 7897) ===")
	_ = dc.Stop()
	dc = nil
	time.Sleep(500 * time.Millisecond)
	fmt.Println("  [3a core dead direct]   managed  :", managed.ask("http4 https://1.1.1.1/cdn-cgi/trace"))
	fmt.Println("  [3b core dead sysproxy] managed  :", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  [3c core dead udp]      managed  :", managed.ask("udpdns 1.1.1.1:53 example.com"))
	fmt.Println("  [3d core dead unmgd]    unmanaged:", parseTraceIP(unmanaged.ask("http4 https://1.1.1.1/cdn-cgi/trace")))

	fmt.Println("\n=== TEST 4: Explicit BLOCK mode (channel disconnected) + local IPC preserved ===")
	fmt.Println("  block:", ctrl.ask(fmt.Sprintf("sync\t%d\t0\t0\tblock\t0\t%s", *clashPort, managedPath)))
	time.Sleep(500 * time.Millisecond)
	fmt.Println("  [4a block direct]   managed  :", managed.ask("http4 https://1.1.1.1/cdn-cgi/trace"))
	fmt.Println("  [4b block sysproxy] managed  :", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  [4c block udp]      managed  :", managed.ask("udpdns 1.1.1.1:53 example.com"))
	fmt.Println("  [4d block localIPC] managed  :", managed.ask("http4 http://"+ipcAddr+"/"))
	fmt.Println("  [4e block unmgd]    unmanaged:", parseTraceIP(unmanaged.ask("http4 https://1.1.1.1/cdn-cgi/trace")))

	fmt.Println("\n=== TEST 5: Dedicated Mihomo port change -> seamless redirect to new port ===")
	port2 := freePort()
	for port2 == port1 {
		port2 = freePort()
	}
	dc, dedPID2, dedIP2, err := startMihomoOnPort(coreBin, source, nodeName, iface, port2)
	if err != nil {
		fmt.Printf("FATAL startMihomoOnPort(%d): %v\n", port2, err)
		os.Exit(1)
	}
	fmt.Printf("  DEDICATED_MIHOMO_2 port=%d (was %d) pid=%d exit_ip=%s\n", port2, port1, dedPID2, dedIP2)
	fmt.Println("  sync_port2:", ctrl.ask(fmt.Sprintf("sync\t%d\t%d\t%d\tproxy\t0\t%s", *clashPort, port2, dedPID2, managedPath)))
	time.Sleep(800 * time.Millisecond)
	fmt.Println("  [5a new-port direct]   managed:", parseTraceIP(managed.ask("http4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [5b new-port sysproxy] managed:", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))

	fmt.Println("\n=== TEST 6: Force-kill parent controller while in BLOCK -> helper auto-exits & network restores ===")
	fmt.Println("  block_before_kill:", ctrl.ask(fmt.Sprintf("sync\t%d\t0\t0\tblock\t0\t%s", *clashPort, managedPath)))
	time.Sleep(500 * time.Millisecond)
	fmt.Println("  [6a blocked before kill] managed:", managed.ask("http4 https://1.1.1.1/cdn-cgi/trace"))
	fmt.Printf("  killing parent controller pid=%d (helper pid=%d)...\n", ctrl.cmd.Process.Pid, helperPID)
	ctrl.kill()
	ctrl = nil

	helperGone := false
	for i := 0; i < 40; i++ {
		if !engine.PIDAlive(uint32(helperPID)) {
			helperGone = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	fmt.Printf("  [6b helper auto-exited] helper_pid=%d gone=%v\n", helperPID, helperGone)
	time.Sleep(500 * time.Millisecond)
	fmt.Println("  [6c restored direct]    managed  :", parseTraceIP(managed.ask("http4 https://1.1.1.1/cdn-cgi/trace")))
	fmt.Println("  [6d restored sysproxy]  managed  :", managed.ask(fmt.Sprintf("sysproxy http://127.0.0.1:%d https://api.ipify.org", *clashPort)))
	fmt.Println("  [6e unmanaged intact]   unmanaged:", parseTraceIP(unmanaged.ask("http4 https://1.1.1.1/cdn-cgi/trace")))

	fmt.Printf("\nSUMMARY: daily=%s dedicated1=%s(port %d) dedicated2=%s(port %d) helper_gone=%v\n",
		dailyIP, dedIP, port1, dedIP2, port2, helperGone)
}
