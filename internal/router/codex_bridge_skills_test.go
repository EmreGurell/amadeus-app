package router

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/skills"
)

func writeRouterSkill(t *testing.T, elems ...string) string {
	t.Helper()
	path := filepath.Join(append(elems, "SKILL.md")...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: x\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The bridge's --ignore-user-config drops the profile that disables an agent's
// unassigned skills, so the same list has to reach the turn's argv - and, as in
// the profile, without the skills the agent was assigned (N58).
func TestRouteStreamCodexBridgeDisablesUnassignedSkillsPerCandidate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := t.TempDir()
	personal := writeRouterSkill(t, home, ".agents", "skills", "personal")
	theirs := writeRouterSkill(t, base, "codex-1", "skills", "theirs")

	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "evidence", Name: "Evidence Research", Description: "Use for cited research.",
		Type: "prompt", Source: "authored", Content: "Check primary sources.",
	}); err != nil {
		t.Fatal(err)
	}
	skillsBase := t.TempDir()
	skill, _ := skillTable.Resolve("evidence")
	if _, err := skills.Materialize(context.Background(), skill, skillsBase); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "researcher", Name: "Researcher", Brand: "codex", SkillIDs: []string{"evidence"}}); err != nil {
		t.Fatal(err)
	}
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-1", Brand: "codex", Command: "codex", ConfigEnv: "CODEX_HOME", Active: true}); err != nil {
		t.Fatal(err)
	}
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["codex-1"] = []StreamEvent{{Type: "done"}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(roster),
		WithSkills(skillTable, skillsBase), WithAccountsConfigBaseDir(base))

	route := func(req StreamRequest) []string {
		t.Helper()
		req.Prompt, req.ApprovalBridge, req.BridgeArgs = "hi", true, []string{"--ignore-user-config"}
		if err := r.RouteStream(context.Background(), req, func(StreamEvent) {}); err != nil {
			t.Fatalf("RouteStream: %v", err)
		}
		return exec.lastArgs
	}
	config := func(paths ...string) []string {
		var rules []string
		for _, path := range paths {
			rules = append(rules, `{path="`+path+`",enabled=false}`)
		}
		return []string{"--ignore-user-config", "-c", "skills.config=[" + strings.Join(rules, ",") + "]"}
	}

	if got, want := route(StreamRequest{AgentID: "researcher"}), config(theirs, personal); !equalSlices(got, want) {
		t.Fatalf("agent turn args = %v, want %v", got, want)
	}
	// A brand chat has no agent: the skill just provisioned for another one is
	// as unassigned there as the rest.
	assigned := filepath.Join(base, "codex-1", "skills", "evidence-research", "SKILL.md")
	if _, err := os.Stat(assigned); err != nil {
		t.Fatalf("assigned skill was not provisioned: %v", err)
	}
	if got, want := route(StreamRequest{Brand: "codex"}), config(assigned, theirs, personal); !equalSlices(got, want) {
		t.Fatalf("brand turn args = %v, want %v", got, want)
	}
	// Args prepared by the chat path keep the list too.
	got := route(StreamRequest{Brand: "codex", PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
		return PreparedStream{Args: append([]string{"prepared"}, c.Args...), OnEvent: c.OnEvent}, nil
	}})
	if want := append([]string{"prepared"}, config(assigned, theirs, personal)...); !equalSlices(got, want) {
		t.Fatalf("prepared turn args = %v, want %v", got, want)
	}

	// Without the bridge the profile does this; its argv gains nothing.
	if err := r.RouteStream(context.Background(), StreamRequest{AgentID: "researcher", Prompt: "hi"}, func(StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"--profile", "researcher"}; !equalSlices(exec.lastArgs, want) {
		t.Fatalf("unbridged args = %v, want %v", exec.lastArgs, want)
	}
}

// An agent's own CODEX_HOME does not hide the account's: a branch of an older
// session runs there.
func TestCodexBridgeSkillArgsListsAgentAndAccountHome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base, agentHome := t.TempDir(), t.TempDir()
	assigned := writeRouterSkill(t, agentHome, "skills", "mine")
	inAgent := writeRouterSkill(t, agentHome, "skills", "theirs")
	inAccount := writeRouterSkill(t, base, "codex-1", "skills", "old")
	// The account's own skill of the same name is not the provisioned one.
	namesake := writeRouterSkill(t, base, "codex-1", "skills", "mine")
	r := New(accounts.New(), newFakeStreamExecutor(), receipt.NewWriter(t.TempDir()), WithAccountsConfigBaseDir(base))
	args, err := r.codexBridgeSkillArgs(accounts.Account{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME"},
		codexProvision{home: agentHome, allowed: skills.CodexAllowed{SkillNames: []string{"mine"}}})
	if err != nil || len(args) != 2 {
		t.Fatalf("args = %v, err = %v", args, err)
	}
	if !strings.Contains(args[1], inAgent) || !strings.Contains(args[1], inAccount) || !strings.Contains(args[1], namesake) || strings.Contains(args[1], assigned) {
		t.Fatalf("skills.config = %s, want both homes' unassigned skills and not the assigned one", args[1])
	}
}

