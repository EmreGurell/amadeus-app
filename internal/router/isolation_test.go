package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/skills"
)

// claudeIsolation is the arg prefix every agent-resolved claude turn carries
// (isolationArgs). Tests that assert a claude agent's full arg list build
// their expectation on top of it instead of restating the flags.
func claudeIsolation() []string {
	return append(append([]string(nil), claudeIsolationArgs...), "--settings", `{"disableAllHooks":true,"enabledPlugins":{}}`)
}

// TestWithIsolationOnlyForClaudeAgents pins the gates: the flags need an
// Amadeus agent to be the authority for, and each brand gets its own
// spelling - claude the strict flags, codex its per-agent --profile (3a-2),
// ollama nothing.
func TestWithIsolationOnlyForClaudeAgents(t *testing.T) {
	agent := &agents.Agent{ID: "hera", Brand: "claude"}
	if got := withIsolation("claude", agent, []string{"--x"}); !equalSlices(got, append([]string{"--x"}, claudeIsolation()...)) {
		t.Fatalf("withIsolation(claude, agent) = %v", got)
	}
	if got := withIsolation("claude", nil, []string{"--x"}); !equalSlices(got, []string{"--x"}) {
		t.Fatalf("withIsolation(claude, no agent) = %v, want args untouched", got)
	}
	if got := withIsolation("codex", agent, []string{"--x"}); !equalSlices(got, []string{"--x", "--profile", "hera"}) {
		t.Fatalf("withIsolation(codex, agent) = %v, want --profile <agent id> last", got)
	}
	dotted := &agents.Agent{ID: "qa.agent", Brand: "codex"}
	if got := withIsolation("codex", dotted, nil); len(got) != 2 || got[1] != skills.CodexProfileName("qa.agent") || got[1] == "qa.agent" {
		t.Fatalf("withIsolation(codex, non-slug id) = %v, want the encoded profile name", got)
	}
	if got := withIsolation("codex", nil, []string{"--x"}); !equalSlices(got, []string{"--x"}) {
		t.Fatalf("withIsolation(codex, no agent) = %v, want args untouched", got)
	}
	for _, brand := range []string{"ollama", "", "any"} {
		if got := withIsolation(brand, agent, []string{"--x"}); !equalSlices(got, []string{"--x"}) {
			t.Fatalf("withIsolation(%q, agent) = %v, want args untouched", brand, got)
		}
	}
}

// TestIsolationArgsComeLastAndWin is the second codex-review finding
// (gpt-5.6-sol, 2026-09-16): with the flags in front, a caller's
// `args: ["--setting-sources","user"]` on POST /v1/route landed after them
// and, claude taking the last occurrence, reopened user scope. Appending
// them last closes that for req.Args and for an agent's ExtraArgs alike.
func TestIsolationArgsComeLastAndWin(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "open", Name: "Open", Brand: "claude", ExtraArgs: []string{"--setting-sources", "user,project"}}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"claude-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	if _, err := r.Route(context.Background(), Request{AgentID: "open", Prompt: "hi", Args: []string{"--setting-sources", "user"}}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	want := append([]string{"--setting-sources", "user,project", "--setting-sources", "user"}, claudeIsolation()...)
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], want) {
		t.Fatalf("args = %v, want %v (isolation strictly last)", exec.argCalls, want)
	}
}

// TestBrandOnlyRequestGetsNoIsolation: without an agent there is no Amadeus
// definition to enforce, so a raw brand request's args pass through as given.
func TestBrandOnlyRequestGetsNoIsolation(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{"claude-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))

	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi", Args: []string{"--verbose"}}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], []string{"--verbose"}) {
		t.Fatalf("args = %v, want [--verbose]", exec.argCalls)
	}
}

// Amadeus#27 1a: automatic failover no longer crosses providers - a codex
// agent whose only account is rate-limited must get ErrNoAvailableAccount,
// never fall onto a claude account through the (now-removed) general
// fallback tier. Supersedes the old TestCrossBrandFallbackOntoClaudeIsIsolated,
// whose entire scenario (a codex agent landing on claude) is no longer
// reachable.
func TestAgentFailoverNeverCrossesBrands(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"codex-1":  {Stderr: "rate limit", ExitCode: 1},
		"claude-1": {Stdout: "must not run", ExitCode: 0},
	}}
	// Amadeus#27 1b review finding: shrunk so the ctx window below
	// comfortably covers several full wait-then-retry passes, not just one
	// - see router_test.go's TestRouteNeverCrossesBrandsWhenBrandExhausted
	// for the identical note.
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table), withTestCodexHome(t),
		WithCooldown(2*time.Millisecond), WithAccountWaitPollInterval(2*time.Millisecond))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := r.Route(ctx, Request{AgentID: "crook", Prompt: "hi", WaitForAccount: true})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded (codex-1 exhausted, claude-1 must never be tried)", err)
	}
	if len(exec.calls) < 2 {
		t.Fatalf("calls = %v, want several passes to prove this across a real wait-retry cycle", exec.calls)
	}
	for _, id := range exec.calls {
		if id != "codex-1" {
			t.Fatalf("calls = %v, claude-1 must never be attempted, in any pass", exec.calls)
		}
	}
}

