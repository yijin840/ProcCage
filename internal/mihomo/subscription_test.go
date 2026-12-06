package mihomo

import "testing"

func TestSubscriptionIdentityIgnoresSelectionsButDetectsSourceChanges(t *testing.T) {
	base := "current: one\nitems:\n - uid: one\n   type: remote\n   url: https://example.invalid/a?secret=local\n   selected: [{name: group, now: node-a}]\n - uid: two\n   type: remote\n   url: https://example.invalid/b\n"
	changedNode := "current: one\nitems:\n - uid: one\n   type: remote\n   url: https://example.invalid/a?secret=local\n   selected: [{name: group, now: node-b}]\n - uid: two\n   type: remote\n   url: https://example.invalid/b\n"
	other := "current: two\nitems:\n - uid: two\n   type: remote\n   url: https://example.invalid/b\n"
	updatedURL := "current: one\nitems:\n - uid: one\n   type: remote\n   url: https://example.invalid/new\n"
	a, e := subscriptionID([]byte(base))
	if e != nil {
		t.Fatal(e)
	}
	b, e := subscriptionID([]byte(changedNode))
	if e != nil || a != b {
		t.Fatal("selection changed subscription identity")
	}
	c, e := subscriptionID([]byte(other))
	if e != nil || a == c {
		t.Fatal("profile change not detected")
	}
	d, e := subscriptionID([]byte(updatedURL))
	if e != nil || a == d {
		t.Fatal("subscription URL change not detected")
	}
}

func TestSubscriptionIdentityRejectsMissingCurrent(t *testing.T) {
	for _, b := range []string{"items: []", "current: one\nitems: []", "current: one\nitems: [{uid: one, type: remote}]"} {
		if _, e := subscriptionID([]byte(b)); e == nil {
			t.Fatal("invalid subscription accepted")
		}
	}
}
