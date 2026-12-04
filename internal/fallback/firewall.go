package fallback

import (
	"ProcCage/internal/winexec"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
)

const rulePrefix = "ProcCage-Emergency-"

type Firewall struct{ mu sync.Mutex }

func New() *Firewall { return &Firewall{} }
func ruleName(path string) string {
	h := sha256.Sum256([]byte(strings.ToLower(path)))
	return fmt.Sprintf("%s%x", rulePrefix, h[:12])
}
func (f *Firewall) Block(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path == "" {
		return fmt.Errorf("应用程序路径为空")
	}
	name := ruleName(path)
	// Deletion is safe only when the engine already protects this executable; do not delete existing blocks.
	check := winexec.Command("netsh", "advfirewall", "firewall", "show", "rule", "name="+name)
	if check.Run() == nil {
		return nil
	}
	out, err := winexec.Command("netsh", "advfirewall", "firewall", "add", "rule", "name="+name, "dir=out", "action=block", "program="+path, "enable=yes", "profile=any").CombinedOutput()
	if err != nil {
		return fmt.Errorf("防火墙阻断 %s 失败: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Retain removes rules for applications that are no longer managed, including rules left by a previous run.
func (f *Firewall) Retain(paths []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, 0, len(paths))
	for _, path := range paths {
		names = append(names, "'"+ruleName(path)+"'")
	}
	script := "$keep=@(" + strings.Join(names, ",") + "); Get-NetFirewallRule -DisplayName 'ProcCage-Emergency-*' -ErrorAction SilentlyContinue | Where-Object { $_.DisplayName -notin $keep } | Remove-NetFirewallRule -ErrorAction Stop"
	out, err := winexec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("更新防火墙规则失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
func (f *Firewall) UnblockAll() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// NetSecurity supports wildcard matching; netsh's delete rule name does not.
	script := `Get-NetFirewallRule -DisplayName 'ProcCage-Emergency-*' -ErrorAction SilentlyContinue | Remove-NetFirewallRule -ErrorAction Stop`
	out, err := winexec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No MSFT_NetFirewallRule") {
		return fmt.Errorf("清理防火墙规则失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
