package tools

import (
	"context"
	"encoding/json"
	"strings"

	"amadeus/internal/knowledgegraph"
)

// GraphQuerier is implemented by knowledgegraph.Manager. The workdir is bound
// by construction and never appears in the model-facing schema.
type GraphQuerier interface {
	Query(context.Context, string, knowledgegraph.Query) (string, error)
}

type GraphQuery struct {
	workDir string
	graph   GraphQuerier
}

func NewGraphQuery(workDir string, graph GraphQuerier) *GraphQuery {
	return &GraphQuery{workDir: workDir, graph: graph}
}

func (*GraphQuery) Name() string { return ToolCodeGraph }

// ReadOnly implements ReadOnlyTool.
func (*GraphQuery) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): a query over the graph
// backend, no state of its own.
func (*GraphQuery) ParallelSafe() bool { return true }

func (*GraphQuery) Schema() Schema {
	return Schema{
		Name:        ToolCodeGraph,
		Description: "Etkin çalışma alanının Graphify ilişki grafiğinde sembol, çağrı zinciri ve değişiklik etkisi ara. Kaynak kod nihai doğruluk kaynağıdır.",
		Parameters: json.RawMessage(`{
  "type":"object",
  "properties":{
    "question":{"type":"string","minLength":1},
    "contexts":{"type":"array","items":{"type":"string"},"maxItems":8},
    "budget":{"type":"integer","minimum":100,"maximum":4000,"default":800},
    "traversal":{"type":"string","enum":["bfs","dfs"],"default":"bfs"}
  },
  "required":["question"],
  "additionalProperties":false
}`),
	}
}

func (t *GraphQuery) Execute(ctx context.Context, raw json.RawMessage) Result {
	if t == nil || t.graph == nil || strings.TrimSpace(t.workDir) == "" {
		return Fail(ClassInvalidInput, "kod grafiği bu oturum için yapılandırılmamış")
	}
	var input struct {
		Question  string   `json:"question"`
		Contexts  []string `json:"contexts"`
		Budget    int      `json:"budget"`
		Traversal string   `json:"traversal"`
	}
	if result, ok := decode(raw, &input); !ok {
		return result
	}
	input.Question = strings.TrimSpace(input.Question)
	if input.Question == "" {
		return Fail(ClassInvalidInput, "question zorunlu")
	}
	if input.Budget == 0 {
		input.Budget = 800
	}
	if input.Budget < 100 || input.Budget > 4000 {
		return Fail(ClassInvalidInput, "budget 100 ile 4000 arasında olmalı")
	}
	if input.Traversal != "" && input.Traversal != "bfs" && input.Traversal != "dfs" {
		return Fail(ClassInvalidInput, "traversal bfs veya dfs olmalı")
	}
	output, err := t.graph.Query(ctx, t.workDir, knowledgegraph.Query{
		Question: input.Question, Contexts: input.Contexts, Budget: input.Budget, DFS: input.Traversal == "dfs",
	})
	if err != nil {
		return Fail(ClassNotFound, "%v", err)
	}
	return Ok(Truncate(output, 24_000))
}
