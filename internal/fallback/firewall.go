package fallback

import (
	"ProcCage/internal/winexec"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
)

const rulePrefix = "ProcCage-Emergency-"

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

// recorded returns a copy of the command lines issued so far.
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

func ruleName(path string) string {
	h := sha256.Sum256([]byte(strings.ToLower(path)))
	return fmt.Sprintf("%s%x", rulePrefix, h[:12])
}
func (f *Firewall) Block(path string) error {
	if path == "" {
		return fmt.Errorf("应用程序路径为空")
	}
	f.opMu.Lock()
	defer f.opMu.Unlock()
	name := ruleName(path)
	// Deletion is safe only when the engine already protects this executable; do not delete existing blocks.
	if _, err := f.exec("netsh", "advfirewall", "firewall", "show", "rule", "name="+name); err == nil {
		return nil
	}
	out, err := f.exec("netsh", "advfirewall", "firewall", "add", "rule", "name="+name, "dir=out", "action=block", "program="+path, "enable=yes", "profile=any")
	if err != nil {
		return fmt.Errorf("防火墙阻断 %s 失败: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Retain removes rules for applications that are no longer managed, including rules left by a previous run.
func (f *Firewall) Retain(paths []string) error {
	f.opMu.Lock()
	defer f.opMu.Unlock()
	names := make([]string, 0, len(paths))
	for _, path := range paths {
		names = append(names, "'"+ruleName(path)+"'")
	}
	script := "$keep=@(" + strings.Join(names, ",") + "); Get-NetFirewallRule -DisplayName 'ProcCage-Emergency-*' -ErrorAction SilentlyContinue | Where-Object { $_.DisplayName -notin $keep } | Remove-NetFirewallRule -ErrorAction Stop"
	out, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return fmt.Errorf("更新防火墙规则失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
func (f *Firewall) UnblockAll() error {
	f.opMu.Lock()
	defer f.opMu.Unlock()
	// NetSecurity supports wildcard matching; netsh's delete rule name does not.
	script := `Get-NetFirewallRule -DisplayName 'ProcCage-Emergency-*' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction Stop`
	out, err := f.exec("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil && !strings.Contains(string(out), "No MSFT_NetFirewallRule") {
		return fmt.Errorf("清理防火墙规则失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
