package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"amadeus/internal/knowledgegraph"
)

type queryRecorder struct {
	workDir string
	query   knowledgegraph.Query
	output  string
	err     error
}

func (q *queryRecorder) Query(_ context.Context, workDir string, query knowledgegraph.Query) (string, error) {
	q.workDir, q.query = workDir, query
	return q.output, q.err
}

func TestGraphQueryNeverAcceptsAWorkdirOrGraphPath(t *testing.T) {
	q := &queryRecorder{output: "nodes"}
	tool := NewGraphQuery("/bound/worktree", q)
	result := tool.Execute(context.Background(), json.RawMessage(`{"question":"Turn","contexts":["call"],"budget":500,"traversal":"dfs"}`))
	if result.IsError || result.Output != "nodes" {
		t.Fatalf("result=%+v", result)
	}
	if q.workDir != "/bound/worktree" || q.query.Question != "Turn" || q.query.Budget != 500 || !q.query.DFS {
		t.Fatalf("workdir=%q query=%+v", q.workDir, q.query)
	}

	result = tool.Execute(context.Background(), json.RawMessage(`{"question":"Turn","workdir":"/etc","graph":"/tmp/other.json"}`))
	if !result.IsError {
		t.Fatalf("unknown path fields accepted: %+v", result)
	}
}

func TestGraphQueryReportsUnavailableGraphAsToolFailure(t *testing.T) {
	q := &queryRecorder{err: errors.New("graph unavailable")}
	result := NewGraphQuery("/work", q).Execute(context.Background(), json.RawMessage(`{"question":"Turn"}`))
	if !result.IsError {
		t.Fatalf("result=%+v", result)
	}
}

func TestGraphQuerySchemaIsStrict(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal(NewGraphQuery("/work", &queryRecorder{}).Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema["additionalProperties"] != false {
		t.Fatalf("schema=%v", schema)
	}
}
