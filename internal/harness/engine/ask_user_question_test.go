package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

var testQuestioner = tools.QuestionerFunc(func(context.Context, string, []tools.Question) (tools.QuestionAnswers, error) {
	return tools.QuestionAnswers{Dismissed: true}, nil
})

// H2.9b: AskUserQuestion exists only in a session whose request carries a
// Questioner - right after TodoWrite, in every registry variant and in plan
// mode - and a session without one keeps its tool list byte for byte: the
// only difference the Questioner makes is that one inserted tool.
func TestQuestionerAddsAskUserQuestionAndNothingElse(t *testing.T) {
	cases := []struct {
		name   string
		access agents.FilesystemAccess
		plan   bool
	}{
		{"auto", agents.FilesystemAccessAuto, false},
		{"read_only", agents.FilesystemAccessReadOnly, false},
		{"none", agents.FilesystemAccessNone, false},
		{"plan", agents.FilesystemAccessAuto, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			wd := t.TempDir()
			build := func(q tools.Questioner) []tools.Schema {
				b, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "hera", WorkDir: wd, FilesystemAccess: tc.access, PlanMode: tc.plan, Questioner: q})
				if err != nil {
					t.Fatal(err)
				}
				return b.Registry.Schemas()
			}
			without, with := build(nil), build(testQuestioner)
			names := func(s []tools.Schema) []string {
				out := make([]string, len(s))
				for i, x := range s {
					out[i] = x.Name
				}
				return out
			}
			if slices.Contains(names(without), tools.ToolAskUserQuestion) {
				t.Fatalf("AskUserQuestion registered without a Questioner: %v", names(without))
			}
			i := slices.Index(names(with), tools.ToolAskUserQuestion)
			if i < 1 || names(with)[i-1] != tools.ToolTodoWrite {
				t.Fatalf("AskUserQuestion is not right after TodoWrite: %v", names(with))
			}
			rest := slices.Delete(slices.Clone(with), i, i+1)
			a, _ := json.Marshal(rest)
			b, _ := json.Marshal(without)
			if !bytes.Equal(a, b) {
				t.Fatal("the Questioner changed more than the one tool")
			}
		})
	}
}

// The native loop (amadeus chat) gets it through Build as well.
func TestBuildPassesTheQuestionerToTheNativeRegistry(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := built.Registry.Get(tools.ToolAskUserQuestion); !ok {
		t.Fatal("native registry has no AskUserQuestion")
	}
	plain, err := d.Build(Request{SessionID: "s2", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Registry.Get(tools.ToolAskUserQuestion); ok {
		t.Fatal("AskUserQuestion registered without a Questioner")
	}
}

// A malformed AskUserQuestion call through the bridge registry: the tool
// result (what tool_result carries to clients) does not quote the input.
func TestAskUserQuestionBadInputResultDoesNotQuoteTheInput(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	b, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"questions":[{"question":"Soru?","header":"h","multiSelect":false,"options":[{"label":"A","description":""},{"label":"B","description":""}]}],"SECRET-TEXT":1}`,
		`{"questions":[{"question":"Soru?","header":"h","multiSelect":false,"SECRET-TEXT":1,"options":[{"label":"A","description":""},{"label":"B","description":""}]}]}`,
	} {
		res := b.Registry.Dispatch(context.Background(), tools.Call{ID: "toolu_1", Name: tools.ToolAskUserQuestion, Input: json.RawMessage(input)})
		if !res.IsError || strings.Contains(res.Output, "SECRET") {
			t.Fatalf("result = %+v", res)
		}
	}
}
