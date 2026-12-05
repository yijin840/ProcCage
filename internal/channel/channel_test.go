package channel

import "testing"

func TestDecideReportsClashDownFirst(t *testing.T) {
	// Even with an entry that answers, no Clash means the cause is Clash.
	d := Decide(Facts{ClashRunning: false, EntryAlive: true, GroupFound: true})
	if d.State != StateClashDown {
		t.Fatalf("want clash_down, got %s", d.State)
	}
	if d.Ready || d.NeedsScript {
		t.Fatalf("clash_down must not be ready or ask for the script: %+v", d)
	}
}

func TestDecideNoEntryNeedsScript(t *testing.T) {
	d := Decide(Facts{ClashRunning: true, EntryAlive: false})
	if d.State != StateNoEntry {
		t.Fatalf("want no_entry, got %s", d.State)
	}
	if !d.NeedsScript {
		t.Fatal("a missing dedicated entry is the one case that needs the script")
	}
}

// This is the case the old UI got wrong: entry and group are fine, only the
// node is unselected. The extension script is already installed, so offering
// to copy it again would send the user in a circle.
func TestDecideNoNodeDoesNotAskForScript(t *testing.T) {
	d := Decide(Facts{
		ClashRunning:    true,
		EntryAlive:      true,
		GroupFound:      true,
		GroupIsSelector: true,
		GroupMembers:    12,
		GroupCurrent:    "",
	})
	if d.State != StateNoNode {
		t.Fatalf("want no_node, got %s", d.State)
	}
	if d.NeedsScript {
		t.Fatal("no_node must not ask the user to install the script again")
	}
}

func TestDecideConfigErrors(t *testing.T) {
	cases := []struct {
		name  string
		facts Facts
	}{
		{"group missing", Facts{ClashRunning: true, EntryAlive: true, GroupFound: false}},
		{"not a selector", Facts{ClashRunning: true, EntryAlive: true, GroupFound: true, GroupIsSelector: false, GroupMembers: 3}},
		{"empty group", Facts{ClashRunning: true, EntryAlive: true, GroupFound: true, GroupIsSelector: true, GroupMembers: 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Decide(c.facts)
			if d.State != StateConfigError {
				t.Fatalf("want config_error, got %s", d.State)
			}
			if d.Ready {
				t.Fatal("a config error must never be ready")
			}
		})
	}
}

func TestDecideVerifyFailedIsNotReady(t *testing.T) {
	d := Decide(Facts{
		ClashRunning:    true,
		EntryAlive:      true,
		GroupFound:      true,
		GroupIsSelector: true,
		GroupMembers:    5,
		GroupCurrent:    "node-a",
		VerifyErr:       "connection refused",
	})
	if d.State != StateVerifyFailed {
		t.Fatalf("want verify_failed, got %s", d.State)
	}
	if d.Ready {
		t.Fatal("a failed verification must not be treated as ready")
	}
}

func TestDecideReady(t *testing.T) {
	d := Decide(Facts{
		ClashRunning:    true,
		EntryAlive:      true,
		GroupFound:      true,
		GroupIsSelector: true,
		GroupMembers:    5,
		GroupCurrent:    "node-a",
	})
	if d.State != StateReady || !d.Ready {
		t.Fatalf("want ready, got %+v", d)
	}
	if d.NeedsScript {
		t.Fatal("a ready channel must not ask for the script")
	}
}

func TestConflictDescribe(t *testing.T) {
	if (Conflict{}).Any() {
		t.Fatal("no conflict expected")
	}
	if got := (Conflict{TUN: true}).Describe(); got == "" {
		t.Fatal("TUN conflict must be described")
	}
	if got := (Conflict{TUN: true, SystemProxy: true}).Describe(); got == "" {
		t.Fatal("combined conflict must be described")
	}
	if (Conflict{SystemProxy: true}).Any() != true {
		t.Fatal("system proxy alone is a conflict")
	}
}