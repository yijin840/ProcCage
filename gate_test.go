package main

import (
	"strings"
	"testing"

	"ProcCage/internal/channel"
	"ProcCage/internal/config"
	"ProcCage/internal/launcher"
)

// The guard path set must never contain a shared interpreter, even when the
// application's own directory ships one. This is the rule the frozen spec calls
// out as a hard boundary.
func TestManagedPathsExcludesSharedTools(t *testing.T) {
	cfg := &config.AppConfig{Apps: []config.App{
		{
			Name:      "Codex 服务",
			ExePath:   `C:\Apps\Codex\codex.exe`,
			Enabled:   true,
			Processes: []string{"codex.exe", "node.exe", "git.exe", "python.exe", "pwsh.exe"},
		},
	}}
	paths := managedPaths(cfg)
	for _, p := range paths {
		lower := strings.ToLower(p)
		for _, banned := range []string{"node.exe", "git.exe", "python.exe", "pwsh.exe"} {
			if strings.HasSuffix(lower, banned) {
				t.Fatalf("shared tool leaked into guard rules: %s", p)
			}
		}
	}
	if len(paths) != 1 {
		t.Fatalf("only the main executable should remain, got %v", paths)
	}
}

// A disabled application contributes no rules, so disabling it really stops it
// being blocked rather than leaving stale rules behind.
func TestManagedPathsSkipsDisabledApps(t *testing.T) {
	cfg := &config.AppConfig{Apps: []config.App{
		{Name: "off", ExePath: `C:\Apps\off.exe`, Enabled: false, Processes: []string{"off.exe"}},
	}}
	if got := managedPaths(cfg); len(got) != 0 {
		t.Fatalf("disabled app produced rules: %v", got)
	}
}

// The status sentence must name the real cause, and the removed label must not
// come back.
func TestGuardTextIsAccurate(t *testing.T) {
	cases := []struct {
		name     string
		guard    channel.GuardState
		conflict string
		title    string
		clash    bool
		engine   bool
		want     string
	}{
		{"active", channel.GuardActive, "", "专用通道正常", true, true, "专用通道正常"},
		{"conflict", channel.GuardBlocking, "TUN 模式已开启", "专用通道正常", true, true, "环境冲突 · 已阻断"},
		// Contract change: the headline is now the first entry of the ordered
		// issue list rather than a fixed phrase. "Clash 未运行" is the issue's own
		// title, so the headline and the detail line describe the same condition.
		// The old "代理离线" wording described the symptom, not the cause, and
		// could disagree with the body text underneath it.
		{"clash down", channel.GuardBlocking, "", "Clash 未运行", false, true, "Clash 未运行 · 已阻断"},
		{"relay down", channel.GuardBlocking, "", "专用通道正常", true, false, "中继未就绪 · 已阻断"},
		{"error", channel.GuardError, "", "", true, true, "保护状态异常"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := guardText(c.guard, c.conflict, c.title, c.clash, c.engine)
			if got != c.want {
				t.Fatalf("guardText = %q, want %q", got, c.want)
			}
			if strings.Contains(got, "隔离环境正常") {
				t.Fatal("the removed status text came back")
			}
			if strings.Contains(got, "规则未验证") {
				t.Fatal("the removed status text came back")
			}
		})
	}
}

// An application the user started outside ProcCage has no hook, so it must be
// reported as unmanaged rather than isolated.
func TestUnmanagedStateIsNotLabelledIsolated(t *testing.T) {
	a := &App{
		cfg:     &config.AppConfig{},
		managed: map[string]*launcher.Process{},
		state:   ViewState{Guard: channel.GuardActive},
	}
	views := a.appViewsForTest([]config.App{
		{Name: "foreign", ExePath: `C:\nope\does-not-exist.exe`, Enabled: true},
	})
	if len(views) != 1 {
		t.Fatalf("expected one view, got %d", len(views))
	}
	if views[0].State != AppStopped {
		t.Fatalf("a process that is not running must be stopped, got %s", views[0].State)
	}
}

// The launch gate must refuse when no hook DLL is present, because running the
// target unprotected is a direct connection.
func TestLaunchRefusesWithoutHook(t *testing.T) {
	a := &App{
		cfg:     &config.AppConfig{Apps: []config.App{{Name: "x", Enabled: true, ExePath: "x.exe"}}},
		managed: map[string]*launcher.Process{},
	}
	if _, err := a.LaunchApp("x"); err == nil {
		t.Fatal("launch must be refused without a hook DLL")
	}
}

// A hosted application whose channel is blocking must be shown as blocked, not
// as isolated: the process is up but cannot reach the network.
func TestHostedAppShowsBlockedWhenGuardBlocking(t *testing.T) {
	a := &App{
		cfg:     &config.AppConfig{},
		managed: map[string]*launcher.Process{"hosted": {}},
		state:   ViewState{Guard: channel.GuardBlocking},
	}
	views := a.appViewsForTest([]config.App{
		{Name: "hosted", ExePath: `C:\nope\hosted.exe`, Enabled: true},
	})
	if len(views) != 1 || views[0].State != AppBlocked {
		t.Fatalf("want blocked, got %+v", views)
	}
	// Contract change: a hosted application now offers "open", never "restart".
	// "restart" on a running, protected application invited a click that closed
	// and relaunched the user's work for no benefit, and on a blocked one it
	// would not fix the channel that is actually down. The action is to bring
	// the window forward; closing is available through the row menu, where it is
	// also guarded by the no-force-kill rule.
	if views[0].Action != "open" {
		t.Fatalf("a hosted app must offer open, got %q", views[0].Action)
	}
	if views[0].Action == "restart" {
		t.Fatal("hosted apps must never be offered restart")
	}
}