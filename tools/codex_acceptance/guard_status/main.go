// Read-only guard evidence for the separate Codex observation tool.
package main

import (
	"fmt"
	"github.com/tailscale/wf"
	"os"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: guard_status <executable>")
		os.Exit(2)
	}
	app, err := wf.AppID(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "application identity unavailable")
		os.Exit(1)
	}
	s, err := wf.New(&wf.Options{Name: "ProcCage read-only acceptance observer"})
	if err != nil {
		fmt.Fprintln(os.Stderr, "WFP query unavailable")
		os.Exit(1)
	}
	defer s.Close()
	rules, err := s.Rules()
	if err != nil {
		fmt.Fprintln(os.Stderr, "WFP enumeration unavailable")
		os.Exit(1)
	}
	matched, enabledPersistentBlocks := 0, 0
	for _, r := range rules {
		if !strings.HasPrefix(r.Name, "ProcCage guard ") {
			continue
		}
		for _, m := range r.Conditions {
			if m.Field == wf.FieldALEAppID && m.Op == wf.MatchTypeEqual {
				if v, ok := m.Value.(string); ok && strings.EqualFold(v, app) {
					matched++
					if !r.Disabled && r.Persistent && r.Action == wf.ActionBlock {
						enabledPersistentBlocks++
					}
					break
				}
			}
		}
	}
	fmt.Printf("matching ProcCage block definitions: %d; enabled persistent blocks: %d; this does not establish protection\n", matched, enabledPersistentBlocks)
}
