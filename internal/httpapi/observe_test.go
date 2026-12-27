package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeObserveSession struct {
	tool string
	args any
	res  *mcp.CallToolResult
	err  error
	dial map[string]any
}

func (s *fakeObserveSession) CallTool(_ context.Context, name string, arguments any) (*mcp.CallToolResult, error) {
	s.tool = name
	s.args = arguments
	return s.res, s.err
}

func (s *fakeObserveSession) Close() error { return nil }

func TestSkillObserveCallsToolAndStripsAmadeusKeys(t *testing.T) {
	orig := observeDial
	t.Cleanup(func() { observeDial = orig })
	fake := &fakeObserveSession{
		res: &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: `{"messages":[{"sender":"a@b.com","subject":"x"}]}`},
			},
		},
	}
	observeDial = func(_ context.Context, skillID string, connection map[string]any) (observeSession, error) {
		if skillID != "gmail" {
			t.Fatalf("skill id = %s, want gmail", skillID)
		}
		fake.dial = connection
		return fake, nil
	}

	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/skills/observe",
		`{"skill_id":"gmail","tool":"list_unread","connection":{"transport":"stdio","command":"npx","observe_tool":"list_unread"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fake.tool != "list_unread" {
		t.Fatalf("called tool = %q, want list_unread", fake.tool)
	}
	if _, ok := fake.dial["observe_tool"]; ok {
		t.Fatalf("dial connection still has observe_tool: %+v", fake.dial)
	}
	if !strings.Contains(rec.Body.String(), "a@b.com") {
		t.Fatalf("body = %s, want observed sender", rec.Body.String())
	}
}

func TestSkillObserveCallFailureIsBadGateway(t *testing.T) {
	orig := observeDial
	t.Cleanup(func() { observeDial = orig })
	observeDial = func(context.Context, string, map[string]any) (observeSession, error) {
		return &fakeObserveSession{err: errors.New("token=abc")}, nil
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/skills/observe",
		`{"skill_id":"gmail","tool":"list_unread","connection":{"transport":"stdio","command":"npx"}}`, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "abc") {
		t.Fatalf("error body leaked call details: %s", rec.Body.String())
	}
}

func TestSkillObserveDialFailureIsBadGateway(t *testing.T) {
	orig := observeDial
	t.Cleanup(func() { observeDial = orig })
	observeDial = func(context.Context, string, map[string]any) (observeSession, error) {
		return nil, errors.New("secret token=abc")
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/skills/observe",
		`{"skill_id":"gmail","tool":"list_unread","connection":{"transport":"stdio","command":"npx"}}`, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "abc") {
		t.Fatalf("error body leaked dial details: %s", rec.Body.String())
	}
}

func TestSkillObserveRequiresToolAndConnection(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/skills/observe", `{"skill_id":"gmail"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing connection status = %d, want 400", rec.Code)
	}
	rec = doRequest(t, h, http.MethodPost, "/v1/skills/observe",
		`{"skill_id":"gmail","connection":{"transport":"stdio","command":"npx"}}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing tool status = %d, want 400", rec.Code)
	}
}

func TestRuntimeConnectionStripsObserveTool(t *testing.T) {
	got := skills.RuntimeConnection(map[string]any{
		"transport":    "stdio",
		"command":      "npx",
		"observe_tool": "list_unread",
	})
	if _, ok := got["observe_tool"]; ok {
		t.Fatalf("observe_tool survived: %+v", got)
	}
	if got["command"] != "npx" {
		t.Fatalf("command = %v, want npx", got["command"])
	}
}

func TestSkillObserveMethodNotAllowed(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodGet, "/v1/skills/observe", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestSkillObserveJSONRoundTrip(t *testing.T) {
	orig := observeDial
	t.Cleanup(func() { observeDial = orig })
	observeDial = func(context.Context, string, map[string]any) (observeSession, error) {
		return &fakeObserveSession{
			res: &mcp.CallToolResult{
				StructuredContent: map[string]any{
					"messages": []any{map[string]any{"sender": "a@b.com", "subject": "hi"}},
				},
			},
		}, nil
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/skills/observe",
		`{"skill_id":"gmail","tool":"list_unread","connection":{"transport":"http","url":"https://example.test"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body observeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.IsError || !strings.Contains(string(body.Structured), "a@b.com") {
		t.Fatalf("response = %+v", body)
	}
}
