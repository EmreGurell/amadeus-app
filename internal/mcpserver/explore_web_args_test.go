package mcpserver

import (
	"reflect"
	"slices"
	"testing"
)

// H3.5a: the Claude CLI arguments of an Explore internet search worker. The CLI's
// own WebSearch is the one built-in tool it gets; everything else of the CLI
// stays off, and the CLI's WebSearch runs outside Amadeus's approval gate (see
// tools.ExploreCLIWebSearch).

// flagValues splits an argv into its flags and the values after each flag.
func flagValues(args []string) map[string][]string {
	out := map[string][]string{}
	var flag string
	for _, a := range args {
		if len(a) > 2 && a[:2] == "--" {
			flag = a
			if _, ok := out[flag]; !ok {
				out[flag] = nil
			}
			continue
		}
		out[flag] = append(out[flag], a)
	}
	return out
}

func TestClaudeArgsExploreWebExact(t *testing.T) {
	args := ClaudeArgsExploreWeb("/tmp/cfg.json", []string{"WebFetch", "ReturnResult"})
	got := flagValues(args)

	wantFlags := []string{"--allowedTools", "--disallowedTools", "--mcp-config", "--no-session-persistence", "--strict-mcp-config", "--tools"}
	var flags []string
	for f := range got {
		flags = append(flags, f)
	}
	slices.Sort(flags)
	if !reflect.DeepEqual(flags, wantFlags) {
		t.Fatalf("bayraklar %v, beklenen %v", flags, wantFlags)
	}
	if !reflect.DeepEqual(got["--mcp-config"], []string{"/tmp/cfg.json"}) || len(got["--strict-mcp-config"]) != 0 {
		t.Fatalf("mcp ayarı: %v", args)
	}
	if !reflect.DeepEqual(got["--tools"], []string{"WebSearch"}) {
		t.Fatalf("--tools %q: yalnız WebSearch olmalı", got["--tools"])
	}
	if !reflect.DeepEqual(got["--allowedTools"], []string{"WebSearch", "mcp__amadeus__WebFetch", "mcp__amadeus__ReturnResult"}) {
		t.Fatalf("--allowedTools %q", got["--allowedTools"])
	}
	denied := got["--disallowedTools"]
	if slices.Contains(denied, "WebSearch") {
		t.Fatal("ret listesi WebSearch'i kapatıyor")
	}
	// The rest of the CLI's tools stay denied, the CLI's own WebFetch, Read and Bash first.
	for _, must := range []string{"WebFetch", "Read", "Write", "Edit", "Bash", "Glob", "Grep", "Task", "Skill", "Workflow", "SendMessage"} {
		if !slices.Contains(denied, must) {
			t.Fatalf("ret listesinde %s yok", must)
		}
	}
	// It is the bridge's deny-list minus WebSearch, nothing else removed.
	var want []string
	for _, n := range builtinTools {
		if n != "WebSearch" {
			want = append(want, n)
		}
	}
	if !reflect.DeepEqual(denied, want) {
		t.Fatalf("ret listesi köprününkinden WebSearch dışında ayrıldı:\n%v\n%v", denied, want)
	}
	if slices.Contains(args, "--add-dir") {
		t.Fatal("--add-dir var")
	}
}

func TestClaudeArgsExploreWebLeavesTheBridgeBuilderAlone(t *testing.T) {
	// The normal bridge turn still switches every built-in tool off and denies WebSearch.
	got := flagValues(ClaudeArgs("/tmp/cfg.json", []string{"Read"}))
	if !reflect.DeepEqual(got["--tools"], []string{""}) {
		t.Fatalf("--tools %q", got["--tools"])
	}
	if !slices.Contains(got["--disallowedTools"], "WebSearch") {
		t.Fatal("normal köprü WebSearch'i kapatmıyor")
	}
}
