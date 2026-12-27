package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

func TestNativePathAccessLiveAndResume(t *testing.T) {
	for _, resume := range []bool{false, true} {
		for _, decision := range []approval.Decision{approval.DecisionOnce, approval.DecisionSession, approval.DecisionDeny} {
			t.Run(string(decision)+map[bool]string{true: "/resume", false: "/live"}[resume], func(t *testing.T) {
				wd, target := nativePathFixture(t)
				gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) { return decision, nil }), approval.WithPathAccess(wd))
				loop := newLoop(t, &scriptedProvider{}, tools.NewCoreRegistry(wd), WithGate(gate))
				input, _ := json.Marshal(map[string]string{"path": target, "content": "approved write"})
				call := ToolCall{ID: "call-1", Name: "Write", Input: input}
				request := RunRequest{SessionID: "path-session", WorkDir: wd.Root()}
				event := func(router.StreamEvent) {}
				var result Message
				if resume {
					req, _ := gate.WouldAsk(tools.Call{Name: call.Name, Input: input})
					req.ID = approval.NewID()
					// The pending store deliberately omits Input; Resume must use the
					// persisted root signature rather than reclassify it as a file edit.
					raw, _ := json.Marshal(req)
					var restored approval.Request
					if err := json.Unmarshal(raw, &restored); err != nil {
						t.Fatal(err)
					}
					result = loop.executeDecided(context.Background(), ResumeRequest{RunRequest: request, Call: call, Request: restored, Decision: decision}, event)
				} else {
					result = loop.execute(context.Background(), request, nil, call, nil, event)
				}
				if result.IsError != (decision == approval.DecisionDeny) {
					t.Fatalf("incorrect execution: %+v", result)
				}
				_, err := wd.Resolve(target)
				if (err == nil) != (decision == approval.DecisionSession) {
					t.Fatal("incorrect native scope after execution")
				}
			})
		}
	}
}

func nativePathFixture(t *testing.T) (*tools.Workdir, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, repo := filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, dir := range []string{work, filepath.Join(repo, ".git")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := tools.NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{base})
	return wd, filepath.Join(repo, "note.txt")
}
