package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/skills"
)

func TestSkillsListEmpty(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/skills", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("status=%d body=%s, want 200 []", rec.Code, rec.Body.String())
	}
}

func TestSkillsEmptyWhenTableNil(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), nil, testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/skills", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("status=%d body=%s, want 200 [] (nil SkillsDeps is not an error for GET)", rec.Code, rec.Body.String())
	}
}

func TestSkillsMethodNotAllowed(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/skills", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// TestSkillCreateAuthoredPromptMaterializes covers the full create path:
// Table.Add + skills.Materialize actually writing SKILL.md to deps.BaseDir -
// not just the Table side, since a skill nobody can --plugin-dir into isn't
// really "created" yet.
func TestSkillCreateAuthoredPromptMaterializes(t *testing.T) {
	deps := testSkillsDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"s1","name":"Hello Skill","description":"d","type":"prompt","source":"authored","content":"# hello\nSKILL_E2E_MARKER"}`
	rec := doRequest(t, h, http.MethodPost, "/v1/skills", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodGet, "/v1/skills", "", nil)
	if !strings.Contains(rec.Body.String(), `"id":"s1"`) {
		t.Fatalf("GET /v1/skills after create = %s, want it to contain the new skill", rec.Body.String())
	}

	content, err := os.ReadFile(filepath.Join(deps.BaseDir, "s1", "SKILL.md"))
	if err != nil {
		t.Fatalf("read materialized SKILL.md: %v", err)
	}
	if !strings.Contains(string(content), "SKILL_E2E_MARKER") {
		t.Fatalf("materialized SKILL.md = %q, want it to contain the marker", content)
	}
}

func TestSkillCreateMCPMaterializesConfigJSON(t *testing.T) {
	deps := testSkillsDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"s2","name":"MCP Tool","description":"d","type":"mcp","source":"authored","connection":{"transport":"stdio","command":"npx","args":["-y","x"]}}`
	rec := doRequest(t, h, http.MethodPost, "/v1/skills", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}

	content, err := os.ReadFile(filepath.Join(deps.BaseDir, "s2", "mcp-config.json"))
	if err != nil {
		t.Fatalf("read materialized mcp-config.json: %v", err)
	}
	if !strings.Contains(string(content), "npx") {
		t.Fatalf("materialized mcp-config.json = %q, want it to contain the command", content)
	}
}

// TestSkillCreateWithMCPPolicyRoundTrips covers OA-02 phase 3's Go side:
// mcp_policy decodes straight off the wire into skills.Skill (no extra
// httpapi wiring needed, same as connection) and comes back unchanged on
// GET - the gateway does not re-validate or reshape it, the dashboard
// backend's mcp-policy.ts already did.
func TestSkillCreateWithMCPPolicyRoundTrips(t *testing.T) {
	deps := testSkillsDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"s3","name":"GitHub RO","description":"d","type":"mcp","source":"authored",` +
		`"connection":{"transport":"stdio","command":"npx","args":[]},` +
		`"mcp_policy":{"version":1,"revision":"r1","servers":{"github":{` +
		`"default":{"effect":"unknown","approval":"prompt"},` +
		`"tools":{"get_file_contents":{"effect":"read","approval":"auto"}}}}}}`
	rec := doRequest(t, h, http.MethodPost, "/v1/skills", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}

	got, ok := deps.Table.Resolve("s3")
	if !ok || got.MCPPolicy == nil {
		t.Fatalf("Resolve(s3).MCPPolicy = %+v, ok=%v, want a populated policy", got.MCPPolicy, ok)
	}
	if got.MCPPolicy.Revision != "r1" {
		t.Fatalf("MCPPolicy.Revision = %q, want %q", got.MCPPolicy.Revision, "r1")
	}
	rule := got.MCPPolicy.Servers["github"].Tools["get_file_contents"]
	if rule.Effect != "read" || rule.Approval != "auto" {
		t.Fatalf("github.get_file_contents rule = %+v, want effect=read approval=auto", rule)
	}

	rec = doRequest(t, h, http.MethodGet, "/v1/skills", "", nil)
	if !strings.Contains(rec.Body.String(), `"mcp_policy"`) {
		t.Fatalf("GET /v1/skills = %s, want it to include mcp_policy", rec.Body.String())
	}
}

// TestSkillCreateWithoutMCPPolicyStaysNil covers the null default: an
// mcp skill with no mcp_policy in the wire body must decode to a nil
// MCPPolicy, not a zero-value struct, so a nil check is what the future
// Gate classifier's "unknown/prompt" default actually branches on.
func TestSkillCreateWithoutMCPPolicyStaysNil(t *testing.T) {
	deps := testSkillsDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"s4","name":"No Policy","description":"d","type":"mcp","source":"authored","connection":{"transport":"stdio","command":"npx","args":[]}}`
	rec := doRequest(t, h, http.MethodPost, "/v1/skills", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}

	got, ok := deps.Table.Resolve("s4")
	if !ok || got.MCPPolicy != nil {
		t.Fatalf("Resolve(s4).MCPPolicy = %+v, ok=%v, want nil", got.MCPPolicy, ok)
	}
}

func TestSkillCreateDuplicate(t *testing.T) {
	deps := testSkillsDeps(t)
	if err := deps.Table.Add(skills.Skill{ID: "s1", Name: "X", Type: "prompt", Source: "authored", Content: "x"}); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"s1","name":"Y","type":"prompt","source":"authored","content":"y"}`
	rec := doRequest(t, h, http.MethodPost, "/v1/skills", body, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
}

func TestSkillCreateInvalidType(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/skills", `{"id":"s1","name":"X","type":"bogus"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (invalid type); body=%s", rec.Code, rec.Body.String())
	}
}

