package cliexec

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

type usageRecorder struct {
	mu      sync.Mutex
	running int
	begins  int
	events  int
	account string
	at      time.Time
	data    json.RawMessage
	outside bool
}

func (r *usageRecorder) BeginTurn(accounts.Account) func() {
	r.mu.Lock()
	r.running++
	r.begins++
	r.mu.Unlock()
	return func() { r.mu.Lock(); r.running--; r.mu.Unlock() }
}
func (r *usageRecorder) ObserveClaude(a accounts.Account, data json.RawMessage, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outside = r.running == 0
	r.events++
	r.account = a.ID
	r.at = at
	r.data = append(json.RawMessage{}, data...)
}
func TestClaudeRateLimitParserCallback(t *testing.T) {
	p := NewClaudeStreamParser()
	calls := 0
	p.OnRateLimit = func(data json.RawMessage) {
		calls++
		var info struct {
			Windows map[string]any `json:"unifiedWindows"`
		}
		if json.Unmarshal(data, &info) != nil || len(info.Windows) != 1 {
			t.Fatal("live payload lost")
		}
	}
	events := p.Parse(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1792458000}}}}`)
	if calls != 1 || len(events) != 0 {
		t.Fatal("usage event must reach callback without chat text")
	}
	p.Parse(`{"type":"rate_limit_event"}`)
	p.Parse(`invalid`)
	if calls != 1 {
		t.Fatal("missing payload accepted")
	}
}
func TestTurnsNotifyUsageAndLiveAccount(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "blocking", true: "streaming"}[stream], func(t *testing.T) {
			dir := t.TempDir()
			cmd := filepath.Join(dir, "fake-cli")
			script := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"rate_limit_event\",\"rate_limit_info\":{\"unifiedWindows\":{\"five_hour\":{\"utilization\":0.42}}}}' '{\"type\":\"result\",\"result\":\"ok\"}'\n"
			if os.WriteFile(cmd, []byte(script), 0700) != nil {
				t.Fatal("fixture write")
			}
			a := accounts.Account{ID: "fixture", Brand: "claude", Command: cmd}
			r := &usageRecorder{}
			e := New(dir)
			e.Usage = r
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if stream {
				_, err := e.RunStream(ctx, a, "test", nil, "", "", nil, func(router.StreamEvent) {})
				if err != nil {
					t.Fatal("stream failed")
				}
			} else {
				_, err := e.Run(ctx, a, "test", nil, "", nil)
				if err != nil {
					t.Fatal("turn failed")
				}
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.running != 0 || r.begins != 1 {
				t.Fatal("turn not released")
			}
			if stream && (r.events != 1 || r.account != a.ID || r.at.IsZero() || r.outside) {
				t.Fatal("live event attribution missing")
			}
		})
	}
}
