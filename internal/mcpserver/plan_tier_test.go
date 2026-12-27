package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H5.1d acceptance 4 and 6: the bridge's plan lock reads the call's tier like
// the native one. A read-only MCP Bash command passes it and meets the gate
// (here a card that is denied, so nothing runs); any other Bash call is
// refused before the gate with the reason, in any mode. Nothing is run.
func planTierServer(t *testing.T, mode agents.ApprovalMode, asked *[]string) (*Server, string) {
	t.Helper()
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		*asked = append(*asked, req.Summary)
		return approval.DecisionDeny, nil
	}), approval.WithApprovalMode(mode), approval.WithWorkdir(wd.Root()))
	s, err := New(tools.NewCoreRegistry(wd), WithGate(gate), WithPlanMode(&PlanLock{},
		func(context.Context, string, json.RawMessage) (PlanDecision, error) { return PlanDecision{}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	return s, wd.Root()
}

func TestBridgePlanLockLetsReadOnlyBashToTheGate(t *testing.T) {
	var asked []string
	s, root := planTierServer(t, agents.ApprovalModeAsk, &asked)

	text, isError := toolCall(t, s, "Bash", map[string]any{"command": "git status"})
	if !isError || strings.Contains(text, "plan modunda") || len(asked) != 1 || asked[0] != "git status" {
		t.Fatalf("read-only command: %q (isError %v), asked %v", text, isError, asked)
	}
	for _, tc := range []struct{ command, why string }{
		{"ls > liste.txt", "yönlendirme"},
		{"touch dokunma.txt", "liste dışı komut: touch"},
		{"git status && rm x", "rm"},
	} {
		text, isError := toolCall(t, s, "Bash", map[string]any{"command": tc.command})
		if !isError || !strings.Contains(text, "plan modunda") || !strings.Contains(text, "salt okunur") ||
			!strings.Contains(text, "ExitPlanMode") || !strings.Contains(text, tc.why) {
			t.Fatalf("%s: %q (isError %v)", tc.command, text, isError)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("refused calls opened cards: %v", asked)
	}
	for _, name := range []string{"liste.txt", "dokunma.txt"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("%s exists: %v", name, err)
		}
	}
}

// full_auto does not open the bridge's lock for a command that is not
// read-only, and a background call is never read.
func TestBridgePlanLockHoldsInFullAuto(t *testing.T) {
	var asked []string
	s, root := planTierServer(t, agents.ApprovalModeFullAuto, &asked)
	for _, args := range []map[string]any{
		{"command": "touch dokunma.txt"},
		{"command": "ls", "run_in_background": true},
	} {
		if text, isError := toolCall(t, s, "Bash", args); !isError || !strings.Contains(text, "plan modunda") {
			t.Fatalf("%v: %q (isError %v)", args, text, isError)
		}
	}
	if text, isError := toolCall(t, s, "Write", map[string]any{"path": "a.txt", "content": "x"}); !isError || !strings.Contains(text, "plan modunda") {
		t.Fatalf("write: %q", text)
	}
	if len(asked) != 0 {
		t.Fatalf("asked %v", asked)
	}
	for _, name := range []string{"dokunma.txt", "a.txt"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("%s exists: %v", name, err)
		}
	}
}

// handoffShell is the shell tool as the lock sees it (tools.ShellTool) that
// runs nothing and records whether each call may hand a timed-out command to
// the job manager (tools.JobHandoffAllowed).
type handoffShell struct {
	mu      sync.Mutex
	handoff []bool
}

func (h *handoffShell) Name() string { return tools.ToolBash }
func (h *handoffShell) Schema() tools.Schema {
	return tools.Schema{Name: tools.ToolBash, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (h *handoffShell) Execute(ctx context.Context, _ json.RawMessage) tools.Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handoff = append(h.handoff, tools.JobHandoffAllowed(ctx))
	return tools.Ok("")
}
func (h *handoffShell) ShellInput(input json.RawMessage) (tools.ShellInput, bool) {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return tools.ShellInput{}, false
	}
	return tools.ShellInput{Command: in.Command}, true
}

// Fix 1: a read-only Bash call the bridge's lock lets through runs without
// the timeout handoff, as on the native side; once the plan is approved the
// handoff is as before.
func TestBridgePlanLockRunsBashWithoutHandoff(t *testing.T) {
	gate := approval.NewGate(nil, approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithWorkdir(t.TempDir()))
	reg := tools.NewRegistry()
	shell := &handoffShell{}
	reg.Register(shell)
	lock := &PlanLock{}
	s, err := New(reg, WithGate(gate), WithPlanMode(lock,
		func(context.Context, string, json.RawMessage) (PlanDecision, error) { return PlanDecision{}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	if text, isError := toolCall(t, s, "Bash", map[string]any{"command": "git status"}); isError {
		t.Fatalf("locked: %q", text)
	}
	lock.Open()
	if text, isError := toolCall(t, s, "Bash", map[string]any{"command": "git status"}); isError {
		t.Fatalf("approved: %q", text)
	}
	shell.mu.Lock()
	defer shell.mu.Unlock()
	if len(shell.handoff) != 2 || shell.handoff[0] || !shell.handoff[1] {
		t.Fatalf("handoff %v, want [false true]", shell.handoff)
	}
}

// Bash keeps no readOnlyHint: the hint is the static read tier only, so what
// the CLI sees does not change.
func TestBridgeBashHasNoReadOnlyHint(t *testing.T) {
	var asked []string
	s, _ := planTierServer(t, agents.ApprovalModeAsk, &asked)
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, tool := range resp["result"].(map[string]any)["tools"].([]any) {
		m := tool.(map[string]any)
		if m["name"] == tools.ToolBash && m["annotations"] != nil {
			t.Fatalf("Bash annotations %v", m["annotations"])
		}
	}
}
