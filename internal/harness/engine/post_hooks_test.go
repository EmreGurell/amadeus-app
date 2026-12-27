//go:build !windows

package engine

// H8.1b: every registry a Deps builds runs the PostToolUse hooks, and the
// warning of a hook that could not run reaches the chat where there is one.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
)

type noticeSink struct {
	mu   sync.Mutex
	list []tools.Notice
}

func (s *noticeSink) publish(_ context.Context, n tools.Notice) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, n)
	return nil
}

func hookFile(t *testing.T, d *Deps, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), hooks.FileName)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	d.Hooks = hooks.New(path, nil)
}

// postAndBroken is a PostToolUse hook that says "from-post" and one of each
// event that cannot run.
const postAndBroken = `{"hooks":{
	"PreToolUse":[{"hooks":[{"type":"command","name":"pre-broken","command":"exit 1"}]}],
	"PostToolUse":[{"hooks":[
		{"type":"command","name":"after","command":"echo from-post >&2; exit 2"},
		{"type":"command","name":"post-broken","command":"exit 1"}]}]}}`

func TestPostHookReachesEveryBuiltRegistry(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	f.d.Explore.Web = true
	hookFile(t, f.d, postAndBroken)

	check := func(t *testing.T, req Request, bridge, explore bool) {
		t.Helper()
		// A set of its own: kinds share session ids, and a warning is said
		// once per session.
		hookFile(t, f.d, postAndBroken)
		sink := &noticeSink{}
		req.HookNotice = sink.publish
		var registry *tools.Registry
		var session = req.SessionID
		ctx := context.Background()
		call := tools.Call{ID: "c", Name: tools.ToolRead, Input: json.RawMessage(`{"path":"a.txt"}`)}
		if bridge {
			b, err := f.d.BuildBridge(req)
			if err != nil {
				t.Fatal(err)
			}
			registry = b.Registry
			b.Gate.Check(ctx, session, call)
		} else {
			b, err := f.d.Build(req)
			if err != nil {
				t.Fatal(err)
			}
			registry = b.Registry
			b.Gate.Check(ctx, session, call)
		}
		res := registry.AfterHook(ctx, call, tools.Ok("x"))
		if !strings.Contains(res.Output, "from-post") {
			t.Fatalf("no post hook: %s", res.Output)
		}
		var said []string
		for _, n := range sink.list {
			if !tools.IsHookNotice(n.ID) {
				t.Fatalf("notice id %q", n.ID)
			}
			said = append(said, n.Message)
		}
		// A search worker has no way to a chat: the log alone.
		want := 2
		if explore {
			want = 0
		}
		if len(said) != want {
			t.Fatalf("warnings = %q", said)
		}
	}
	for _, k := range sharedTasksKinds() {
		t.Run(k.name, func(t *testing.T) { check(t, k.req(f), k.bridge, false) })
	}
	worker := f.seatWorker(t, "explore-aaaa111111")
	for name, web := range map[string]bool{"explore-project": false, "explore-web": true} {
		t.Run(name, func(t *testing.T) {
			req := worker
			req.ExploreWeb = web
			check(t, req, true, true)
		})
	}
}

func TestPostHookRunsOnAProjectWorkersCall(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	hookFile(t, f.d, postAndBroken)
	if err := os.WriteFile(filepath.Join(f.wd, "a.txt"), []byte("icerik"), 0o600); err != nil {
		t.Fatal(err)
	}
	req := f.seatWorker(t, "explore-bbbb222222")
	f.d.Explore.Gate.MarkLive(req.SessionID)
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	res := b.Registry.Dispatch(context.Background(),
		tools.Call{ID: "c", Name: tools.ToolRead, Input: json.RawMessage(`{"path":"a.txt"}`)})
	if res.IsError || !strings.Contains(res.Output, "icerik") || !strings.Contains(res.Output, "from-post") {
		t.Fatalf("%+v", res)
	}
}

func TestPostHookInWorkflowInnerCalls(t *testing.T) {
	c := newWorkflowChat(t, agents.ApprovalModeFullAuto, map[string]string{"a.txt": "ic-metin"})
	hookFile(t, c.f.d, `{"hooks":{"PostToolUse":[{"matcher":"Read","hooks":[
		{"type":"command","name":"after","command":"echo from-post >&2; exit 2"}]}]}}`)
	out := c.run(t, `return await tools.Read({path: "a.txt"})`)
	if got := string(out.Result); !strings.Contains(got, "ic-metin") || !strings.Contains(got, "from-post") {
		t.Fatalf("%s", got)
	}
}
