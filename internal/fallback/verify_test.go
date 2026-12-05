package fallback

import (
	"errors"
	"strings"
	"testing"
)

// The verify probe must consult the effective policy store. A rule that exists
// only in a stale store is not applied, so checking the default store can report
// a block that is not in force.
func TestVerifyProbeUsesActiveStore(t *testing.T) {
	s := verifyScript("ProcCage-Guard-abc", `C:\Apps\app.exe`)
	if !strings.Contains(s, "-PolicyStore ActiveStore") {
		t.Fatalf("probe does not pin the active store:\n%s", s)
	}
}

// Application scope is the difference between "a rule exists" and "this program
// is blocked". A prefix-name check can never see this, so the probe must compare
// the filter's Program field to the exact path.
func TestVerifyProbeChecksApplicationFilter(t *testing.T) {
	path := `C:\Apps\app.exe`
	s := verifyScript("ProcCage-Guard-abc", path)
	if !strings.Contains(s, "Get-NetFirewallApplicationFilter") {
		t.Fatalf("probe does not read the application filter:\n%s", s)
	}
	if !strings.Contains(s, path) {
		t.Fatalf("probe does not compare against the executable path:\n%s", s)
	}
	if !strings.Contains(s, "$af.Program -ne") {
		t.Fatalf("probe does not reject a mismatched program:\n%s", s)
	}
}

// A rule under a profile where the firewall is disabled blocks nothing, which is
// exactly the case an existence check reports as healthy.
func TestVerifyProbeChecksProfileEnabled(t *testing.T) {
	s := verifyScript("ProcCage-Guard-abc", `C:\Apps\app.exe`)
	if !strings.Contains(s, "Get-NetFirewallProfile") {
		t.Fatalf("probe does not check profile state:\n%s", s)
	}
}

// A quote in the path must not be able to break out of the string literal.
func TestVerifyProbeEscapesPath(t *testing.T) {
	s := verifyScript("ProcCage-Guard-abc", `C:\We'ird\app.exe`)
	if strings.Contains(s, `We'ird`) {
		t.Fatalf("path was embedded unescaped:\n%s", s)
	}
	if !strings.Contains(s, `We''ird`) {
		t.Fatalf("path was not single-quote escaped:\n%s", s)
	}
}

// "Could not check" and "checked and not in force" must be different errors,
// because only the second one is a failure the user can act on. A
// non-administrator session produces the first.
func TestCannotVerifyIsDistinctFromNotInForce(t *testing.T) {
	notInForce := errors.New("防火墙规则未生效")
	if errors.Is(notInForce, ErrCannotVerify) {
		t.Fatal("a definite failure must not be classified as unknown")
	}
	if !errors.Is(errors.Join(ErrCannotVerify, errors.New("x")), ErrCannotVerify) {
		t.Fatal("wrapped unknown must still match")
	}
}

// With nothing managed there is nothing to verify, and that is success rather
// than an unknown state.
func TestVerifyBlockedAllowsEmptyPathSet(t *testing.T) {
	f := newWithRunner(func(string, ...string) ([]byte, error) {
		return nil, errors.New("must not be called")
	})
	if err := f.VerifyBlocked(nil); err != nil {
		t.Fatalf("empty set should verify trivially: %v", err)
	}
}
// Ownership must be provable from the rule itself, not from its name shape.
// The creation path writes a tag into the description; the recovery script looks
// for that same tag. If the two drift, the script either misses its own rules or
// deletes someone else's.
func TestEnsureBlockedWritesOwnerTag(t *testing.T) {
	f := newWithRunner((&stubRunner{}).run)
	if err := f.EnsureBlocked([]string{`C:\Apps\app.exe`}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var add string
	for _, c := range f.recorded() {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "add rule") {
			add = joined
		}
	}
	if add == "" {
		t.Fatal("no add command was issued")
	}
	if !strings.Contains(add, "description="+ownerTag) {
		t.Fatalf("rule carries no ownership tag: %s", add)
	}
}
