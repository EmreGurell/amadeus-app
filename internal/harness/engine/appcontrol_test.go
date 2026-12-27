package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

type noopAppBackend struct{}

func (noopAppBackend) ListChats(context.Context) ([]tools.AppChat, error)       { return nil, nil }
func (noopAppBackend) ListProjects(context.Context) ([]tools.AppProject, error) { return nil, nil }
func (noopAppBackend) MoveChatToProject(context.Context, int, *int) (tools.AppChat, error) {
	return tools.AppChat{}, nil
}

func TestBuildBridgeAppControlRegistration(t *testing.T) {
	cases := []struct {
		name      string
		req       Request
		backend   tools.AppControlBackend
		wantReads bool
		wantWrite bool
		wantIdent bool
	}{
		{"full", Request{}, noopAppBackend{}, true, true, true},
		{"plan mode has no write", Request{PlanMode: true}, noopAppBackend{}, true, false, true},
		{"read_only agent has no write", Request{FilesystemAccess: agents.FilesystemAccessReadOnly}, noopAppBackend{}, true, false, true},
		{"none agent has no app tools", Request{FilesystemAccess: agents.FilesystemAccessNone}, noopAppBackend{}, false, false, false},
		{"no backend: identity only", Request{}, nil, false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := testDeps(t, nil, nil)
			if tc.backend != nil {
				d.AppControl = tc.backend
			}
			tc.req.SessionID, tc.req.WorkDir = "s1", t.TempDir()
			b, err := d.BuildBridge(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			_, reads := b.Registry.Get(tools.ToolAppChatsList)
			_, write := b.Registry.Get(tools.ToolAppChatMoveToProject)
			_, ident := b.Registry.Get(tools.ToolAppSessionCurrent)
			if reads != tc.wantReads || write != tc.wantWrite || ident != tc.wantIdent {
				t.Fatalf("reads=%v write=%v ident=%v", reads, write, ident)
			}
		})
	}
}

func TestBuildBridgeBindsCallerToSessionNotInput(t *testing.T) {
	d := testDeps(t, nil, nil)
	b, err := d.BuildBridge(Request{SessionID: "sess-X", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	res := b.Registry.Dispatch(context.Background(), tools.Call{Name: tools.ToolAppSessionCurrent, Input: json.RawMessage(`{}`)})
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || out["session_id"] != "sess-X" {
		t.Fatalf("output = %q", res.Output)
	}
	if bad := b.Registry.Dispatch(context.Background(), tools.Call{Name: tools.ToolAppSessionCurrent, Input: json.RawMessage(`{"session_id":"other"}`)}); !bad.IsError {
		t.Fatal("caller override accepted")
	}
}

// The dashboard client forwards chat_project_id and nothing else, and drops
// every field the tools do not whitelist.
func TestDashboardAppControlSendsOnlyProjectIDAndDropsExtraFields(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/chat/sessions/9":
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			_, _ = w.Write([]byte(`{"id":9,"title":"x","cli_session_id":"SECRET","adhoc_workdir":"/home/x","chat_project_id":2}`))
		case r.URL.Path == "/chat/sessions":
			_, _ = w.Write([]byte(`[{"id":1,"title":"a","cli_session_id":"SECRET","created_at":1760000000000}]`))
		}
	}))
	defer srv.Close()
	c := NewDashboardAppControl(srv.URL, "")
	two := 2
	row, err := c.MoveChatToProject(context.Background(), 9, &two)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotBody) != 1 || gotBody["chat_project_id"] != float64(2) {
		t.Fatalf("PATCH body = %v", gotBody)
	}
	if out, _ := json.Marshal(row); string(out) != `{"id":9,"title":"x","agent_id":null,"chat_project_id":2}` {
		t.Fatalf("row = %s", out)
	}
	chats, err := c.ListChats(context.Background())
	if err != nil || len(chats) != 1 {
		t.Fatalf("chats = %v err=%v", chats, err)
	}
}
