package fallback

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"ProcCage/internal/engine"
	"ProcCage/internal/winexec"
)

const (
	// guardPrefix marks permanent block rules owned by ProcCage.
	guardPrefix = "ProcCage-Guard-"
	// ownerTag is written into each rule's description and is the ownership
	// proof the recovery script checks. A name prefix alone can be produced by
	// any tool or by hand, so the tag is the shared contract between the code
	// that creates rules and the script that removes them.
	ownerTag = "ProcCage-managed"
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
			"enable=yes", "profile=any", "description="+ownerTag+": "+path)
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
	// Enumerate the actual rules about to be removed, including remnants not
	// represented in the current configuration. A name prefix alone is not
	// ownership proof, and an unknown or live executable must keep its guard.
	inspect := "$ErrorActionPreference='Stop';[Console]::OutputEncoding=New-Object System.Text.UTF8Encoding $false;$keep=" + keepExpr + ";" +
		"$rules=@(Get-NetFirewallRule -PolicyStore PersistentStore -ErrorAction Stop | Where-Object { ($_.DisplayName -like '" + guardPrefix + "*' -or $_.DisplayName -like '" + legacyPrefix + "*') -and $_.DisplayName -notin $keep });" +
		"$paths=@(foreach($r in $rules){if($r.Description -notlike '" + ownerTag + "*'){throw 'Unverified rule ownership'};$f=@($r | Get-NetFirewallApplicationFilter -ErrorAction Stop);if($f.Count -ne 1 -or -not $f[0].Program -or $f[0].Program -eq 'Any'){throw 'Unknown protected executable'};[string]$f[0].Program});ConvertTo-Json -InputObject $paths -Compress"
	data, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", inspect)
	if err != nil {
		return fmt.Errorf("无法确认待清理规则的范围: %w", err)
	}
	var paths []string
	if err = json.Unmarshal(data, &paths); err != nil {
		return errors.New("无法解析待清理规则的范围")
	}
	live, err := engine.LivePathsChecked(paths)
	if err != nil {
		return fmt.Errorf("无法确认受保护进程状态: %w", err)
	}
	if len(live) > 0 {
		return fmt.Errorf("受保护进程仍在运行，已保留规则: %s", strings.Join(live, ", "))
	}
	script := "$keep=" + keepExpr + ";" +
		"Get-NetFirewallRule -PolicyStore PersistentStore -DisplayName '" + guardPrefix + "*' -ErrorAction SilentlyContinue |" +
		" Where-Object { $_.DisplayName -notin $keep } | Remove-NetFirewallRule -ErrorAction Stop;" +
		"Get-NetFirewallRule -PolicyStore PersistentStore -DisplayName '" + legacyPrefix + "*' -ErrorAction SilentlyContinue |" +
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

// VerifyError distinguishes three outcomes that were previously collapsed into
// one boolean. The difference drives what the UI may claim:
//
//   - nil: the block is confirmed in force for every path.
//   - ErrCannotVerify: the check itself could not run (no administrator rights,
//     firewall service unavailable, policy store unreadable). Nothing is known,
//     so the UI must report "protection unknown", never "blocked".
//   - any other error: the check ran and the block is NOT in force. That is a
//     real failure and must be reported as such.
var ErrCannotVerify = errors.New("无法确认防火墙状态")

// verifyScript builds the PowerShell probe.
//
// Four things are checked per rule, and each catches a different way a rule can
// look present but not block:
//
//  1. The rule exists in the *effective* policy store. A rule visible only in a
//     non-active store (a stale local store overridden by group policy) is not
//     applied, so -PolicyStore ActiveStore is used explicitly.
//  2. It is enabled, outbound, and blocking.
//  3. Its application filter names the exact executable path. A rule with no
//     application filter, or one pointing at a different file, blocks nothing
//     here - and a name-prefix match alone would never reveal that.
//  4. The firewall profile that is currently active has the firewall enabled.
//     If the domain/private/public profile in force is off, no rule blocks
//     anything, which is the case an existence check happily reports as fine.
//
// The script exits 2 when the probe cannot be evaluated, so "unknown" is
// distinguishable from "not in force" by exit code rather than by parsing text.
func verifyScript(name, path string) string {
	// The path is embedded in single quotes; firewall paths cannot contain a
	// single quote, but it is escaped anyway so a malformed path cannot break out.
	escPath := strings.ReplaceAll(path, "'", "''")
	return "" +
		"$ErrorActionPreference='Stop';" +
		"try{" +
		"$r=Get-NetFirewallRule -DisplayName '" + name + "' -PolicyStore ActiveStore -ErrorAction Stop;" +
		"}catch{" +
		// No such rule in the active store is a definite "not in force", not an
		// unknown: the probe ran and found nothing.
		"exit 1" +
		"};" +
		"if(-not $r){exit 1};" +
		"if($r.Enabled -ne 'True'){exit 1};" +
		"if($r.Action -ne 'Block'){exit 1};" +
		"if($r.Direction -ne 'Outbound'){exit 1};" +
		"try{" +
		"$af=$r|Get-NetFirewallApplicationFilter -ErrorAction Stop;" +
		"}catch{exit 2};" +
		"if(-not $af -or -not $af.Program){exit 1};" +
		"if($af.Program -ne '" + escPath + "'){exit 1};" +
		"try{" +
		"$profiles=Get-NetFirewallProfile -PolicyStore ActiveStore -ErrorAction Stop;" +
		"}catch{exit 2};" +
		"$on=$false;" +
		"foreach($p in $profiles){if($p.Enabled -eq 'True'){$on=$true}};" +
		"if(-not $on){exit 1};" +
		"exit 0"
}

// VerifyBlocked confirms that a rule for the given path really exists, is
// enabled, targets that exact executable, and sits under an enabled profile.
//
// This is the check the launch gate needs: EnsureBlocked returning without error
// only means the command was accepted, while a rule can still be absent from the
// active store, disabled by policy, scoped to another file, or neutralised by a
// profile where the firewall is off.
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
			verifyScript(name, path))
		if err != nil {
			// Exit code 2 means the probe could not evaluate. Report that as
			// unknown, so a non-administrator session does not get reported as a
			// confirmed block.
			if exitCode(err) == 2 {
				return fmt.Errorf("%w: %s: %s", ErrCannotVerify, path, strings.TrimSpace(string(out)))
			}
			return fmt.Errorf("防火墙规则未生效: %s: %s", path, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// exitCode extracts a process exit code from the error returned by Run.
func exitCode(err error) int {
	var ee interface{ ExitCode() int }
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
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
