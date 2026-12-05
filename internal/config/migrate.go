package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Legacy app names from the split-entry preset. They described one application
// as two rows (the desktop shell and its service), which does not match how
// ProcCage manages applications now: one row per managed executable group.
const (
	legacyCodexDesktop = "Codex 桌面"
	legacyCodexService = "Codex 服务"
	// consolidatedCodex is the single row the two legacy entries become.
	consolidatedCodex = "Codex"
)

// legacyCodexPath reports whether a path belongs to the old WindowsApps layout
// the split preset used.
func legacyCodexPath(path string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	return strings.Contains(lower, "openai.codex_") || strings.Contains(lower, "\\windowsapps\\")
}

// isLegacyCodexEntry reports whether one stored app is a legacy split entry.
//
// The name must match exactly and the path must carry the preset's signature, so
// a user who added their own application and happened to name it "Codex" is not
// touched.
func isLegacyCodexEntry(app App) bool {
	if app.Name != legacyCodexDesktop && app.Name != legacyCodexService {
		return false
	}
	return legacyCodexPath(app.ExePath)
}

// MigrateResult reports what a migration did, so the caller can both show it and
// decide whether to persist.
type MigrateResult struct {
	// Notes are user-facing sentences describing the change.
	Notes []string
	// Changed is true when the configuration was modified.
	Changed bool
	// Deferred is true when a precondition prevented migrating safely. The
	// configuration is left exactly as it was.
	Deferred bool
}

// MigrateLegacyCodex consolidates the old two-row Codex preset into one entry.
//
// Three properties matter, and each is a place a naive merge goes wrong:
//
//  1. Protection must not shrink. The merged row inherits the union of the
//     legacy rows' Processes and keeps ScanDir if either row had it. Dropping a
//     helper name would silently narrow what the firewall covers - the app would
//     still look protected while one of its executables became unblocked.
//  2. A user-defined "Codex" must survive untouched. If one already exists, no
//     second row is created; the legacy rows are dropped and that is reported.
//     Renaming or merging into the user's row would modify configuration they
//     wrote by hand.
//  3. Nothing may change while a legacy executable is running. Removing a row
//     prunes its firewall rules on the next reconcile, and pruning a rule under
//     a live process unblocks it. When that is detected the migration is
//     deferred rather than applied half-way.
func MigrateLegacyCodex(cfg *AppConfig, exists, running func(string) bool) MigrateResult {
	if cfg == nil || len(cfg.Apps) == 0 {
		return MigrateResult{}
	}
	if exists == nil {
		exists = func(string) bool { return false }
	}
	if running == nil {
		running = func(string) bool { return false }
	}

	var legacy []App
	for _, app := range cfg.Apps {
		if isLegacyCodexEntry(app) {
			legacy = append(legacy, app)
		}
	}
	if len(legacy) == 0 {
		return MigrateResult{}
	}

	// Property 3: refuse to change rules out from under a running process.
	for _, app := range legacy {
		if running(app.ExePath) {
			return MigrateResult{
				Deferred: true,
				Notes: []string{fmt.Sprintf("旧的「%s」「%s」仍在运行，已延后合并；关闭后重启 ProcCage 即可完成。",
					legacyCodexDesktop, legacyCodexService)},
			}
		}
	}

	// Property 1: union the protection info before anything else, so no branch
	// below can lose it.
	processSet := map[string]bool{}
	scanDir := false
	for _, app := range legacy {
		for _, p := range app.Processes {
			if p != "" {
				processSet[p] = true
			}
		}
		if app.ScanDir {
			scanDir = true
		}
	}
	enabled := false
	for _, app := range legacy {
		if app.Enabled {
			enabled = true
		}
	}

	// Prefer a path that exists, and prefer the desktop shell when both do: it
	// is the executable a user launches.
	var target string
	for _, app := range legacy {
		if app.Name == legacyCodexDesktop && exists(app.ExePath) {
			target = app.ExePath
			break
		}
	}
	if target == "" {
		for _, app := range legacy {
			if exists(app.ExePath) {
				target = app.ExePath
				break
			}
		}
	}
	if target == "" {
		// Nothing on disk: keep the most specific path so the user can see what
		// it used to point at.
		target = legacy[0].ExePath
	}
	processSet[filepath.Base(target)] = true

	var processes []string
	for p := range processSet {
		processes = append(processes, p)
	}

	// Property 2: never duplicate a user's own row.
	userHasCodex := false
	for _, app := range cfg.Apps {
		if !isLegacyCodexEntry(app) && strings.EqualFold(app.Name, consolidatedCodex) {
			userHasCodex = true
			break
		}
	}

	res := MigrateResult{Changed: true}

	// Rebuild the list, replacing the first legacy position with the merged row
	// (or nothing, when the user already has one).
	out := make([]App, 0, len(cfg.Apps))
	placed := false
	for _, app := range cfg.Apps {
		if !isLegacyCodexEntry(app) {
			out = append(out, app)
			continue
		}
		if placed {
			continue
		}
		placed = true
		if userHasCodex {
			continue
		}
		out = append(out, App{
			Name:      consolidatedCodex,
			ExePath:   target,
			Enabled:   enabled && exists(target),
			ScanDir:   scanDir,
			Processes: processes,
		})
	}
	cfg.Apps = out

	switch {
	case userHasCodex:
		res.Notes = append(res.Notes, fmt.Sprintf("已移除旧的「%s」「%s」；你已自行添加「%s」，保持不变。",
			legacyCodexDesktop, legacyCodexService, consolidatedCodex))
	case !exists(target):
		res.Notes = append(res.Notes, fmt.Sprintf("旧的「%s」「%s」指向的路径已不存在，已合并为「%s」并停用；请重新选择 .exe。",
			legacyCodexDesktop, legacyCodexService, consolidatedCodex))
	default:
		res.Notes = append(res.Notes, fmt.Sprintf("已将旧的「%s」「%s」合并为单个应用「%s」，并保留其关联进程与目录扫描设置。",
			legacyCodexDesktop, legacyCodexService, consolidatedCodex))
	}
	return res
}