// Isolation args must still apply correctly across a same-brand,
// multi-account failover (the one kind that still exists after 1a) -
// supersedes the old TestFailoverNeverSeesIsolationArgs, whose own
// scenario (claude exhausted onto codex) is no longer reachable.
func TestIsolationAppliesAcrossSameBrandFailover(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "hera", Name: "Hera", Brand: "claude"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table))

	resp, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-2" {
		t.Fatalf("AccountID = %q, want claude-2", resp.AccountID)
	}
	if len(exec.argCalls) != 2 || !equalSlices(exec.argCalls[0], claudeIsolation()) || !equalSlices(exec.argCalls[1], claudeIsolation()) {
		t.Fatalf("args = %v, want claude isolation on both attempts", exec.argCalls)
	}
}

// TestStripClaudeIsolationArgs covers the helper httpapi's chat allowlist
// uses: exact sequence removed, anything else (including a caller's own
// --setting-sources) left alone.
func TestStripClaudeIsolationArgs(t *testing.T) {
	got := StripClaudeIsolationArgs(append([]string{"--model", "opus"}, claudeIsolation()...))
	if !equalSlices(got, []string{"--model", "opus"}) {
		t.Fatalf("strip = %v", got)
	}
	got = StripClaudeIsolationArgs([]string{"--setting-sources", "user"})
	if !equalSlices(got, []string{"--setting-sources", "user"}) {
		t.Fatalf("strip must leave a caller's own value: %v", got)
	}
	if got := StripClaudeIsolationArgs(nil); got != nil {
		t.Fatalf("strip(nil) = %v", got)
	}
}

// Amadeus#27 1a: TestCrossBrandFallbackRefusedForAgentWithSkills and
// TestCrossBrandFallbackAllowedWhenOnlyStaleSkillIDs (the "does a codex
// agent's skills block/allow its cross-brand fallback to claude" pair)
// were removed here - same-provider-only failover means a codex agent can
// never reach a claude candidate in the first place any more, skills or
// not, so crossBrandKeepsSkills (the function they tested) was deleted as
// dead code along with them.

// The isolation's settings and the caller's are one document, and the last
// --settings: the CLI takes only the last one (H8.2-0).
func TestIsolationSettingsMergeWithTheCallers(t *testing.T) {
	agent := &agents.Agent{ID: "hera", Brand: "claude"}
	got := withIsolation("claude", agent, []string{"--settings", `{"fastMode":true,"disableAllHooks":false}`, "--x", "--settings=/a/file.json"})
	want := append([]string{"--x", "--settings=/a/file.json"}, claudeIsolationArgs...)
	want = append(want, "--settings", `{"disableAllHooks":true,"enabledPlugins":{},"fastMode":true}`)
	if !equalSlices(got, want) {
		t.Fatalf("withIsolation = %q, want %q", got, want)
	}
	// The chat's allowlist gets the caller's own settings back, and nothing of
	// the isolation.
	if back := StripClaudeIsolationArgs(got); !equalSlices(back, []string{"--x", "--settings=/a/file.json", "--settings", `{"fastMode":true}`}) {
		t.Fatalf("StripClaudeIsolationArgs = %q", back)
	}
	if back := StripClaudeIsolationArgs(withIsolation("claude", agent, []string{"--x"})); !equalSlices(back, []string{"--x"}) {
		t.Fatalf("StripClaudeIsolationArgs = %q, want only --x", back)
	}
}

// Repeated, inline and broken --settings: JSON objects merge (the later one
// winning), anything else stays in place before the isolation's own.
func TestIsolationSettingsEdgeCases(t *testing.T) {
	agent := &agents.Agent{ID: "hera", Brand: "claude"}
	got := withIsolation("claude", agent, []string{
		"--settings", `{"fastMode":false,"a":1}`, `--settings={"fastMode":true}`, "--settings", `{broken`, "--settings"})
	want := append([]string{"--settings", `{broken`, "--settings"}, claudeIsolationArgs...)
	want = append(want, "--settings", `{"a":1,"disableAllHooks":true,"enabledPlugins":{},"fastMode":true}`)
	if !equalSlices(got, want) {
		t.Fatalf("withIsolation = %q, want %q", got, want)
	}
}
