package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
)

func allowlistDeps(t *testing.T) (*HarnessDeps, *approval.Allowlist) {
	t.Helper()
	list, err := approval.LoadAllowlist("")
	if err != nil {
		t.Fatal(err)
	}
	for _, grant := range []struct{ agent, signature, summary string }{
		{"reviewer", "Bash:git status", "git status"},
		{"coder", "Bash:go test", "go test ./..."},
		{"", "SendMessage:*", "legacy global"},
	} {
		if err := list.Grant(grant.agent, grant.signature, grant.summary); err != nil {
			t.Fatal(err)
		}
	}
	return &HarnessDeps{Engine: &engine.Deps{Allowlist: list}}, list
}

func doAllowlist(deps *HarnessDeps, method, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handleHarnessAllowlist(rec, httptest.NewRequest(method, "/v1/harness/allowlist?"+query, nil), deps, nil)
	return rec
}

func TestAllowlistListsOwnAndGlobalEntriesOnly(t *testing.T) {
	deps, _ := allowlistDeps(t)

	rec := doAllowlist(deps, http.MethodGet, "agent_id=reviewer")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		Entries []allowlistEntryView `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, entry := range body.Entries {
		got[entry.Signature] = entry.AgentID
	}
	if len(got) != 2 || got["Bash:git status"] != "reviewer" || got["SendMessage:*"] != "" {
		t.Fatalf("entries = %v, want reviewer's own plus the global one and never coder's", got)
	}
}

func TestAllowlistListRequiresAnAgent(t *testing.T) {
	deps, _ := allowlistDeps(t)
	if rec := doAllowlist(deps, http.MethodGet, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestAllowlistRevokeIsExactToAgentAndSignature(t *testing.T) {
	deps, list := allowlistDeps(t)

	rec := doAllowlist(deps, http.MethodDelete, "agent_id=reviewer&signature="+url.QueryEscape("Bash:git status"))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if list.Allows("reviewer", "Bash:git status") {
		t.Fatal("reviewer's grant survived the revoke")
	}
	if !list.Allows("coder", "Bash:go test") {
		t.Fatal("another agent's grant was removed")
	}
	if !list.Allows("reviewer", "SendMessage:*") {
		t.Fatal("the global entry was removed by an agent-scoped revoke")
	}
}

func TestAllowlistRevokesGlobalEntryOnlyWithEmptyAgentID(t *testing.T) {
	deps, list := allowlistDeps(t)

	if rec := doAllowlist(deps, http.MethodDelete, "signature="+url.QueryEscape("SendMessage:*")); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing agent_id: status = %d, want 400", rec.Code)
	}
	if rec := doAllowlist(deps, http.MethodDelete, "agent_id=&signature="+url.QueryEscape("SendMessage:*")); rec.Code != http.StatusNoContent {
		t.Fatalf("global revoke: status = %d, want 204", rec.Code)
	}
	if list.Allows("reviewer", "SendMessage:*") {
		t.Fatal("global entry still allowed")
	}
}

func TestAllowlistRevokeUnknownEntryIs404(t *testing.T) {
	deps, _ := allowlistDeps(t)
	if rec := doAllowlist(deps, http.MethodDelete, "agent_id=reviewer&signature=bash%3Ananana"); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestAllowlistUnavailableAndWrongMethod(t *testing.T) {
	if rec := doAllowlist(&HarnessDeps{}, http.MethodGet, "agent_id=reviewer"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no allowlist: status = %d, want 503", rec.Code)
	}
	deps, _ := allowlistDeps(t)
	if rec := doAllowlist(deps, http.MethodPost, "agent_id=reviewer"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: status = %d, want 405", rec.Code)
	}
}

func TestAllowlistRevokeAlsoClearsCarriedSessionGrants(t *testing.T) {
	deps, _ := allowlistDeps(t)
	deps.rememberSessionGrants("sess-1", []string{"Write:a/*", "Edit:b/*"})

	rec := httptest.NewRecorder()
	handleHarnessAllowlist(rec, httptest.NewRequest(http.MethodDelete, "/v1/harness/allowlist?agent_id=reviewer&signature="+url.QueryEscape("Bash:git status"), nil), deps, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d", rec.Code)
	}

	// The revoked signature is not what was carried, so that session keeps its other grants.
	if got := deps.carriedSessionGrants("sess-1"); len(got) != 2 {
		t.Fatalf("unrelated carried grants = %v, want both kept", got)
	}

	deps.rememberSessionGrants("sess-2", []string{"Bash:git status", "Write:a/*"})
	deps.forgetSessionGrant("Write:a/*")
	for _, session := range []string{"sess-1", "sess-2"} {
		for _, grant := range deps.carriedSessionGrants(session) {
			if grant == "Write:a/*" {
				t.Fatalf("%s still carries the forgotten grant", session)
			}
		}
	}
}

func TestRevokedSessionGrantIsNotHandedBackByARunningTurn(t *testing.T) {
	deps := &HarnessDeps{}
	deps.rememberSessionGrants("sess-1", []string{"Write:a/*"})
	deps.forgetSessionGrant("Write:a/*")

	// A turn that started before the revoke finishes and returns its own copy.
	deps.rememberSessionGrants("sess-1", []string{"Write:a/*", "Edit:b/*"})

	got := deps.carriedSessionGrants("sess-1")
	if len(got) != 1 || got[0] != "Edit:b/*" {
		t.Fatalf("carried = %v, want only Edit:b/*", got)
	}
}

func TestChatSessionRevokeClearsAndBlocksGrants(t *testing.T) {
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &chatSession{grants: map[string]bool{}}
	sessions.records = map[string]*chatSession{"k": rec}
	sessions.grants(rec, []string{"Write:a/*", "Edit:b/*"})

	sessions.forgetGrant("Write:a/*")
	if got := sessions.grants(rec, nil); len(got) != 1 || got[0] != "Edit:b/*" {
		t.Fatalf("after revoke grants = %v, want only Edit:b/*", got)
	}
	// The running turn ends and hands its copy back.
	if got := sessions.grants(rec, []string{"Write:a/*"}); len(got) != 1 {
		t.Fatalf("a revoked grant came back: %v", got)
	}
}
