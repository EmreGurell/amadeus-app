package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
)

func TestHandlerThreadsAllowedRootsIntoPathAccess(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, other := filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, dir := range []string{work, other} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	asked := 0
	deps := &engine.Deps{Asker: approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionOnce, nil
	})}
	harnessDeps := NewHarnessDeps(deps, nil, nil, nil)
	NewHandler(nil, nil, "", nil, nil, nil, nil, nil, nil, harnessDeps, WithAllowedWorkdirRoots([]string{base}))
	bridge, err := deps.BuildBridge(engine.Request{SessionID: "path-session", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]string{"path": filepath.Join(other, "new.txt"), "content": "write"})
	c := tools.Call{Name: "Write", Input: input}
	out := bridge.Gate.Evaluate(context.Background(), "path-session", approval.NewID(), c)
	if !out.Allowed || asked != 1 || out.Request.Tool != "fs_access" {
		t.Fatal("handler did not propagate its allowed roots")
	}
	ctx, cleanup := bridge.Gate.CallContext(context.Background(), out.Request.ID)
	defer cleanup()
	if result := bridge.Registry.Dispatch(ctx, c); result.IsError {
		t.Fatal(result.Output)
	}
}

func TestPathAccessRevokePromptsNextTurn(t *testing.T) {
	for _, mode := range []string{"r", "rw"} {
		t.Run(mode, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			work, other := filepath.Join(base, "work"), filepath.Join(base, "other")
			for _, dir := range []string{work, other} {
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			list, err := approval.LoadAllowlist("")
			if err != nil {
				t.Fatal(err)
			}
			asked := 0
			deps := &engine.Deps{Allowlist: list, AllowedWorkdirRoots: []string{base}, Asker: approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
				asked++
				return approval.DecisionAlways, nil
			})}
			h := NewHarnessDeps(deps, nil, nil, nil)
			input, _ := json.Marshal(map[string]string{"path": filepath.Join(other, "file.txt"), "content": "test"})
			name := "Read"
			if mode == "r" {
				input, _ = json.Marshal(map[string]string{"path": filepath.Join(other, "file.txt")})
			}
			if mode == "rw" {
				name = "Write"
			}
			c := tools.Call{Name: name, Input: input}
			run := func() {
				bridge, err := deps.BuildBridge(engine.Request{AgentID: "coder", SessionID: "same-session", WorkDir: work})
				if err != nil {
					t.Fatal(err)
				}
				out := bridge.Gate.Evaluate(context.Background(), "same-session", approval.NewID(), c)
				if !out.Allowed {
					t.Fatal("access denied")
				}
				if res := bridge.Registry.Dispatch(context.Background(), c); res.IsError {
					t.Fatal("file call failed")
				}
			}
			if err := os.WriteFile(filepath.Join(other, "file.txt"), []byte("test"), 0644); err != nil {
				t.Fatal(err)
			}
			run()
			run()
			if asked != 1 {
				t.Fatal("standing grant did not persist")
			}
			signature := "fsroot:" + mode + ":" + other
			rec := doAllowlist(h, http.MethodDelete, "agent_id=coder&signature="+url.QueryEscape(signature))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("revoke status %d", rec.Code)
			}
			run()
			if asked != 2 {
				t.Fatal("revoked session grant did not ask again")
			}
		})
	}
}
