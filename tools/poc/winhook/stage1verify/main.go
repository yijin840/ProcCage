// Stage 1 verification driver.
//
// Answers one question about a real Chromium/Electron target: can hook64.dll
// actually be loaded into the main process, and can it then be inherited by the
// sandboxed renderer/GPU children? The production hook terminates any child
// whose injection fails, so a target that refuses the DLL does not degrade - it
// dies. That makes this an all-or-nothing check, not a partial one.
//
// It uses a controlled local SOCKS5 upstream rather than the user's Clash, so
// the experiment never depends on, or disturbs, the running setup. It touches
// no firewall rules, so it needs no elevation.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"ProcCage/internal/launcher"
	"ProcCage/internal/relay"
)

var out io.Writer = os.Stdout

func main() {
	target := flag.String("exe", "", "target executable")
	upstream := flag.String("upstream", "127.0.0.1:17788", "SOCKS5 upstream")
	wait := flag.Duration("wait", 20*time.Second, "how long to let the target run")
	args := flag.String("args", "", "target arguments, space separated")
	logPath := flag.String("log", "", "write findings to this file as well")
	dllPath := flag.String("dll", filepath.Join("build", "bin", "bin", "hook64.dll"), "hook DLL to test")
	flag.Parse()
	if *target == "" {
		fmt.Fprintln(os.Stderr, "usage: stage1verify -exe <program> [-args ...]")
		os.Exit(2)
	}
	// The launched target inherits this console's handles, and a GUI process
	// that keeps them open makes a piped reader wait for output that already
	// exists. A file sink makes the result readable regardless.
	if *logPath != "" {
		f, err := os.Create(*logPath)
		if err != nil {
			fatal("log: %v", err)
		}
		defer f.Close()
		out = io.MultiWriter(os.Stdout, f)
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
	fmt.Fprintf(out, "[stage1] relay :%d dns :%d -> %s\n", r.Port(), r.DNSPort(), *upstream)

	l, err := launcher.New(*dllPath)
	if err != nil {
		fatal("launcher: %v", err)
	}
	var argv []string
	if *args != "" {
		argv = strings.Fields(*args)
	}
	// The shell that runs this check exports ELECTRON_RUN_AS_NODE=1 and a
	// NODE_OPTIONS preload. Inherited by an Electron target, they turn it into a
	// plain Node process that exits without creating a window, so any result
	// measured with them present says nothing about the target. Cleared here
	// rather than in the caller so the check is self-contained.
	os.Unsetenv("ELECTRON_RUN_AS_NODE")
	os.Unsetenv("NODE_OPTIONS")
	proc, err := l.Start(*target, argv)
	if err != nil {
		// The launcher refusing is itself a result: it means the main process
		// could not be hooked, and it was terminated rather than run unprotected.
		fmt.Fprintf(out, "[stage1] LAUNCH-REFUSED: %v\n", err)
		fmt.Fprintln(out, "[stage1] RESULT=MAIN-PROCESS-UNHOOKABLE")
		os.Exit(1)
	}
	fmt.Fprintf(out, "[stage1] launched pid=%d with hook injected\n", proc.PID())

	deadline := time.Now().Add(*wait)
	var lastCount int
	for time.Now().Before(deadline) {
		if !alive(uint32(proc.PID())) {
			fmt.Fprintf(out, "[stage1] target pid=%d exited early\n", proc.PID())
			break
		}
		// Track the tree while it runs: a renderer that dies immediately would
		// otherwise be invisible by the time the tree is printed at the end.
		tree := treeOf(uint32(proc.PID()))
		if len(tree) != lastCount {
			fmt.Fprintf(out, "[stage1] tree size -> %d at +%s\n", len(tree),
				time.Since(deadline.Add(-*wait)).Round(time.Second))
			lastCount = len(tree)
		}
		time.Sleep(500 * time.Millisecond)
	}

	tree := treeOf(uint32(proc.PID()))
	fmt.Fprintf(out, "[stage1] final process tree (%d processes):\n", len(tree))
	sort.Slice(tree, func(i, j int) bool { return tree[i].pid < tree[j].pid })
	for _, p := range tree {
		fmt.Fprintf(out, "  pid=%-7d ppid=%-7d %s\n", p.pid, p.ppid, p.name)
	}

	st := r.Stats()
	fmt.Fprintf(out, "[stage1] relay stats accepted=%d proxied=%d upstreamFail=%d noMapping=%d\n",
		st.Accepted, st.Proxied, st.UpstreamFail, st.NoMapping)

	stillAlive := alive(uint32(proc.PID()))
	fmt.Fprintf(out, "[stage1] survived=%v exitcode=0x%08X\n", stillAlive, exitCode(uint32(proc.PID())))

	proc.Kill()
	proc.Wait()

	if stillAlive && st.Accepted > 0 {
		fmt.Fprintln(out, "[stage1] RESULT=INJECTION-OK")
	} else if stillAlive {
		fmt.Fprintln(out, "[stage1] RESULT=ALIVE-NO-TRAFFIC")
	} else {
		fmt.Fprintln(out, "[stage1] RESULT=DIED")
	}
}

type procRow struct {
	pid, ppid uint32
	name      string
}

// treeOf walks the child map of root, so each helper is reported with the
// parent that actually spawned it.
func treeOf(root uint32) []procRow {
	all := listProcs()
	byPid := map[uint32]procRow{}
	children := map[uint32][]uint32{}
	for _, p := range all {
		byPid[p.pid] = p
		children[p.ppid] = append(children[p.ppid], p.pid)
	}
	var out []procRow
	queue := []uint32{root}
	seen := map[uint32]bool{root: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if p, ok := byPid[cur]; ok {
			out = append(out, p)
		}
		for _, c := range children[cur] {
			if !seen[c] {
				seen[c] = true
				queue = append(queue, c)
			}
		}
	}
	return out
}

func listProcs() []procRow {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var out []procRow
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		out = append(out, procRow{
			pid:  entry.ProcessID,
			ppid: entry.ParentProcessID,
			name: windows.UTF16ToString(entry.ExeFile[:]),
		})
	}
	return out
}

// alive checks the process itself rather than matching a string in tasklist
// output, which would also match a pid that appears in some other column.
func alive(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

// exitCode reports the target's termination code. A non-zero code is what
// distinguishes a crash from a clean self-exit.
func exitCode(pid uint32) uint32 {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0xFFFFFFFF
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return 0xFFFFFFFE
	}
	return code
}

func fatal(format string, a ...interface{}) {
	fmt.Fprintf(os.Stderr, "[stage1] "+format+"\n", a...)
	os.Exit(1)
}
