package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// A brand without a CLI asked for on the CLI surfaces answers in words and
// starts nothing (H3.1b).
func TestNativeOnlyBrandOnCLISurfaces(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "or-1", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k.txt", Active: true}); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "hera", Name: "Hera", Brand: "openrouter", Engine: agents.EngineNative}); err != nil {
		t.Fatal(err)
	}
	ran := false
	exec := &chatBudgetExecutor{run: func(context.Context, func(router.StreamEvent)) (router.Result, error) {
		ran = true
		return router.Result{}, nil
	}}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()), router.WithAgents(roster))
	h := NewHandler(r, nil, "", nil, nil, nil, nil, pool, nil, nil)
	for name, req := range map[string]*http.Request{
		"chat brand":  httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"openrouter","prompt":"selam"}`)),
		"chat pinned": httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"openrouter","account_id":"or-1","model":"m","prompt":"selam"}`)),
		"chat agent":  httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"agent_id":"hera","prompt":"selam"}`)),
		"route":       httptest.NewRequest(http.MethodPost, "/v1/route", strings.NewReader(`{"brand":"openrouter","prompt":"selam"}`)),
		"attachments": httptest.NewRequest(http.MethodGet, "/v1/chat/attachment-capabilities?brand=openrouter", nil),
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), "yalnız native motorda çalışır") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d (%s)", name, w.Code, w.Body.String())
		}
	}
	if ran {
		t.Fatal("a CLI ran")
	}
}

// The bridge and the queued CLI turn have no driver for it either.
func TestNativeOnlyBrandHasNoBridge(t *testing.T) {
	_, _, cleanup, err := startHarnessBridge(context.Background(), &engine.Deps{}, engine.Request{SessionID: "s", WorkDir: t.TempDir()}, "openrouter")
	if cleanup != nil {
		cleanup()
	}
	if err == nil || !strings.Contains(err.Error(), "CLI driver yok") {
		t.Fatalf("err = %v", err)
	}
}
