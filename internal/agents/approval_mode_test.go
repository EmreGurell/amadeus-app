package agents

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovalModeValidationAndCache(t *testing.T) {
	for _, mode := range []ApprovalMode{"", ApprovalModeAsk, ApprovalModeAutoRisky, ApprovalModeFullAuto} {
		if !ValidApprovalMode(mode) {
			t.Fatalf("valid mode %q rejected", mode)
		}
		roster := New()
		agent := Agent{ID: "coder", Name: "Coder", Brand: "claude", ApprovalMode: mode}
		if err := roster.Add(agent); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "agents.cache.yaml")
		if err := SaveCache(roster, path); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := loaded.Resolve("coder")
		if got.ApprovalMode != mode {
			t.Fatal("cache lost approval mode")
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if mode != "" && !strings.Contains(string(data), `"approval_mode":"`+string(mode)+`"`) {
			t.Fatal("JSON tag lost approval mode")
		}
	}
	roster := New()
	if ValidApprovalMode("automatic") || roster.Add(Agent{ID: "bad", Name: "Bad", Brand: "claude", ApprovalMode: "automatic"}) == nil {
		t.Fatal("unknown mode accepted")
	}
	if (Agent{}).EffectiveApprovalMode() != ApprovalModeAsk {
		t.Fatal("old agents must default to ask")
	}
}

type approvalModeRoundTripper func(*http.Request) (*http.Response, error)

func (f approvalModeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestApprovalModeDashboardBootstrap(t *testing.T) {
	previous := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previous })
	http.DefaultClient = &http.Client{Transport: approvalModeRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[
			{"id":"coder","name":"Coder","brand":"claude","approval_mode":"auto_risky"},
			{"id":"old","name":"Old","brand":"codex"}
		]`))}, nil
	})}
	roster, err := FetchFromDashboard(context.Background(), "http://dashboard.test", "")
	if err != nil {
		t.Fatal(err)
	}
	coder, _ := roster.Resolve("coder")
	old, _ := roster.Resolve("old")
	if coder.ApprovalMode != ApprovalModeAutoRisky || old.EffectiveApprovalMode() != ApprovalModeAsk {
		t.Fatal("bootstrap lost the mode/default")
	}
}
