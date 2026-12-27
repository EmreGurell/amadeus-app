package taskrunner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"amadeus/internal/knowledgegraph"
)

type graphRecorder struct {
	dirs   []string
	errors []error
}

func (g *graphRecorder) Refresh(_ context.Context, dir string) (knowledgegraph.Freshness, error) {
	g.dirs = append(g.dirs, dir)
	if len(g.errors) == 0 {
		return knowledgegraph.Freshness{}, nil
	}
	err := g.errors[0]
	g.errors = g.errors[1:]
	return knowledgegraph.Freshness{}, err
}

func TestGraphExecutorRefreshesTheActualWorktreeBeforeAndAfter(t *testing.T) {
	graph := &graphRecorder{}
	var baseDir string
	base := workDirExecutorFunc(func(_ context.Context, _ Task, _ ApprovalHooks, dir string) (ExecutionResult, error) {
		baseDir = dir
		return ExecutionResult{Output: "done"}, nil
	})
	e := &GraphExecutor{Base: base, Graph: graph, WorkDir: "/source"}
	result, err := e.ExecuteInWorkDir(context.Background(), Task{ID: 9}, ApprovalHooks{}, "/worktree/9")
	if err != nil || result.Output != "done" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if baseDir != "/worktree/9" || len(graph.dirs) != 2 || graph.dirs[0] != baseDir || graph.dirs[1] != baseDir {
		t.Fatalf("base=%q refreshes=%v", baseDir, graph.dirs)
	}
}

func TestGraphExecutorDoesNotStartWhenPreTurnRefreshFails(t *testing.T) {
	graph := &graphRecorder{errors: []error{errors.New("no graph")}}
	called := false
	base := workDirExecutorFunc(func(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error) {
		called = true
		return ExecutionResult{}, nil
	})
	e := &GraphExecutor{Base: base, Graph: graph, WorkDir: "/work"}
	_, err := e.Execute(context.Background(), Task{ID: 1}, ApprovalHooks{})
	if err == nil || !strings.Contains(err.Error(), "pre-turn") || called {
		t.Fatalf("called=%v err=%v", called, err)
	}
}

func TestGraphExecutorPreservesResultWhenPostTurnRefreshFails(t *testing.T) {
	graph := &graphRecorder{errors: []error{nil, errors.New("update failed")}}
	var logged string
	base := workDirExecutorFunc(func(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error) {
		return ExecutionResult{Output: "model result"}, nil
	})
	e := &GraphExecutor{Base: base, Graph: graph, WorkDir: "/work", Logf: func(format string, args ...any) {
		logged = format
	}}
	result, err := e.Execute(context.Background(), Task{ID: 2}, ApprovalHooks{})
	if err != nil || result.Output != "model result" || !strings.Contains(logged, "tur sonrası") {
		t.Fatalf("result=%+v err=%v logged=%q", result, err, logged)
	}
}

func TestGraphExecutorKeepsBaseFailureAndStillRefreshesPartialChanges(t *testing.T) {
	graph := &graphRecorder{}
	baseErr := errors.New("model failed")
	base := workDirExecutorFunc(func(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error) {
		return ExecutionResult{Output: "partial"}, baseErr
	})
	e := &GraphExecutor{Base: base, Graph: graph, WorkDir: "/work"}
	result, err := e.Execute(context.Background(), Task{ID: 3}, ApprovalHooks{})
	if !errors.Is(err, baseErr) || result.Output != "partial" || len(graph.dirs) != 2 {
		t.Fatalf("result=%+v err=%v refreshes=%v", result, err, graph.dirs)
	}
}
