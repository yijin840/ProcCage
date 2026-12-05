package fallback

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"

	"ProcCage/internal/winexec"
)

const (
	// guardPrefix marks permanent block rules owned by ProcCage.
	guardPrefix = "ProcCage-Guard-"
	// legacyPrefix is the old conditional-emergency prefix. It is cleaned up so
	// an upgrade does not leave stale blocks behind.
	legacyPrefix = "ProcCage-Emergency-"
)

// runner abstracts command execution so firewall logic can be unit tested
// without touching the real Windows Firewall or requiring administrator rights.
type runner func(name string, args ...string) ([]byte, error)

type Firewall struct {
	// opMu serializes whole check-then-act sequences. Holding it across command
	// execution is required: "show rule, then add rule" must not interleave with
	// another goroutine doing the same, or both can observe "missing" and add.
	opMu sync.Mutex
	mu   sync.Mutex
	run  runner
	// calls is only populated by tests via newWithRunner; it is bounded so a
	// long-running production instance cannot grow it without limit.
	calls [][]string
}

const maxRecordedCalls = 256

func New() *Firewall { return &Firewall{run: winexecRunner} }

// newWithRunner is used by tests to capture commands instead of executing them.
func newWithRunner(r runner) *Firewall { return &Firewall{run: r} }

func (f *Firewall) recorded() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *Firewall) exec(name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	if len(f.calls) < maxRecordedCalls {
		f.calls = append(f.calls, append([]string{name}, args...))
	}
	r := f.run
	f.mu.Unlock()
	return r(name, args...)
}

func winexecRunner(name string, args ...string) ([]byte, error) {
	return winexec.Command(name, args...).CombinedOutput()
}

func guardName(path string) string {
	h := sha256.Sum256([]byte(strings.ToLower(path)))
	return fmt.Sprintf("%s%x", guardPrefix, h[:12])
}

// EnsureBlocked installs a permanent outbound block for every path and removes
// rules for paths that are no longer managed. It is idempotent.
//
// Loopback is not excluded by a separate allow rule, and deliberately so:
// Windows Firewall evaluates an explicit Block before any Allow, so an allow
// rule for 127.0.0.0/8 would have no effect. What actually keeps the relay
// reachable is that an application-scoped outbound Block does not apply to
// loopback traffic at all. That behaviour is covered by the coexistence test in
// tools/poc/winhook/verify-firewall.ps1 (case 1: a proxied request succeeds
// while the block is in force) and must be re-verified on a new Windows build
// before trusting it.
func (f *Firewall) EnsureBlocked(paths []string) error {
	f.opMu.Lock()
	defer f.opMu.Unlock()

	wanted := make(map[string]bool, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		name := guardName(path)
		wanted[name] = true
		if _, err := f.exec("netsh", "advfirewall", "firewall", "show", "rule", "name="+name); err == nil {
			continue // already present
		}
		out, err := f.exec("netsh", "advfirewall", "firewall", "add", "rule",
			"name="+name, "dir=out", "action=block", "program="+path,
			"enable=yes", "profile=any")
		if err != nil {
			return fmt.Errorf("防火墙阻断 %s 失败: %w: %s", path, err, strings.TrimSpace(string(out)))
		}
	}

	return f.pruneLocked(wanted)
}

// RemoveAll deletes every rule ProcCage owns, current and legacy.
func (f *Firewall) RemoveAll() error {
	f.opMu.Lock()
	defer f.opMu.Unlock()
	return f.pruneLocked(nil)
}

// pruneLocked keeps only the named rules and removes every other rule under the
// ProcCage prefixes. A nil keep set removes all of them.
func (f *Firewall) pruneLocked(keep map[string]bool) error {
	keepList := make([]string, 0, len(keep))
	for name := range keep {
		keepList = append(keepList, "'"+name+"'")
	}
	keepExpr := "@()"
	if len(keepList) > 0 {
		keepExpr = "@(" + strings.Join(keepList, ",") + ")"
	}
	script := "$keep=" + keepExpr + ";" +
		"Get-NetFirewallRule -DisplayName '" + guardPrefix + "*' -ErrorAction SilentlyContinue |" +
		" Where-Object { $_.DisplayName -notin $keep } | Remove-NetFirewallRule -ErrorAction Stop;" +
		"Get-NetFirewallRule -DisplayName '" + legacyPrefix + "*' -ErrorAction SilentlyContinue |" +
		" Remove-NetFirewallRule -ErrorAction Stop"
	out, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil && !strings.Contains(string(out), "No MSFT_NetFirewallRule") {
		return fmt.Errorf("清理防火墙规则失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ProbeLoopback checks that a loopback TCP connection can be established, which
// is what the hook relies on to reach the relay while a block is in force.
func (f *Firewall) ProbeLoopback(addr string) error {
	script := "$c=New-Object Net.Sockets.TcpClient;" +
		"$c.Connect('" + addr + "');" +
		"if($c.Connected){$c.Close();exit 0}else{exit 1}"
	out, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return fmt.Errorf("回环连通性检查失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// VerifyBlocked confirms that a rule for the given path really exists and is
// enabled. This is the check the launch gate needs: EnsureBlocked returning
// without error only means the command was accepted, while a rule can still be
// disabled by group policy or removed by a cleanup tool between calls.
//
// It deliberately queries the effective rule rather than trusting the earlier
// add: "we asked for a block" and "a block is in force" are different claims,
// and only the second one may be reported to the user.
func (f *Firewall) VerifyBlocked(paths []string) error {
	if len(paths) == 0 {
		// Nothing managed means nothing to block, which is consistent rather
		// than a failure.
		return nil
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		name := guardName(path)
		out, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			"$r=Get-NetFirewallRule -DisplayName '"+name+"' -ErrorAction SilentlyContinue;"+
				"if($r -and $r.Enabled -eq 'True' -and $r.Action -eq 'Block' -and $r.Direction -eq 'Outbound'){exit 0}else{exit 1}")
		if err != nil {
			return fmt.Errorf("防火墙规则未生效: %s: %s", path, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// CountRules returns how many ProcCage-owned rules exist. Used by the residual
// cleanup check so it can report what it would remove before doing it.
func (f *Firewall) CountRules() (int, error) {
	out, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		"@(Get-NetFirewallRule -DisplayName '"+guardPrefix+"*' -ErrorAction SilentlyContinue).Count")
	if err != nil {
		return 0, fmt.Errorf("统计防火墙规则失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	n := 0
	for _, c := range strings.TrimSpace(string(out)) {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return n, nil
}
