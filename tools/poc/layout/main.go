// Command layout inspects only the structural shape of the local Verge profile.
// It prints no profile IDs, paths, URLs, node names, or credentials.
package main

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
)

func main() {
	p := filepath.Join(os.Getenv("APPDATA"), "io.github.clash-verge-rev.clash-verge-rev", "profiles.yaml")
	b, e := os.ReadFile(p)
	if e != nil {
		fmt.Println("unavailable")
		return
	}
	var x map[string]any
	if yaml.Unmarshal(b, &x) != nil {
		fmt.Println("invalid")
		return
	}
	items, _ := x["items"].([]any)
	active, _ := x["current"].(string)
	counts := map[string]int{}
	var current map[string]any
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		counts[typ]++
		if m["uid"] == active {
			current = m
		}
	}
	fmt.Println("profile_count", len(items), "types", counts, "has_current", current != nil)
	if current != nil {
		options, _ := current["option"].(map[string]any)
		for _, k := range []string{"merge", "script", "chain"} {
			v, ok := options[k]
			fmt.Println("current_option_"+k, ok && v != nil)
		}
	}
}
