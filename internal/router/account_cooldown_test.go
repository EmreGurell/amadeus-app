package router

import (
	"context"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/receipt"
)

// H3.2c: the cooldown record shared with the native main chat.

func TestMarkAccountCooldown(t *testing.T) {
	r := New(testPool(t), &fakeExecutor{}, receipt.NewWriter(t.TempDir()), WithCooldown(time.Minute))
	if _, ok := r.AccountCooldown("api-1"); ok {
		t.Fatal("cooling before any mark")
	}
	// d <= 0 is the Router's own cooldown.
	until := r.MarkAccountCooldown("api-1", 0)
	if d := time.Until(until); d <= 50*time.Second || d > time.Minute {
		t.Fatalf("default cooldown %v", d)
	}
	got, ok := r.AccountCooldown("api-1")
	if !ok || !got.Equal(until) {
		t.Fatalf("AccountCooldown = %v %v", got, ok)
	}
	// A longer one replaces it; a shorter one never cuts it short.
	long := r.MarkAccountCooldown("api-1", time.Hour)
	if short := r.MarkAccountCooldown("api-1", time.Second); !short.Equal(long) {
		t.Fatalf("a short mark shortened the cooldown: %v < %v", short, long)
	}
	// An ended cooldown is none.
	r.mu.Lock()
	r.cooldownUntil["api-1"] = time.Now().Add(-time.Second)
	r.mu.Unlock()
	if _, ok := r.AccountCooldown("api-1"); ok {
		t.Fatal("an ended cooldown still counts")
	}
}

// A native account's cooldown shows in AccountStatuses like a CLI account's,
// and changes nothing of the CLI choice: the same candidates, the same
// cooldown for the account a CLI turn rate-limits.
func TestNativeCooldownLeavesBridgeAlone(t *testing.T) {
	pool := testPool(t)
	if err := pool.Add(accounts.Account{ID: "oc-1", Brand: "openai-compat", Auth: accounts.AuthAPIKey, SecretRef: "oc.key",
		BaseURL: "http://127.0.0.1:1/v1", Active: true}); err != nil {
		t.Fatal(err)
	}
	r := New(pool, &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stdout: "hi", ExitCode: 0},
	}}, receipt.NewWriter(t.TempDir()))
	before := ids(r.candidates("claude", "", false))
	r.MarkAccountCooldown("oc-1", time.Hour)
	if after := ids(r.candidates("claude", "", false)); after != before {
		t.Fatalf("claude candidates %s, were %s", after, before)
	}
	if got := ids(r.candidates("", "", false)); got != "claude-1,claude-2,codex-1" {
		t.Fatalf("any-brand candidates %s", got)
	}
	if _, err := r.Route(context.Background(), Request{Brand: "claude", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	until, ok := r.AccountCooldown("claude-1")
	if !ok || time.Until(until) > 5*time.Minute || time.Until(until) < 4*time.Minute {
		t.Fatalf("CLI cooldown %v %v", until, ok)
	}
	for _, s := range r.AccountStatuses() {
		switch s.ID {
		case "oc-1":
			if !s.InCooldown || time.Until(s.CooldownUntil) < 59*time.Minute {
				t.Fatalf("oc-1 status %+v", s)
			}
		case "claude-2", "codex-1":
			if s.InCooldown {
				t.Fatalf("%s cooling", s.ID)
			}
		}
	}
}

func ids(list []accounts.Account) string {
	out := ""
	for i, a := range list {
		if i > 0 {
			out += ","
		}
		out += a.ID
	}
	return out
}

// The record is shared across goroutines (run under -race).
func TestAccountCooldownConcurrent(t *testing.T) {
	r := New(testPool(t), &fakeExecutor{}, receipt.NewWriter(t.TempDir()))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				r.MarkAccountCooldown("api-1", time.Duration(i+1)*time.Second)
				r.AccountCooldown("api-1")
				r.AccountStatuses()
				r.candidates("claude", "", false)
			}
		}(i)
	}
	wg.Wait()
}
