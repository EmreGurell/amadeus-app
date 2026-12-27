package agents

import (
	"strings"
	"testing"
)

// Per-message skill instructions are no longer part of the identity (H2.2c:
// they travel in the user message); the project block is instructions, then
// the source index, and nothing else.
func TestProjectRuntimeContextIsInstructionsThenSourcesAndEmptyWhenUnset(t *testing.T) {
	profile := UserProfile{
		ProjectName: "Research", ProjectInstructions: "Project rules.",
		ProjectSourceIndex: "Project sources.",
	}
	got := profile.projectRuntimeContext()
	want := "Project instructions (from the Amadeus project \"Research\"):\nProject rules.\n\nProject sources."
	if got != want {
		t.Fatalf("project context = %q, want %q", got, want)
	}
	if got := (UserProfile{ProjectSourceIndex: "Project sources."}).projectRuntimeContext(); got != "Project sources." {
		t.Fatalf("sources-only project context = %q", got)
	}
	if got := (UserProfile{}).projectRuntimeContext(); got != "" {
		t.Fatalf("empty project context changed runtime output: %q", got)
	}
	if strings.Contains(ComposeIdentity(Agent{}, profile), "Skill") {
		t.Fatal("identity carries skill text")
	}
}