// An account whose CLI gets no CODEX_HOME runs on the user's own ~/.codex.
func TestCodexBridgeSkillArgsDefaultHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeRouterSkill(t, home, ".codex", "skills", "theirs")
	r := New(accounts.New(), newFakeStreamExecutor(), receipt.NewWriter(t.TempDir()))
	args, err := r.codexBridgeSkillArgs(accounts.Account{ID: "codex-1", Brand: "codex"}, codexProvision{})
	if err != nil || len(args) != 2 || !strings.Contains(args[1], path) {
		t.Fatalf("args = %v, err = %v; want %s disabled", args, err, path)
	}
}

// A candidate whose skills cannot be listed is skipped, never run with them on.
func TestRouteStreamCodexBridgeSkipsCandidateWithoutSkillList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	var logs bytes.Buffer
	previousLogOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousLogOutput) })
	// Not a directory: listing fails on every platform and for root too.
	if err := os.MkdirAll(filepath.Join(base, "codex-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "codex-1", "skills"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-1", Brand: "codex", Command: "codex", ConfigEnv: "CODEX_HOME", Active: true}); err != nil {
		t.Fatal(err)
	}
	exec := newFakeStreamExecutor()
	cleaned := 0
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAccountsConfigBaseDir(base))
	err := r.RouteStream(context.Background(), StreamRequest{
		Brand: "codex", Prompt: "hi", ApprovalBridge: true, BridgeArgs: []string{"--ignore-user-config"},
		PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
			return PreparedStream{Args: c.Args, OnEvent: c.OnEvent, Cleanup: func() { cleaned++ }}, nil
		},
	}, func(StreamEvent) {})
	if !errors.Is(err, ErrNoAvailableAccount) || len(exec.calls) != 0 || cleaned != 1 {
		t.Fatalf("err = %v, calls = %v, cleaned = %d; want the candidate skipped before any CLI and cleaned up", err, exec.calls, cleaned)
	}
	if !strings.Contains(logs.String(), "scan account skills") || strings.Contains(logs.String(), base) || strings.Contains(err.Error(), base) {
		t.Fatalf("log = %q, err = %v; want the kind of root and no path", logs.String(), err)
	}
}

// Resolving the account's directory names it in its own error; the bridge's
// does not.
func TestCodexBridgeSkillArgsUnresolvableAccountHomeNamesNoPath(t *testing.T) {
	base, legacy := t.TempDir(), filepath.Join(t.TempDir(), "gone")
	r := New(accounts.New(), newFakeStreamExecutor(), receipt.NewWriter(t.TempDir()), WithAccountsConfigBaseDir(base))
	_, err := r.codexBridgeSkillArgs(accounts.Account{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME", ConfigPath: legacy}, codexProvision{})
	if !errors.Is(err, skills.ErrCodexProfile) || strings.Contains(err.Error(), base) || strings.Contains(err.Error(), legacy) {
		t.Fatalf("err = %v, want ErrCodexProfile without a path", err)
	}
}

// A plugin skill is installed and allowed in the profile, but a bridged turn
// gets no plugin record for it: httpapi's codexBridgeIsolationArgs says why.
func TestRouteStreamCodexBridgeAddsNoRecordForAssignedPluginSkill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	script := `#!/bin/sh
case "$2 $3" in
"marketplace add") echo '{"marketplaceName":"market"}' ;;
"list "*) echo '{"installed":[],"available":[{"pluginId":"tool@market"}]}' ;;
"add "*) printf '[plugins."tool@market"]\nenabled = true\n\n[plugins."other@market"]\nenabled = true\n' > "$CODEX_HOME/config.toml"; echo '{}' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := t.TempDir()
	home := filepath.Join(base, "codex-1")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{ID: "tool", Name: "Tool", Type: "prompt", RepoURL: "https://example.invalid/tool"}); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "builder", Name: "Builder", Brand: "codex", SkillIDs: []string{"tool"}}); err != nil {
		t.Fatal(err)
	}
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-1", Brand: "codex", Command: "codex", ConfigEnv: "CODEX_HOME", Active: true}); err != nil {
		t.Fatal(err)
	}
	exec := newFakeStreamExecutor()
	exec.eventsByAccount["codex-1"] = []StreamEvent{{Type: "done"}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(roster),
		WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(base))

	req := StreamRequest{AgentID: "builder", Prompt: "hi", ApprovalBridge: true, BridgeArgs: []string{"--ignore-user-config"}}
	if err := r.RouteStream(context.Background(), req, func(StreamEvent) {}); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}
	if want := []string{"--ignore-user-config"}; !equalSlices(exec.lastArgs, want) {
		t.Fatalf("bridged args = %v, want %v", exec.lastArgs, want)
	}
	profile, err := os.ReadFile(filepath.Join(home, "builder.config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "[plugins.\"other@market\"]\nenabled = false\n\n"; string(profile) != want {
		t.Fatalf("profile = %q, want the assigned plugin on and the other off: %q", profile, want)
	}
}
