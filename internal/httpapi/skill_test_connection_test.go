package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/skills"
)

// A saved key reaches the client as a placeholder: the test uses the real one,
// for the saved address only.
func TestSkillTestConnectionUsesTheSavedKey(t *testing.T) {
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	table := skills.New()
	if err := table.Add(skills.Skill{ID: "s1", Name: "S", Type: "mcp", Connection: map[string]any{"transport": "http", "url": srv.URL, "bearer_token_env": "gercek"}}); err != nil {
		t.Fatal(err)
	}
	deps := &SkillsDeps{Table: table}
	ask := func(body string) string {
		keys = nil
		rec := httptest.NewRecorder()
		handleSkillTestConnection(rec, httptest.NewRequest(http.MethodPost, "/v1/skills/test-connection", strings.NewReader(body)), deps)
		return strings.TrimSpace(rec.Body.String())
	}
	if got := ask(`{"skill_id":"s1","connection":{"transport":"http","url":"` + srv.URL + `","bearer_token_env":"$SECRET:bearer_token"}}`); got != `{"connected":false,"reason":"denied"}` || len(keys) == 0 || keys[0] != "Bearer gercek" {
		t.Fatalf("saved: %s, keys %v", got, keys)
	}
	// Another address never gets the saved key, nor the placeholder.
	if got := ask(`{"skill_id":"s1","connection":{"transport":"http","url":"` + srv.URL + `/x","bearer_token_env":"$SECRET:bearer_token"}}`); got != `{"connected":true}` || len(keys) != 0 {
		t.Fatalf("other address: %s, keys %v", got, keys)
	}
	if got := ask(`{"connection":{"transport":"http","url":"` + srv.URL + `","bearer_token_env":"yeni"}}`); !strings.Contains(got, "denied") || keys[0] != "Bearer yeni" {
		t.Fatalf("new key: %s, keys %v", got, keys)
	}
}

// A program is started only for the person connecting it, never for a status check.
func TestSkillTestConnectionStartsAProgramOnlyWhenAsked(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	program := filepath.Join(dir, "server")
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch "+mark+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ask := func(rest string) string {
		rec := httptest.NewRecorder()
		handleSkillTestConnection(rec, httptest.NewRequest(http.MethodPost, "/v1/skills/test-connection", strings.NewReader(`{"connection":{"transport":"stdio","command":"`+program+`"}`+rest+`}`)), &SkillsDeps{})
		return strings.TrimSpace(rec.Body.String())
	}
	if got := ask(""); got != `{"connected":true}` {
		t.Fatal(got)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a status check ran the program")
	}
	if got := ask(`,"start":true`); got != `{"connected":false,"reason":"failed"}` {
		t.Fatal(got)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal("the program was not started")
	}
}
