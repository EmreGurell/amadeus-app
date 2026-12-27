package knowledgegraph

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRefreshBuildsThenUpdatesAndRecordsFreshness(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	m := &Manager{
		Command: "/opt/graphify/bin/graphify",
		now:     func() time.Time { return time.Date(2026, 9, 9, 1, 2, 3, 0, time.FixedZone("TRT", 3*60*60)) },
		run: func(_ context.Context, dir, command string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{dir, command}, args...))
			if err := os.MkdirAll(filepath.Join(dir, "graphify-out"), 0o700); err != nil {
				return nil, err
			}
			return nil, os.WriteFile(filepath.Join(dir, graphRelative), []byte(`{"nodes":[]}`), 0o600)
		},
	}

	first, err := m.Refresh(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Refresh(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if first.Mode != "initial" || second.Mode != "incremental" {
		t.Fatalf("modes = %q, %q", first.Mode, second.Mode)
	}
	wantFirst := []string{root, m.Command, "extract", root, "--code-only", "--no-cluster"}
	wantSecond := []string{root, m.Command, "update", root, "--no-cluster"}
	if !reflect.DeepEqual(calls[0], wantFirst) || !reflect.DeepEqual(calls[1], wantSecond) {
		t.Fatalf("calls = %#v", calls)
	}

	data, err := os.ReadFile(filepath.Join(root, freshRelative))
	if err != nil {
		t.Fatal(err)
	}
	var stored Freshness
	if err = json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Schema != "amadeus/graphify-freshness" || stored.Version != 1 || stored.GraphPath != graphRelative {
		t.Fatalf("freshness = %#v", stored)
	}
	if got := stored.IndexedAt.Format(time.RFC3339); got != "2026-09-08T22:02:03Z" {
		t.Fatalf("indexed_at = %s", got)
	}
}

func TestRefreshFailsClosedWhenGraphifyDidNotProduceAGraph(t *testing.T) {
	m := &Manager{Command: "/opt/graphify/bin/graphify", run: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte("ok but no graph"), nil
	}}
	if _, err := m.Refresh(context.Background(), t.TempDir()); err == nil {
		t.Fatal("Refresh accepted missing graph")
	}
}

func TestRefreshReportsBoundedCommandFailure(t *testing.T) {
	m := &Manager{Command: "/opt/graphify/bin/graphify", run: func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte("extractor failed"), errors.New("exit 1")
	}}
	if _, err := m.Refresh(context.Background(), t.TempDir()); err == nil {
		t.Fatal("Refresh accepted command failure")
	}
}

func TestNewRequiresAbsoluteAdministratorCommand(t *testing.T) {
	for _, command := range []string{"", "graphify"} {
		if _, err := New(command); err == nil {
			t.Fatalf("New(%q) accepted", command)
		}
	}
}

func TestQueryBindsTheGraphToTheWorkspace(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(root, "graphify-out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, graphRelative), []byte(`{"nodes":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var call []string
	m := &Manager{Command: "/opt/graphify/bin/graphify", run: func(_ context.Context, dir, command string, args ...string) ([]byte, error) {
		call = append([]string{dir, command}, args...)
		return []byte("answer"), nil
	}}
	got, err := m.Query(context.Background(), root, Query{Question: "executeQueuedTurn", Contexts: []string{"call"}, Budget: 500, DFS: true})
	if err != nil || got != "answer" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	want := []string{root, m.Command, "query", "executeQueuedTurn", "--graph", filepath.Join(root, graphRelative), "--budget", "500", "--dfs", "--context", "call"}
	if !reflect.DeepEqual(call, want) {
		t.Fatalf("call=%#v want=%#v", call, want)
	}
}

func TestQueryRejectsGraphPathAndBudgetEscapeByConstruction(t *testing.T) {
	m := &Manager{Command: "/opt/graphify/bin/graphify"}
	if _, err := m.Query(context.Background(), t.TempDir(), Query{Question: "x", Budget: 99}); err == nil {
		t.Fatal("Query accepted undersized budget")
	}
}

func TestRunCommandDropsGatewaySecrets(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "fake-gateway-token")
	t.Setenv("OPENAI_API_KEY", "fake-user-key")
	out, err := runCommand(context.Background(), t.TempDir(), "env")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "AMADEUS_GATEWAY_TOKEN=") {
		t.Fatal("the graph builder received the gateway's token")
	}
	if !strings.Contains(string(out), "GRAPHIFY_QUERY_LOG_DISABLE=1") || !strings.Contains(string(out), "OPENAI_API_KEY=") {
		t.Fatal("the graph builder lost its own or the user's variables")
	}
}
