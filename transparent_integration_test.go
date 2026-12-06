package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ProcCage/internal/config"
	"ProcCage/internal/icons"
	"ProcCage/internal/launcher"
	"ProcCage/internal/transparent"
)

type fakeTransparent struct {
	mu          sync.Mutex
	elevated    bool
	denyUAC     bool
	closed      bool
	syncCalls   int
	lastSpec    transparent.ApplySpec
	lastAllowed bool
	status      transparent.Status
}

func (f *fakeTransparent) Sync(_ context.Context, raw transparent.ApplySpec, allowElevation bool) (transparent.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncCalls++
	f.lastAllowed = allowElevation
	spec := transparent.NormalizeSpec(raw)
	f.lastSpec = spec

	if len(spec.Paths) == 0 {
		f.status = transparent.Status{
			HelperRunning: f.elevated,
			EngineStarted: false,
			ActiveRules:   0,
			Mode:          spec.Mode,
			ClashPort:     spec.ClashPort,
		}
		return f.status, nil
	}
	if !f.elevated {
		if !allowElevation {
			f.status = transparent.Status{
				HelperRunning:  false,
				EngineStarted:  false,
				ActiveRules:    0,
				Mode:           spec.Mode,
				ClashPort:      spec.ClashPort,
				NeedsElevation: true,
			}
			return f.status, transparent.ErrNotElevated
		}
		if f.denyUAC {
			f.status = transparent.Status{
				NeedsElevation: true,
				LastError:      transparent.ErrUACDenied.Error(),
			}
			return f.status, transparent.ErrUACDenied
		}
		f.elevated = true
	}
	f.status = transparent.Status{
		HelperRunning: true,
		HelperPID:     4242,
		EngineStarted: true,
		ActiveRules:   len(spec.Paths),
		Mode:          spec.Mode,
		ClashPort:     spec.ClashPort,
		DedicatedPort: spec.DedicatedPort,
	}
	return f.status, nil
}

func (f *fakeTransparent) Status() transparent.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeTransparent) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.elevated = false
	f.status = transparent.Status{}
	return nil
}

func newTransparentTestApp(t *testing.T) (*App, *fakeTransparent, string) {
	t.Helper()
	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "SampleApp.exe")
	if err := os.WriteFile(fakeExe, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(dir, "data")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfg := &config.AppConfig{ClashPort: 7897, ConnectMode: config.ModeAuto, Apps: []config.App{}}
	store := config.NewStore(cfgDir)
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	fp := &fakeTransparent{}
	a := &App{
		cfgDir:        cfgDir,
		store:         store,
		cfg:           cfg,
		proxyMgr:      fp,
		state:         ViewState{Apps: []AppView{}, NodeMembers: []string{}},
		stopCh:        make(chan struct{}),
		managed:       map[string]*launcher.Process{},
		nativeManaged: map[string]*exec.Cmd{},
		icons:         icons.New(),
	}
	return a, fp, fakeExe
}

