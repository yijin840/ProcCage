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
// the split preset used. Both conditions are checked because a path can stop
// existing for unrelated reasons, and only the preset's own signature should be
// migrated.
func legacyCodexPath(path string) bool {
	lower := strings.ToLower(filepath.ToSlash(path))
	return strings.Contains(lower, "openai.codex_") || strings.Contains(lower, "\\windowsapps\\")
}

// isLegacyCodexEntry reports whether one stored app is a legacy split entry.
//
// The name must match exactly and the path must carry the preset's signature, so
// a user who added their own application and happened to name it "Codex" is not
// touched. This is the boundary the instruction calls out: migrate the preset,
// never silently modify what the user added.
func isLegacyCodexEntry(app App) bool {
	if app.Name != legacyCodexDesktop && app.Name != legacyCodexService {
		return false
	}
	return legacyCodexPath(app.ExePath)
}

// MigrateLegacyCodex consolidates the old two-row Codex preset into one entry.
//
// It returns user-facing notes describing what changed, so the migration is
// visible rather than silent. Two outcomes are possible:
//
//   - A usable executable is found: the split rows collapse into one "Codex" row
//     pointing at it, keeping the enabled state if either row was enabled.
//   - Nothing on disk matches: the row is kept but disabled, with a note telling
//     the user to pick the .exe again. Deleting the configuration would lose the
//     fact that they had configured something.
//
// Entries that do not match the legacy signature are never reordered, renamed or
// removed.
func MigrateLegacyCodex(cfg *AppConfig, exists func(string) bool) []string {
	if cfg == nil || len(cfg.Apps) == 0 {
		return nil
	}
	if exists == nil {
		exists = func(string) bool { return false }
	}

	var legacy []App
	var rest []App
	for _, app := range cfg.Apps {
		if isLegacyCodexEntry(app) {
			legacy = append(legacy, app)
			continue
		}
		rest = append(rest, app)
	}
	if len(legacy) == 0 {
		return nil
	}

	// Preserve the outcome the user had: if either half was enabled the merged
	// row stays enabled, because disabling it would silently stop protecting
	// something they had turned on.
	enabled := false
	for _, app := range legacy {
		if app.Enabled {
			enabled = true
		}
	}

	// Prefer a path that exists, and prefer the desktop shell over the service
	// when both are present: it is the executable a user launches.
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
	if target == "" && len(legacy) > 0 {
		// Nothing on disk: keep the most specific path we had so the user can see
		// what it used to point at.
		target = legacy[0].ExePath
	}

	merged := App{
		Name:      consolidatedCodex,
		ExePath:   target,
		Enabled:   enabled && exists(target),
		Processes: []string{filepath.Base(target)},
	}

	var notes []string
	if exists(target) {
		notes = append(notes, fmt.Sprintf("已将旧的「%s」「%s」合并为单个应用「%s」。",
			legacyCodexDesktop, legacyCodexService, consolidatedCodex))
	} else {
		notes = append(notes, fmt.Sprintf("旧的「%s」「%s」指向的路径已不存在，已合并为「%s」并停用；请重新选择 .exe。",
			legacyCodexDesktop, legacyCodexService, consolidatedCodex))
	}

	// Keep every non-legacy entry exactly as it was, in its original order, and
	// place the merged row where the first legacy row was.
	out := make([]App, 0, len(rest)+1)
	mergedPlaced := false
	for _, app := range cfg.Apps {
		if isLegacyCodexEntry(app) {
			if !mergedPlaced {
				out = append(out, merged)
				mergedPlaced = true
			}
			continue
		}
		out = append(out, app)
	}
	cfg.Apps = out
	return notes
}