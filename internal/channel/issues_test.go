package channel

import "testing"

// Both a conflict and a missing entry can hold at the same time. The list must
// name both, conflict first, so the headline and the body cannot disagree.
func TestIssuesReportConflictBeforeMissingEntry(t *testing.T) {
	c := Conflict{TUN: true}
	dec := Decide(Facts{ClashRunning: true, EntryAlive: false})

	issues := Issues(c, dec)
	if len(issues) != 2 {
		t.Fatalf("expected both issues, got %d: %+v", len(issues), issues)
	}
	if issues[0].Kind != IssueConflict {
		t.Fatalf("conflict must rank first, got %s", issues[0].Kind)
	}
	if issues[1].Kind != IssueNoEntry {
		t.Fatalf("missing entry must still be reported, got %s", issues[1].Kind)
	}
	// The headline names the conflict, and the entry issue is not lost.
	if issues[0].Title == issues[1].Title {
		t.Fatal("issues collapsed into one identical line")
	}
}

// With no conflict the list is just the channel state, so the headline matches
// the single real cause.
func TestIssuesSingleCause(t *testing.T) {
	dec := Decide(Facts{ClashRunning: true})
	issues := Issues(Conflict{}, dec)
	if len(issues) != 1 || issues[0].Kind != IssueNoEntry {
		t.Fatalf("unexpected issues: %+v", issues)
	}
	if !issues[0].NeedsScript {
		t.Fatal("a missing entry is the one case that needs the script")
	}
}

// Selecting a node is not a script problem: the guidance must not appear.
func TestIssuesNoNodeDoesNotNeedScript(t *testing.T) {
	dec := Decide(Facts{
		ClashRunning: true, EntryAlive: true, GroupFound: true,
		GroupIsSelector: true, GroupMembers: 4,
	})
	issues := Issues(Conflict{}, dec)
	if len(issues) != 1 || issues[0].Kind != IssueNoNode {
		t.Fatalf("unexpected issues: %+v", issues)
	}
	if issues[0].NeedsScript {
		t.Fatal("no_node must not ask for the script again")
	}
}

// A healthy channel produces no issues at all.
func TestIssuesEmptyWhenReady(t *testing.T) {
	dec := Decide(Facts{
		ClashRunning: true, EntryAlive: true, GroupFound: true,
		GroupIsSelector: true, GroupMembers: 4, GroupCurrent: "n",
	})
	if issues := Issues(Conflict{}, dec); len(issues) != 0 {
		t.Fatalf("ready channel reported issues: %+v", issues)
	}
}

// A conflict alone, with a working channel, must still be reported: the channel
// being fine does not make the environment safe.
func TestIssuesConflictOnly(t *testing.T) {
	dec := Decide(Facts{
		ClashRunning: true, EntryAlive: true, GroupFound: true,
		GroupIsSelector: true, GroupMembers: 4, GroupCurrent: "n",
	})
	issues := Issues(Conflict{SystemProxy: true}, dec)
	if len(issues) != 1 || issues[0].Kind != IssueConflict {
		t.Fatalf("unexpected issues: %+v", issues)
	}
	if issues[0].Detail == "" {
		t.Fatal("conflict issue needs an explanation")
	}
}