func TestTransparentAddToggleRemoveAndShutdownLifecycle(t *testing.T) {
	a, fp, fakeExe := newTransparentTestApp(t)

	// 1. Adding an app before connecting the dedicated channel does not trigger
	// premature UAC and does not pollute LastError.
	st := a.AddApp("", fakeExe, true)
	if st.LastError != "" {
		t.Fatalf("AddApp before connect unexpected error: %s", st.LastError)
	}
	if fp.elevated {
		t.Fatal("AddApp before channel connect must not trigger premature UAC")
	}
	if len(st.Apps) != 1 || st.Apps[0].StateText != "待连接生效" {
		t.Fatalf("expected 待连接生效 before connect, got %+v", st.Apps)
	}

	// 2. Removing an app while un-elevated must not leak ErrNotElevated into LastError.
	st, err := a.RemoveApp("SampleApp")
	if err != nil || st.LastError != "" {
		t.Fatalf("RemoveApp while un-elevated err=%v lastError=%q", err, st.LastError)
	}

	// 3. Once the dedicated channel is connected, AddApp immediately triggers on-demand
	// elevation and installs the full-path rule.
	a.mu.Lock()
	a.state.ChannelReady = true
	a.mu.Unlock()
	st = a.AddApp("", fakeExe, true)
	if st.LastError != "" {
		t.Fatalf("AddApp while connected unexpected error: %s", st.LastError)
	}
	if !fp.elevated || len(fp.lastSpec.Paths) != 1 || !strings.EqualFold(fp.lastSpec.Paths[0], fakeExe) {
		t.Fatalf("expected rule for %s, got elevated=%v spec=%+v", fakeExe, fp.elevated, fp.lastSpec)
	}
	// Without a live dedicated core process, refresh keeps fail-closed ModeBlock.
	if fp.lastSpec.Mode != transparent.ModeBlock {
		t.Fatalf("expected fail-closed ModeBlock without core, got %s", fp.lastSpec.Mode)
	}
	if len(st.Apps) != 1 || st.Apps[0].State != AppBlocked {
		t.Fatalf("expected AppBlocked while channel unavailable, got %+v", st.Apps)
	}

	// 4. ToggleApp(false) immediately revokes the rule.
	st = a.ToggleApp("SampleApp", false)
	if len(fp.lastSpec.Paths) != 0 {
		t.Fatalf("expected empty rule paths after disable, got %+v", fp.lastSpec.Paths)
	}
	if len(st.Apps) != 1 || st.Apps[0].State != AppStopped {
		t.Fatalf("expected AppStopped after disable, got %+v", st.Apps)
	}

	// 5. ToggleApp(true) re-enables immediately.
	st = a.ToggleApp("SampleApp", true)
	if len(fp.lastSpec.Paths) != 1 {
		t.Fatalf("expected 1 rule path after re-enable, got %+v", fp.lastSpec.Paths)
	}

	// 6. RemoveApp revokes rule immediately without killing anything.
	st, err = a.RemoveApp("SampleApp")
	if err != nil {
		t.Fatalf("RemoveApp err: %v", err)
	}
	if len(st.Apps) != 0 || len(fp.lastSpec.Paths) != 0 {
		t.Fatalf("expected empty apps and empty rules after remove, got apps=%d rules=%v", len(st.Apps), fp.lastSpec.Paths)
	}

	// 7. Shutdown cleanly closes the transparent proxy manager.
	if err := a.Quit(); err != nil {
		t.Fatalf("Quit err: %v", err)
	}
	if !fp.closed {
		t.Fatal("expected transparent manager to be closed on Quit")
	}
}

func TestTransparentDeniedUACReportsUnmanagedHonesty(t *testing.T) {
	a, fp, fakeExe := newTransparentTestApp(t)
	fp.denyUAC = true
	a.mu.Lock()
	a.state.ChannelReady = true
	a.mu.Unlock()

	st := a.AddApp("", fakeExe, true)
	if st.LastError != "" {
		t.Fatalf("AddApp should not leave a blocking error bar when UAC is denied: %q", st.LastError)
	}
	if st.ProxyActive {
		t.Fatal("ProxyActive must be false when UAC was denied")
	}
	if !st.ProxyNeedsAuth {
		t.Fatal("ProxyNeedsAuth must be true when UAC was denied")
	}
	if len(st.Apps) != 1 || st.Apps[0].State != AppUnmanaged {
		t.Fatalf("app must be reported as AppUnmanaged when UAC denied, got %+v", st.Apps)
	}

	// Toggling an app ON when channel is connected and UAC is denied must revert Enabled to false.
	st = a.ToggleApp("SampleApp", false)
	a.mu.Lock()
	a.state.ChannelReady = true
	a.mu.Unlock()
	st = a.ToggleApp("SampleApp", true)
	if len(st.Apps) != 1 || st.Apps[0].Enabled {
		t.Fatalf("expected switch to revert to disabled when UAC denied, got %+v", st.Apps)
	}

	// Once user approves UAC via EnableTransparentProxy, state transitions to active.
	fp.denyUAC = false
	a.mu.Lock()
	a.cfg.Apps[0].Enabled = true
	a.mu.Unlock()
	st, err := a.EnableTransparentProxy()
	if err != nil {
		t.Fatalf("EnableTransparentProxy failed: %v", err)
	}
	if !st.ProxyActive || st.ProxyNeedsAuth {
		t.Fatalf("expected active proxy after authorization, got active=%v needsAuth=%v", st.ProxyActive, st.ProxyNeedsAuth)
	}
}

func TestTransparentNoBackgroundUACOnRestart(t *testing.T) {
	a, fp, fakeExe := newTransparentTestApp(t)
	a.cfg.Apps = []config.App{{Name: "SampleApp", ExePath: fakeExe, Enabled: true, ScanDir: true}}

	// Background refresh must never request UAC elevation.
	a.refreshDedicated()
	if fp.lastAllowed {
		t.Fatal("background refresh must never set allowElevation=true")
	}
	st := a.GetState()
	if st.ProxyActive || !st.ProxyNeedsAuth {
		t.Fatalf("expected ProxyActive=false ProxyNeedsAuth=true on restart before user authorization, got %+v", st)
	}
	if len(st.Apps) != 1 || st.Apps[0].State != AppUnmanaged {
		t.Fatalf("expected AppUnmanaged before authorization, got %+v", st.Apps)
	}
}
