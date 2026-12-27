package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

// runCompatAccount takes one account from nothing to an answer over the HTTP
// surface the app uses: add it, read its models, run a turn of an agent that
// names one of them (H3.1c).
func runCompatAccount(t *testing.T, account, accountID, model, prompt string) (models, answer string) {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1", WithSecretsDir(t.TempDir()))
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "kirke", Name: "Kirke", Brand: "openai-compat", Engine: agents.EngineNative, AccountID: accountID, Model: model}); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, http.MethodPost, "/v1/accounts", account); rec.Code != http.StatusCreated {
		t.Fatalf("account: %d %s", rec.Code, rec.Body.String())
	}
	rec := f.do(t, http.MethodGet, "/v1/models?brand=openai-compat&account_id="+accountID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("models: %d %s", rec.Code, rec.Body.String())
	}
	models = rec.Body.String()
	body := fmt.Sprintf(`{"prompt":%q,"session_id":"compat-1","agent_id":"kirke","workdir":%q}`, prompt, f.workDir)
	rec = f.do(t, http.MethodPost, "/v1/harness/stream", body)
	events := decodeEvents(t, rec.Body.String())
	if rec.Code != http.StatusOK || len(eventsOfType(events, "done")) != 1 {
		t.Fatalf("turn: %d %s", rec.Code, rec.Body.String())
	}
	for _, ev := range eventsOfType(events, "text") {
		answer += ev.Delta
	}
	return models, answer
}

func TestOpenAICompatibleAccountFromFormToTurn(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"vendor/m"}]}`)
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			asked = string(body)
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"tamam"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	models, answer := runCompatAccount(t, `{"id":"yerel-1","brand":"openai-compat","local":true,"active":true,"base_url":"`+srv.URL+`/v1/chat/completions"}`, "yerel-1", "vendor/m", "selam")
	if !strings.Contains(models, `"vendor/m"`) || answer != "tamam" || !strings.Contains(asked, `"model":"vendor/m"`) {
		t.Fatalf("models %s, answer %q, asked %.200s", models, answer, asked)
	}
}

// A roster that changed an account's URL, however it came to, gets no key sent
// there: not by a turn and not by the model list.
func TestRosterURLGetsNoKey(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.NotFound(w, r)
	}))
	defer srv.Close()
	secrets := t.TempDir()
	f := newHarnessFixture(t, "http://127.0.0.1:1", WithSecretsDir(secrets))
	f.deps.Engine.SecretsDir = secrets
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "kirke", Name: "Kirke", Brand: "openai-compat", Engine: agents.EngineNative, AccountID: "oc-1", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, http.MethodPost, "/v1/accounts", `{"id":"oc-1","brand":"openai-compat","auth":"api-key","api_key":"sk-gizli","active":true,"base_url":"https://llm.example/v1"}`); rec.Code != http.StatusCreated {
		t.Fatalf("account: %d %s", rec.Code, rec.Body.String())
	}
	table := f.deps.Engine.Accounts
	moved, _ := table.Resolve("oc-1")
	moved.BaseURL = srv.URL + "/v1"
	if err := table.ReplaceAll([]accounts.Account{moved}); err != nil {
		t.Fatal(err)
	}
	turn := f.do(t, http.MethodPost, "/v1/harness/stream", fmt.Sprintf(`{"prompt":"selam","session_id":"oc-1","agent_id":"kirke","workdir":%q}`, f.workDir))
	models := f.do(t, http.MethodGet, "/v1/models?brand=openai-compat&account_id=oc-1", "")
	for name, rec := range map[string]*httptest.ResponseRecorder{"turn": turn, "models": models} {
		text := rec.Body.String()
		if !strings.Contains(text, "anahtarı yeniden girin") || strings.Contains(text, "gizli") || strings.Contains(text, srv.URL) || strings.Contains(text, secrets) {
			t.Errorf("%s: %d %s", name, rec.Code, text)
		}
	}
	if models.Code != http.StatusBadGateway || requests != 0 {
		t.Fatalf("models %d, %d requests", models.Code, requests)
	}
}
