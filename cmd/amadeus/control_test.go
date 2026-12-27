package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func controlEnv(t *testing.T, api, gateway string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AMADEUS_API_URL", api)
	t.Setenv("AMADEUS_GATEWAY_URL", gateway)
	t.Setenv("AMADEUS_TASKS_TOKEN", "tasks-secret")
	t.Setenv("AMADEUS_REVIEWER_TOKEN", "reviewer-secret")
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "gateway-secret")
}

func TestControlConfigUsesRuntimeAndKeychainWithoutSecretFlags(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.json")
	if err := os.WriteFile(path, []byte(`{
      "AMADEUS_TASKS_VPS_URL":"https://api.example.test",
      "AMADEUS_GATEWAY_URL":"https://gateway.example.test",
      "AMADEUS_TASKS_TOKEN_KEYCHAIN_SERVICE":"tasks-service",
      "AMADEUS_REVIEWER_TOKEN_KEYCHAIN_SERVICE":"reviewer-service",
      "AMADEUS_GATEWAY_TOKEN_KEYCHAIN_SERVICE":"gateway-service"
    }`), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{"tasks-service": "t", "reviewer-service": "r", "gateway-service": "g"}
	cfg, err := loadControlConfigFrom(path, func(string) string { return "" }, func(service string) (string, error) {
		return secrets[service], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.apiURL != "https://api.example.test" || cfg.tasksToken != "t" || cfg.reviewerToken != "r" || cfg.gatewayToken != "g" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestControlRejectsPlainHTTPOutsideLoopback(t *testing.T) {
	_, err := secureControlBaseURL("http://example.com")
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("err = %v", err)
	}
	for _, raw := range []string{"http://127.0.0.1:3100", "http://[::1]:8080", "https://example.com"} {
		if _, err := secureControlBaseURL(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestControlStatusAndListsUseTheExistingAuthenticatedAPIs(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tasks-secret" {
			t.Errorf("api auth = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, "Amadeus Dashboard API")
		case "/tasks":
			if r.URL.Query().Get("status") != "paused" {
				t.Errorf("status query = %q", r.URL.RawQuery)
			}
			io.WriteString(w, `[{"id":23,"prompt":"incele","status":"paused","runner":"server","updated_at":"2026-09-09T01:00:00.000Z"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gateway-secret" {
			t.Errorf("gateway auth = %q", r.Header.Get("Authorization"))
		}
		io.WriteString(w, `[{"id":"amadeus","name":"Amadeus","brand":"claude","engine":"bridge","running":[]}]`)
	}))
	defer gateway.Close()
	controlEnv(t, api.URL, gateway.URL)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"status"}, "dashboard\tsağlıklı"},
		{[]string{"agents"}, "Amadeus"},
		{[]string{"tasks", "--status", "paused"}, "TSK-023"},
	} {
		out, _, err := runArgs(t, tc.args...)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%v output = %q, want %q", tc.args, out, tc.want)
		}
	}
}

func TestControlTaskCreateAndCancel(t *testing.T) {
	var created map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tasks-secret" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/tasks":
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Fatal(err)
			}
			io.WriteString(w, `{"id":24,"prompt":"iş","status":"pending","runner":"server"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/tasks/24/cancel":
			io.WriteString(w, `{"id":24,"prompt":"iş","status":"error","runner":"server"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }))
	defer gateway.Close()
	controlEnv(t, api.URL, gateway.URL)

	out, _, err := runArgs(t, "task", "create", "-p", "iş", "-agent", "amadeus", "-pre-approve", "Bash:go test")
	if err != nil || !strings.Contains(out, "TSK-024 oluşturuldu") {
		t.Fatalf("create out=%q err=%v", out, err)
	}
	if created["agent_id"] != "amadeus" || created["runner"] != "desktop" {
		t.Fatalf("body = %#v", created)
	}
	if _, _, err := runArgs(t, "task", "cancel", "24"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("cancel confirmation err = %v", err)
	}
	out, _, err = runArgs(t, "task", "cancel", "TSK-024", "--yes")
	if err != nil || !strings.Contains(out, "iptal edildi") {
		t.Fatalf("cancel out=%q err=%v", out, err)
	}
}

func TestControlReviewFetchesCurrentVersionAndUsesReviewerToken(t *testing.T) {
	const updated = "2026-09-09T01:00:00.000Z"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/tasks/23":
			if r.Header.Get("Authorization") != "Bearer tasks-secret" {
				t.Errorf("read auth = %q", r.Header.Get("Authorization"))
			}
			io.WriteString(w, `{"id":23,"prompt":"iş","status":"paused","runner":"server","updated_at":"`+updated+`"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/tasks/23/review":
			if r.Header.Get("Authorization") != "Bearer reviewer-secret" {
				t.Errorf("review auth = %q", r.Header.Get("Authorization"))
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["accepted"] != false || body["evidence"] != "kanıt" || body["expected_updated_at"] != updated {
				t.Errorf("review body = %#v", body)
			}
			io.WriteString(w, `{"id":23,"prompt":"iş","status":"error","runner":"server","updated_at":"`+updated+`"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }))
	defer gateway.Close()
	controlEnv(t, api.URL, gateway.URL)

	out, _, err := runArgs(t, "task", "review", "23", "--reject", "-evidence", "kanıt")
	if err != nil || !strings.Contains(out, "reddedildi") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestControlApprovalsAndDecisionUseGateway(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer api.Close()
	var decision string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gateway-secret" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/harness/sessions":
			io.WriteString(w, `{"sessions":[{"session_id":"s1","approval_id":"ap-1","engine":"native","agent_id":"amadeus","tool":"bash","risk":"medium","summary":"go test"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/harness/approvals/ap-1":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			decision = body["decision"]
			io.WriteString(w, `{"approval_id":"ap-1","decision":"once","resumed":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	controlEnv(t, api.URL, gateway.URL)

	out, _, err := runArgs(t, "approvals")
	if err != nil || !strings.Contains(out, "ap-1") {
		t.Fatalf("list out=%q err=%v", out, err)
	}
	out, _, err = runArgs(t, "approve", "ap-1", "-decision", "once")
	if err != nil || decision != "once" || !strings.Contains(out, "ap-1 → once") {
		t.Fatalf("decision=%q out=%q err=%v", decision, out, err)
	}
}

func TestControlJSONIsMachineReadable(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"id":23,"prompt":"iş","status":"paused","runner":"server","updated_at":"now"}]`)
	}))
	defer api.Close()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }))
	defer gateway.Close()
	controlEnv(t, api.URL, gateway.URL)

	out, _, err := runArgs(t, "tasks", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var decoded []controlTask
	if err := json.Unmarshal([]byte(out), &decoded); err != nil || len(decoded) != 1 || decoded[0].ID != 23 {
		t.Fatalf("json=%q decoded=%+v err=%v", out, decoded, err)
	}
}

func TestControlContextCancellationReachesHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := controlRequest(ctx, http.DefaultClient, "http://127.0.0.1:1", "", http.MethodGet, "/", nil)
	if err == nil {
		t.Fatal("cancelled request succeeded")
	}
}

func TestAgentProcessCannotAnswerApprovalsOrReviews(t *testing.T) {
	agent := func(string) string { return "sess-A" }
	human := func(string) string { return "" }
	for _, c := range []struct {
		cmd  string
		args []string
	}{{"approve", []string{"ap-1", "-decision", "once"}}, {"task", []string{"review", "3", "--accept"}}} {
		if err := refuseAgentDecision(agent, c.cmd, c.args); err == nil {
			t.Fatalf("%s %v allowed inside an agent session", c.cmd, c.args)
		}
		if err := refuseAgentDecision(human, c.cmd, c.args); err != nil {
			t.Fatalf("%s refused for a human: %v", c.cmd, err)
		}
	}
	if err := refuseAgentDecision(agent, "task", []string{"show", "3"}); err != nil {
		t.Fatalf("read command refused: %v", err)
	}
}

func TestAgentProcessCannotPreApproveOrCancelTasks(t *testing.T) {
	agent := func(string) string { return "sess-A" }
	human := func(string) string { return "" }
	for _, args := range [][]string{
		{"create", "-p", "x", "--pre-approve", "Bash:go test"},
		{"create", "-p", "x", "-pre-approve=bash:go test"},
		{"cancel", "--yes", "3"},
	} {
		if refuseAgentDecision(agent, "task", args) == nil {
			t.Fatalf("task %v allowed inside an agent session", args)
		}
		if err := refuseAgentDecision(human, "task", args); err != nil {
			t.Fatalf("task %v refused for a human: %v", args, err)
		}
	}
	if err := refuseAgentDecision(agent, "task", []string{"create", "-p", "x"}); err != nil {
		t.Fatalf("plain task create refused: %v", err)
	}
}

// `amadeus harness fork` calls the gateway's fork route with the gateway
// token and prints only the new session id; -json gives the whole answer;
// a refusal comes back as the gateway's reason.
func TestControlHarnessForkCallsTheGateway(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) }))
	defer api.Close()
	var bodies []map[string]string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gateway-secret" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/harness/sessions/s-ana/fork":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
			id := body["new_session_id"]
			if id == "" {
				id = "fork-abc"
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"session_id":%q,"forked_from":{"session_id":"s-ana","turn_id":"turn-2"},"messages":4}`, id)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/harness/sessions/s-cli/fork":
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":"oturumun kayıtlı native konuşması yok"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	controlEnv(t, api.URL, gateway.URL)

	out, _, err := runArgs(t, "harness", "fork", "-session", "s-ana")
	if err != nil || out != "fork-abc\n" || len(bodies) != 1 || len(bodies[0]) != 0 {
		t.Fatalf("out=%q err=%v bodies=%v", out, err, bodies)
	}
	out, _, err = runArgs(t, "harness", "fork", "-session", "s-ana", "-turn", "turn-1", "-new-session", "s-dal", "--json")
	if err != nil || bodies[1]["turn_id"] != "turn-1" || bodies[1]["new_session_id"] != "s-dal" {
		t.Fatalf("out=%q err=%v bodies=%v", out, err, bodies)
	}
	var parsed struct {
		SessionID  string `json:"session_id"`
		ForkedFrom struct {
			TurnID string `json:"turn_id"`
		} `json:"forked_from"`
		Messages int `json:"messages"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || parsed.SessionID != "s-dal" || parsed.ForkedFrom.TurnID != "turn-2" || parsed.Messages != 4 {
		t.Fatalf("json out=%q err=%v", out, err)
	}
	if _, _, err := runArgs(t, "harness", "fork", "-session", "s-cli"); err == nil || !strings.Contains(err.Error(), "native konuşması yok") {
		t.Fatalf("refusal err = %v", err)
	}
	if _, _, err := runArgs(t, "harness", "fork"); err == nil || !strings.Contains(err.Error(), "-session") {
		t.Fatalf("missing session err = %v", err)
	}
	if _, _, err := runArgs(t, "harness", "list"); err == nil {
		t.Fatal("unknown harness subcommand accepted")
	}
}