// TestSkillCreateMaterializeFailureKeepsTableEntry: an unreachable GitHub
// repo fails Materialize's clone step - the handler must surface that as a
// 500 (dashboard-backend's gateway_synced correctly stays false) but the
// Table.Add is NOT rolled back, so a later retry (Materialize always wipes+
// rebuilds) can succeed without a second POST.
func TestSkillCreateMaterializeFailureKeepsTableEntry(t *testing.T) {
	deps := testSkillsDeps(t)
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"id":"s1","name":"Bad Repo","type":"prompt","source":"github","repo_url":"` + filepath.Join(t.TempDir(), "nope") + `"}`
	rec := doRequest(t, h, http.MethodPost, "/v1/skills", body, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (bad repo_url); body=%s", rec.Code, rec.Body.String())
	}

	if _, ok := deps.Table.Resolve("s1"); !ok {
		t.Fatal("Table entry should still exist after a materialize failure (not rolled back)")
	}
}

func TestSkillUpdateRematerializes(t *testing.T) {
	deps := testSkillsDeps(t)
	if err := deps.Table.Add(skills.Skill{ID: "s1", Name: "X", Type: "prompt", Source: "authored", Content: "v1"}); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	body := `{"name":"X","type":"prompt","source":"authored","content":"v2"}`
	rec := doRequest(t, h, http.MethodPut, "/v1/skills/s1", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	content, err := os.ReadFile(filepath.Join(deps.BaseDir, "s1", "SKILL.md"))
	if err != nil {
		t.Fatalf("read materialized SKILL.md: %v", err)
	}
	if !strings.Contains(string(content), "name: x") || !strings.Contains(string(content), "v2") || strings.Contains(string(content), "v1") {
		t.Fatalf("materialized SKILL.md = %q, want canonical v2 without stale v1", content)
	}
}

func TestSkillUpdateUnknown(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPut, "/v1/skills/does-not-exist", `{"name":"X","type":"prompt","source":"authored","content":"x"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestSkillDeleteRemovesTableEntryAndMaterializedDir(t *testing.T) {
	deps := testSkillsDeps(t)
	if err := deps.Table.Add(skills.Skill{ID: "s1", Name: "X", Type: "prompt", Source: "authored", Content: "x"}); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	if _, err := skills.Materialize(t.Context(), skills.Skill{ID: "s1", Type: "prompt", Source: "authored", Content: "x"}, deps.BaseDir); err != nil {
		t.Fatalf("seed Materialize: %v", err)
	}
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), deps, testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/skills/s1", "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}

	if _, ok := deps.Table.Resolve("s1"); ok {
		t.Fatal("Table entry should be gone after delete")
	}
	if _, err := os.Stat(filepath.Join(deps.BaseDir, "s1")); !os.IsNotExist(err) {
		t.Fatalf("materialized dir should be removed after delete, stat err = %v", err)
	}
}

func TestSkillDeleteUnknown(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/skills/does-not-exist", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

// TestSkillTestConnection covers M3 spec 3c's "doğrula" step / 3a's
// per-skill "bağlı" signal - real commands and a real TCP listener, not
// mocks (environment.LiveReachable's own tests already cover the
// stdio/http branching in detail, this just proves the HTTP wiring).
func TestSkillTestConnectionReal(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/skills/test-connection",
		`{"connection":{"transport":"stdio","command":"sh"}}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"connected":true`) {
		t.Fatalf("body = %s, want connected:true for a real command (sh)", rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodPost, "/v1/skills/test-connection",
		`{"connection":{"transport":"stdio","command":"amadeus-definitely-not-a-real-command-xyz"}}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"connected":false`) {
		t.Fatalf("status=%d body=%s, want 200 connected:false for a nonexistent command", rec.Code, rec.Body.String())
	}
}

func TestSkillTestConnectionMissingConnectionIsBadRequest(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/skills/test-connection", `{}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestSkillTestConnectionMethodNotAllowed(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/skills/test-connection", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// TestSkillTestConnectionLiteralRouteShadowsTheIDWildcard documents a real,
// accepted edge case: Go 1.22+ ServeMux treats a literal path segment as
// more specific than "{id}" in the same position, so the literal
// "/v1/skills/test-connection" registration wins for EVERY method, not just
// POST. A skill whose id happens to be "test-connection" would be
// unreachable via PUT/DELETE /v1/skills/{id} - reserved, matches how
// "github/detect" already reserves that id shape on the dashboard-backend
// side (skills.controller.ts's own "static before dynamic" comment).
func TestSkillTestConnectionLiteralRouteShadowsTheIDWildcard(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodDelete, "/v1/skills/test-connection", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /v1/skills/test-connection status = %d, want 405 (literal route only allows POST, wildcard never reached)", rec.Code)
	}
}

func TestSkillWriteEndpointsErrorWhenTableNil(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), testAgentsTable(t), testRoomsDeps(t), nil, testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/skills", `{"id":"s1","name":"X","type":"prompt","source":"authored","content":"x"}`, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST status = %d, want 500 (no skill table configured); body=%s", rec.Code, rec.Body.String())
	}

	rec = doRequest(t, h, http.MethodPut, "/v1/skills/s1", `{"name":"X"}`, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("PUT status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}
