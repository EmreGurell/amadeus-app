package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/skills"
)

// A canary agent whose one MCP server accepts connections and never answers:
// stopping the turn ends the bridge start at once, with the "mediation
// could not be prepared" error and no server address in it (İ4, İ5).
func TestStartHarnessBridgeStopsPreparingWhenTurnStops(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{ID: "silent", Name: "Silent", Type: "mcp",
		Connection: map[string]any{"transport": "http", "url": srv.URL + "/mcp?token=SECRET"}}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "devops", Name: "DEVOPS", Brand: "claude", SkillIDs: []string{"silent"}}); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{
		Agents: agentTable, Skills: skillTable,
		MediationCanaryAgentIDs: map[string]bool{"*": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}
	req := engine.Request{SessionID: "s1", AgentID: "devops", WorkDir: t.TempDir()}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, cleanup, err := startHarnessBridge(ctx, deps, req, "claude")
		if cleanup != nil {
			cleanup()
		}
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startHarnessBridge still preparing mediation after the turn stopped")
	}
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "mediation prepare") {
		t.Fatalf("startHarnessBridge error = %v, want a cancelled mediation prepare", err)
	}
	u, _ := url.Parse(srv.URL)
	if strings.Contains(err.Error(), u.Host) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("startHarnessBridge error %q carries the server address", err)
	}
}
