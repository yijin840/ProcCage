//go:build windows

package transparent

import (
	"context"
	"testing"
	"unsafe"
)

func TestPBFlowStructSize(t *testing.T) {
	// C struct PB_FLOW on x64 Windows has 8-byte alignment and size 168 bytes.
	if got := unsafe.Sizeof(pbFlow{}); got != 168 {
		t.Fatalf("pbFlow sizeof = %d, want 168", got)
	}
}

func TestNormalizeSpecFailClosedAndDedup(t *testing.T) {
	// When DedicatedPort == 0, mode must clamp to block (fail-closed).
	s := NormalizeSpec(ApplySpec{
		ClashPort:     7897,
		DedicatedPort: 0,
		Mode:          ModeProxy,
		Paths:         []string{`C:\Apps\B.exe`, `c:\apps\b.exe`, `C:\Apps\A.exe`, "  "},
	})
	if s.Mode != ModeBlock {
		t.Fatalf("mode = %q, want %q", s.Mode, ModeBlock)
	}
	if len(s.Paths) != 2 {
		t.Fatalf("paths len = %d, want 2 (%v)", len(s.Paths), s.Paths)
	}
	if s.Paths[0] != `C:\Apps\A.exe` {
		t.Fatalf("paths[0] = %q, want C:\\Apps\\A.exe", s.Paths[0])
	}

	// Equality must be case-insensitive and order-independent.
	s2 := ApplySpec{
		ClashPort:     7897,
		DedicatedPort: 0,
		Mode:          ModeBlock,
		Paths:         []string{`c:\apps\a.exe`, `C:\APPS\B.EXE`},
	}
	if !SpecEqual(s, s2) {
		t.Fatalf("expected specs to be equal")
	}
}

func TestManagerNoUACWhenEmptyOrDisallowed(t *testing.T) {
	m := NewManager(t.TempDir(), "")

	// Empty paths should stay idle without error or UAC.
	st, err := m.Sync(context.Background(), ApplySpec{ClashPort: 7897, DedicatedPort: 12345, Mode: ModeProxy}, false)
	if err != nil {
		t.Fatalf("empty sync returned error: %v", err)
	}
	if st.NeedsElevation || st.HelperRunning || st.ActiveRules != 0 {
		t.Fatalf("unexpected status on empty sync: %+v", st)
	}

	// Non-empty paths with allowElevation=false must report NeedsElevation without prompting.
	st, err = m.Sync(context.Background(), ApplySpec{
		ClashPort:     7897,
		DedicatedPort: 12345,
		Mode:          ModeProxy,
		Paths:         []string{`C:\App\demo.exe`},
	}, false)
	if err != ErrNotElevated {
		t.Fatalf("err = %v, want ErrNotElevated", err)
	}
	if !st.NeedsElevation || st.EngineStarted {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Missing helper binaries must fail before triggering UAC.
	if err := m.ValidateAssets(); err == nil {
		t.Fatalf("expected ValidateAssets error on empty dir")
	}
}
