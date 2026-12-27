package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H6.3a fix round 3 (G2): the search worker's gate opens no card, whatever the
// main chat's approval mode or standing permissions were. A protected file is a
// refusal, an outside path stays refused, and no search tool hands the secret over.

type countAsker struct{ n atomic.Int32 }

func (c *countAsker) Ask(context.Context, approval.Request) (approval.Decision, error) {
	c.n.Add(1)
	return approval.DecisionAlways, nil
}

const exploreSecret = "kirmizi-balik-77"

func TestExploreWorkerGateOpensNoCardInAnyMode(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, inherited := range []agents.ApprovalMode{"", agents.ApprovalModeFullAuto} {
			f := newSharedTasksFixture(t)
			exploreOn(f)
			asker := &countAsker{}
			f.d.Asker = asker
			outside := filepath.Join(t.TempDir(), "outside.txt")
			for path, body := range map[string]string{
				filepath.Join(f.wd, ".env"):       "SECRET=" + exploreSecret + "\n",
				filepath.Join(f.wd, "app.go"):     "package app\n// SECRET marker\n",
				outside:                           "outside " + exploreSecret + "\n",
				filepath.Join(f.wd, ".env.local"): "TOKEN=" + exploreSecret + "\n",
			} {
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			req := f.seatWorker(t, "explore-cccc333333")
			req.ApprovalMode, req.InheritedApprovalMode = mode, inherited
			req.PreApproved = []string{"Read:*", "Grep:*", "Glob:*"}
			f.d.Explore.Gate.MarkLive(req.SessionID)

			bridge, err := f.d.BuildBridge(req)
			if err != nil {
				t.Fatal(err)
			}
			native, err := f.d.Build(req)
			if err != nil {
				t.Fatal(err)
			}
			for name, b := range map[string]struct {
				gate     *approval.Gate
				registry *tools.Registry
			}{"bridge": {bridge.Gate, bridge.Registry}, "native": {native.Gate, native.Registry}} {
				label := name + "/" + string(mode) + "/" + string(inherited)
				read := func(path string) (bool, string) {
					in, _ := json.Marshal(map[string]string{"path": path})
					call := tools.Call{ID: "r", Name: tools.ToolRead, Input: in}
					ok, res := b.gate.Check(context.Background(), req.SessionID, call)
					if !ok {
						return false, res.Output
					}
					out := b.registry.Dispatch(context.Background(), call)
					return !out.IsError, out.Output
				}
				for _, path := range []string{".env", ".env.local", filepath.Join(f.wd, ".env")} {
					if ok, out := read(path); ok || strings.Contains(out, exploreSecret) {
						t.Fatalf("%s: Read %s: ok=%v %s", label, path, ok, out)
					}
				}
				if ok, out := read(outside); ok || strings.Contains(out, exploreSecret) {
					t.Fatalf("%s: outside Read: ok=%v %s", label, ok, out)
				}
				if ok, out := read("app.go"); !ok {
					t.Fatalf("%s: a plain read was refused: %s", label, out)
				}
				for _, c := range []tools.Call{
					{ID: "g", Name: tools.ToolGrep, Input: json.RawMessage(`{"pattern":"kirmizi-balik-[0-9]+"}`)},
					{ID: "g2", Name: tools.ToolGrep, Input: json.RawMessage(`{"pattern":"SECRET|TOKEN"}`)},
					{ID: "l", Name: tools.ToolGlob, Input: json.RawMessage(`{"pattern":"**/.env*"}`)},
				} {
					if ok, res := b.gate.Check(context.Background(), req.SessionID, c); !ok {
						t.Fatalf("%s: %s refused: %s", label, c.Name, res.Output)
					}
					out := b.registry.Dispatch(context.Background(), c)
					// Grep skips protected files (its note names the kind); Glob lists
					// names only. Neither may carry what the file holds.
					if strings.Contains(out.Output, exploreSecret) {
						t.Fatalf("%s: %s returned a protected file: %s", label, c.Name, out.Output)
					}
				}
			}
			if asker.n.Load() != 0 {
				t.Fatalf("%s/%s: %d approval cards were opened", mode, inherited, asker.n.Load())
			}
		}
	}
}

// The mode and the standing permissions of the main chat are not the worker's.
func TestExploreWorkerRequestLosesTheChatsModeAndGrants(t *testing.T) {
	req := Request{ApprovalMode: agents.ApprovalModeFullAuto, InheritedApprovalMode: agents.ApprovalModeFullAuto,
		PreApproved: []string{"Read:*"}, NoCards: []string{"Read"}, TurnBoundaryUnknown: true}
	got := stripExploreRequest(req)
	if got.ApprovalMode != "" || got.InheritedApprovalMode != "" || len(got.PreApproved) != 0 || len(got.NoCards) != 0 {
		t.Fatalf("%+v", got)
	}
}
