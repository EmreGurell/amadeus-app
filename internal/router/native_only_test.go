package router

import (
	"context"
	"errors"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// nativeOnlyPool is testPool plus accounts without a CLI (H3.1b).
func nativeOnlyPool(t *testing.T) *accounts.Table {
	t.Helper()
	pool := testPool(t)
	for _, a := range []accounts.Account{
		{ID: "or-1", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k.txt", Active: true},
		{ID: "lm-1", Brand: "lmstudio", Local: true, Command: "lmstudio", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}

// A target without a CLI is refused in words, whichever way it is named, and
// nothing runs - not even another account that could have.
func TestNativeOnlyTargetsAreRefused(t *testing.T) {
	roster := agents.New()
	for _, a := range []agents.Agent{
		{ID: "or-agent", Name: "a", Brand: "openrouter", Engine: agents.EngineCLI},
		{ID: "pinned", Name: "p", Brand: "claude", AccountID: "or-1"},
	} {
		if err := roster.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	exec := newFakeStreamExecutor()
	r := New(nativeOnlyPool(t), exec, receipt.NewWriter(t.TempDir()), WithAgents(roster))
	for name, req := range map[string]Request{
		"brand":         {Brand: "openrouter"},
		"brand, case":   {Brand: "OpenRouter"},
		"brand + model": {Brand: "deepseek", Model: "deepseek-flash"},
		"account":       {Brand: "openrouter", AccountID: "or-1"},
		"local account": {Brand: "lmstudio", AccountID: "lm-1"},
		"wrong brand":   {Brand: "claude", AccountID: "or-1"},
		"agent brand":   {AgentID: "or-agent"},
		"agent pin":     {AgentID: "pinned"},
	} {
		req.Prompt = "selam"
		check := func(how string, err error) {
			if !errors.Is(err, ErrNativeOnly) || !strings.Contains(err.Error(), "yalnız native motorda") {
				t.Errorf("%s %s: err = %v", name, how, err)
			}
		}
		_, err := r.Route(context.Background(), req)
		check("Route", err)
		check("RouteStream", r.RouteStream(context.Background(), StreamRequest{
			Brand: req.Brand, AgentID: req.AgentID, AccountID: req.AccountID, Model: req.Model, Prompt: req.Prompt,
		}, func(StreamEvent) {}))
		_, err = r.ResolveCandidate(req)
		check("ResolveCandidate", err)
		if req.AgentID == "" { // a tool-free call has no agent
			_, err = r.RouteToolless(context.Background(), req, "sys")
			check("RouteToolless", err)
		}
	}
	if len(exec.calls) != 0 {
		t.Fatalf("executor ran %v", exec.calls)
	}
}

// An unnamed tier never reaches such an account: any brand, and an agent's
// local fallback.
func TestNativeOnlyAccountsAreNoFallback(t *testing.T) {
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "lf", Name: "l", Brand: "claude", AllowLocalFallback: true}); err != nil {
		t.Fatal(err)
	}
	exec := newFakeStreamExecutor()
	for _, id := range []string{"claude-1", "claude-2", "codex-1"} {
		exec.byAccount[id] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
	}
	r := New(nativeOnlyPool(t), exec, receipt.NewWriter(t.TempDir()), WithAgents(roster))
	for _, req := range []Request{{Brand: "any", Prompt: "x"}, {AgentID: "lf", Prompt: "x"}} {
		exec.calls = nil
		if _, err := r.Route(context.Background(), req); !errors.Is(err, ErrNoAvailableAccount) && err == nil {
			t.Errorf("%+v: err = %v", req, err)
		}
		for _, id := range exec.calls {
			if id == "or-1" || id == "lm-1" {
				t.Errorf("%+v ran %s", req, id)
			}
		}
	}
	// An inactive pin is ignored, as it always was.
	pool := nativeOnlyPool(t)
	if err := pool.Update("or-1", accounts.Account{Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k.txt"}); err != nil {
		t.Fatal(err)
	}
	pinned := agents.New()
	if err := pinned.Add(agents.Agent{ID: "p", Name: "p", Brand: "claude", AccountID: "or-1"}); err != nil {
		t.Fatal(err)
	}
	ok := newFakeStreamExecutor()
	if resp, err := New(pool, ok, receipt.NewWriter(t.TempDir()), WithAgents(pinned)).Route(context.Background(), Request{AgentID: "p", Prompt: "x"}); err != nil || resp.AccountID != "claude-1" {
		t.Fatalf("%+v, %v", resp, err)
	}
}
