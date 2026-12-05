package config

import (
	"strings"
	"testing"
)

func existsYes(string) bool { return true }
func existsNo(string) bool  { return false }

// The legacy preset splits one application into two rows pointing at the
// WindowsApps layout. They must collapse into a single row.
func TestMigrateCollapsesLegacySplitIntoOne(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\app\ChatGPT.exe`, Enabled: true, Processes: []string{"ChatGPT.exe"}},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\app\resources\codex.exe`, Enabled: true, Processes: []string{"codex.exe"}},
	}}
	notes := MigrateLegacyCodex(cfg, existsYes)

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
	if len(notes) == 0 {
		t.Fatal("migration must be reported, not silent")
	}
}

// When the path is gone the rows still merge, but the result is disabled and the
// user is told to re-pick the executable. Deleting the entry outright would lose
// the fact that they had configured it.
func TestMigrateKeepsDisabledRowWhenPathMissing(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\app\ChatGPT.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\app\resources\codex.exe`, Enabled: true},
	}}
	notes := MigrateLegacyCodex(cfg, existsNo)

	if len(cfg.Apps) != 1 {
		t.Fatalf("expected one row, got %d", len(cfg.Apps))
	}
	if cfg.Apps[0].Enabled {
		t.Fatal("a row pointing at a missing path must be disabled")
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "不存在") {
		t.Fatalf("note must explain the missing path, got %v", notes)
	}
}

// A user-added application is never touched, even if it is named similarly.
func TestMigrateNeverTouchesUserApps(t *testing.T) {
	user := App{Name: "Codex", ExePath: `D:\Tools\my-codex\codex.exe`, Enabled: true, Processes: []string{"codex.exe"}}
	other := App{Name: "Antigravity", ExePath: `C:\Apps\Antigravity\Antigravity.exe`, Enabled: true}
	cfg := &AppConfig{Apps: []App{user, other}}

	notes := MigrateLegacyCodex(cfg, existsYes)
	if len(notes) != 0 {
		t.Fatalf("nothing should migrate, got %v", notes)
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

	if notes := MigrateLegacyCodex(cfg, existsYes); len(notes) != 0 {
		t.Fatalf("foreign path migrated: %v", notes)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].ExePath != app.ExePath {
		t.Fatal("user entry with a legacy name was modified")
	}
}

// Order is preserved and the merged row takes the first legacy position, so the
// list does not jump around after an upgrade.
func TestMigratePreservesOrder(t *testing.T) {
	cfg := &AppConfig{Apps: []App{
		{Name: "A", ExePath: `C:\a\a.exe`, Enabled: true},
		{Name: legacyCodexDesktop, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\ChatGPT.exe`, Enabled: true},
		{Name: "B", ExePath: `C:\b\b.exe`, Enabled: true},
		{Name: legacyCodexService, ExePath: `C:\Program Files\WindowsApps\OpenAI.Codex_1\codex.exe`, Enabled: true},
		{Name: "C", ExePath: `C:\c\c.exe`, Enabled: true},
	}}
	MigrateLegacyCodex(cfg, existsYes)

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
	MigrateLegacyCodex(cfg, existsYes)
	before := len(cfg.Apps)
	if notes := MigrateLegacyCodex(cfg, existsYes); len(notes) != 0 {
		t.Fatalf("second run migrated again: %v", notes)
	}
	if len(cfg.Apps) != before {
		t.Fatal("second run changed the app list")
	}
}