package taskrunner

import (
	"context"
	"fmt"

	"amadeus/internal/knowledgegraph"
)

// WorkspaceGraph is the narrow lifecycle boundary task execution needs.
// Graphify itself stays an external derived-state tool behind this interface.
type WorkspaceGraph interface {
	Refresh(context.Context, string) (knowledgegraph.Freshness, error)
}

// GraphExecutor keeps a task workspace's graph current immediately before and
// after model execution. The first refresh is fail-closed: starting an agent
// with a configured but unusable graph would make tool availability a lie.
// The final refresh is best-effort because the model may already have produced
// side effects; turning a post-processing failure into a task retry could run
// those effects twice.
type GraphExecutor struct {
	Base    Executor
	Graph   WorkspaceGraph
	WorkDir string
	Logf    func(string, ...any)
}

func (e *GraphExecutor) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	return e.ExecuteInWorkDir(ctx, task, hooks, e.WorkDir)
}

func (e *GraphExecutor) ExecuteInWorkDir(ctx context.Context, task Task, hooks ApprovalHooks, workDir string) (ExecutionResult, error) {
	if e.Base == nil || e.Graph == nil {
		return ExecutionResult{}, fmt.Errorf("taskrunner: graph executor is not configured")
	}
	if _, err := e.Graph.Refresh(ctx, workDir); err != nil {
		return ExecutionResult{}, fmt.Errorf("taskrunner: pre-turn knowledge graph refresh: %w", err)
	}

	var result ExecutionResult
	var err error
	if base, ok := e.Base.(interface {
		ExecuteInWorkDir(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error)
	}); ok {
		result, err = base.ExecuteInWorkDir(ctx, task, hooks, workDir)
	} else if workDir == e.WorkDir {
		result, err = e.Base.Execute(ctx, task, hooks)
	} else {
		return ExecutionResult{}, fmt.Errorf("taskrunner: graph executor base cannot use an isolated worktree")
	}

	if ctx.Err() == nil {
		if _, refreshErr := e.Graph.Refresh(ctx, workDir); refreshErr != nil {
			logf := e.Logf
			if logf != nil {
				logf("taskrunner: görev %d tur sonrası bilgi grafiği yenilenemedi: %v", task.ID, refreshErr)
			}
		}
	}
	return result, err
}
