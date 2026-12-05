package config

import (
	"strings"
	"testing"
)

func existsYes(string) bool { return true }
func existsNo(string) bool  { return false }
func runningNo(string) bool { return false }
func runningYes(string) bool { return true }

// The legacy preset splits one application into two rows pointing at the
// WindowsApps layout. They must collapse into a single row.
func TestMigrateCollapsesLegacySplitIntoOne(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\app\ChatGPT.exe`, Enabled: true, Processes: []string{"ChatGPT.exe"}},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\app\resources\codex.exe`, Enabled: true, Processes: []string{"codex.exe"}},
	}}
	res := MigrateLegacyCodex(cfg, existsYes, runningNo)

	if len(cfg.Apps) != 1 {
		t.Fatalf("expected one merged row, got %d: %+v", len(cfg.Apps), cfg.Apps)
	}
	merged := cfg.Apps[0]
	if merged.Name != consolidatedCodex {
		t.Fatalf("merged name = %q", merged.Name)
	}
	if !strings.HasSuffix(strings.ToLower(merged.ExePath), "chatgpt.exe") {
		t.Fatalf("should prefer the desktop shell, got %q", merged.ExePath)
	}
	if !merged.Enabled {
		t.Fatal("a previously enabled app must stay enabled")
	}
	if len(res.Notes) == 0 {
		t.Fatal("migration must be reported, not silent")
	}
	if !res.Changed || res.Deferred {
		t.Fatalf("unexpected result flags: %+v", res)
	}
}

// Protection must not shrink. Losing a helper name would leave that executable
// unblocked while the row still looked protected.
func TestMigrateKeepsAllProcessesAndScanDir(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true,
			Processes: []string{"ChatGPT.exe"}},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true,
			ScanDir: true, Processes: []string{"codex.exe", "codex-code-mode-host.exe", "node_repl.exe"}},
	}}
	MigrateLegacyCodex(cfg, existsYes, runningNo)

	if len(cfg.Apps) != 1 {
		t.Fatalf("expected one row, got %d", len(cfg.Apps))
	}
	merged := cfg.Apps[0]
	if !merged.ScanDir {
		t.Fatal("ScanDir was dropped, which narrows protection")
	}
	got := map[string]bool{}
	for _, p := range merged.Processes {
		got[p] = true
	}
	for _, want := range []string{"codex.exe", "codex-code-mode-host.exe", "node_repl.exe", "ChatGPT.exe"} {
		if !got[want] {
			t.Errorf("process %q was lost in the merge; merged=%v", want, merged.Processes)
		}
	}
}

// Removing a row prunes its firewall rules, and pruning under a live process
// unblocks it. The migration must defer instead.
func TestMigrateDefersWhileLegacyAppRuns(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true},
	}}
	before := len(cfg.Apps)
	res := MigrateLegacyCodex(cfg, existsYes, runningYes)

	if !res.Deferred {
		t.Fatal("migration should defer while a legacy executable runs")
	}
	if res.Changed {
		t.Fatal("a deferred migration must not report a change")
	}
	if len(cfg.Apps) != before {
		t.Fatal("a deferred migration modified the configuration")
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "仍在运行") {
		t.Fatalf("deferral must be explained, got %v", res.Notes)
	}
}

// A user-defined Codex row must not be duplicated, renamed or merged into.
func TestMigrateRespectsUserCodexEntry(t *testing.T) {
	user := App{Name: "Codex", ExePath: `D:\Tools\my-codex\codex.exe`, Enabled: true, Processes: []string{"codex.exe"}}
	cfg := &AppConfig{Apps: []App{
		user,
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true},
	}}
	res := MigrateLegacyCodex(cfg, existsYes, runningNo)

	if len(cfg.Apps) != 1 {
		t.Fatalf("expected only the user's row to remain, got %+v", cfg.Apps)
	}
	if cfg.Apps[0].ExePath != user.ExePath {
		t.Fatalf("user row was modified: %+v", cfg.Apps[0])
	}
	if len(cfg.Apps[0].Processes) != 1 || cfg.Apps[0].Processes[0] != "codex.exe" {
		t.Fatalf("user processes were modified: %v", cfg.Apps[0].Processes)
	}
	if len(res.Notes) == 0 {
		t.Fatal("dropping legacy rows must be reported")
	}
}

// When the path is gone the rows still merge, but the result is disabled and the
// user is told to re-pick the executable.
func TestMigrateKeepsDisabledRowWhenPathMissing(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true},
	}}
	res := MigrateLegacyCodex(cfg, existsNo, runningNo)

	if len(cfg.Apps) != 1 {
		t.Fatalf("expected one row, got %d", len(cfg.Apps))
	}
	if cfg.Apps[0].Enabled {
		t.Fatal("a row pointing at a missing path must be disabled")
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "不存在") {
		t.Fatalf("note must explain the missing path, got %v", res.Notes)
	}
}

// A user-added application is never touched, even if it is named similarly.
func TestMigrateNeverTouchesUserApps(t *testing.T) {
	user := App{Name: "Codex", ExePath: `D:\Tools\my-codex\codex.exe`, Enabled: true, Processes: []string{"codex.exe"}}
	other := App{Name: "Antigravity", ExePath: `C:\Apps\Antigravity\Antigravity.exe`, Enabled: true}
	cfg := &AppConfig{Apps: []App{user, other}}

	res := MigrateLegacyCodex(cfg, existsYes, runningNo)
	if res.Changed || len(res.Notes) != 0 {
		t.Fatalf("nothing should migrate, got %+v", res)
	}
	if len(cfg.Apps) != 2 {
		t.Fatalf("apps changed: %+v", cfg.Apps)
	}
	if cfg.Apps[0].ExePath != user.ExePath || cfg.Apps[1].Name != other.Name {
		t.Fatal("user entries were reordered or modified")
	}
}

// A legacy-named entry whose path is NOT the preset signature is user data: the
// name alone must not be enough to migrate it.
func TestMigrateIgnoresLegacyNameWithForeignPath(t *testing.T) {
	app := App{Name: legacyCodexDesktop, ExePath: `D:\MyStuff\ChatGPT.exe`, Enabled: true}
	cfg := &AppConfig{Apps: []App{app}}

	if res := MigrateLegacyCodex(cfg, existsYes, runningNo); res.Changed {
		t.Fatalf("foreign path migrated: %+v", res)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].ExePath != app.ExePath {
		t.Fatal("user entry with a legacy name was modified")
	}
}

// Order is preserved and the merged row takes the first legacy position.
func TestMigratePreservesOrder(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: "A", ExePath: `C:\a\a.exe`, Enabled: true},
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true},
		{Name: "B", ExePath: `C:\b\b.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true},
		{Name: "C", ExePath: `C:\c\c.exe`, Enabled: true},
	}}
	MigrateLegacyCodex(cfg, existsYes, runningNo)

	got := []string{}
	for _, a := range cfg.Apps {
		got = append(got, a.Name)
	}
	want := []string{"A", consolidatedCodex, "B", "C"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// Running the migration twice must be a no-op the second time.
func TestMigrateIsIdempotent(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true},
	}}
	MigrateLegacyCodex(cfg, existsYes, runningNo)
	before := len(cfg.Apps)
	if res := MigrateLegacyCodex(cfg, existsYes, runningNo); res.Changed {
		t.Fatalf("second run migrated again: %+v", res)
	}
	if len(cfg.Apps) != before {
		t.Fatal("second run changed the app list")
	}
}