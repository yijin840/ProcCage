package channel

import (
	"encoding/json"
	"testing"
)

// The frontend reads i.title / i.detail / i.needsScript. Without explicit JSON
// tags the encoder emits Go field names and every issue renders blank, which is
// a silent UI failure rather than a compile error - so the wire shape is asserted
// here instead of assumed.
func TestIssueJSONContract(t *testing.T) {
	in := Issue{Kind: IssueNoEntry, Title: "专用入口未建立", Detail: "需要启用扩展脚本", NeedsScript: true}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"kind", "title", "detail", "needsScript"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("missing JSON key %q in %s", key, b)
		}
	}
	for _, bad := range []string{"Kind", "Title", "Detail", "NeedsScript"} {
		if _, ok := raw[bad]; ok {
			t.Fatalf("Go field name %q leaked into JSON: %s", bad, b)
		}
	}

	// Round-trip: the values must survive, not just the keys.
	var back Issue
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Title != in.Title || back.Detail != in.Detail || back.Kind != in.Kind || back.NeedsScript != in.NeedsScript {
		t.Fatalf("round-trip lost data: %+v", back)
	}
}

// The list must serialise as an array of objects the frontend can iterate.
func TestIssuesSerializeAsArray(t *testing.T) {
	dec := Decide(Facts{ClashRunning: true})
	issues := Issues(Conflict{TUN: true}, dec)
	b, err := json.Marshal(issues)
	if err != nil {
		t.Fatal(err)
	}
	var arr []map[string]any
	if err := json.Unmarshal(b, &arr); err != nil {
		t.Fatalf("not an array of objects: %s", b)
	}
	if len(arr) != len(issues) {
		t.Fatalf("length mismatch: %d vs %d", len(arr), len(issues))
	}
}