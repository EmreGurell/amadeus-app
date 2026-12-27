package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `amadeus chat` drives a Chat Completions account from accounts.yaml alone
// (H3.1b): the key from the secrets dir, a tool turn, the answer.
func TestChatRunsOnAnOpenAICompatibleAccount(t *testing.T) {
	var requests []map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		requests = append(requests, body)
		if len(requests) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"Read","arguments":"{\"path\":\"not.txt\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"dosyada portakal yazıyor"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":3}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	env := newChatEnv(t, "http://127.0.0.1:1")
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(env.home, "accounts.yaml", `accounts:
  - id: or-1
    brand: openrouter
    auth: api-key
    secret_ref: or.txt
    base_url: `+srv.URL+`/v1
    model: vendor/model
    active: true
`)
	write(env.home, "agents.yaml", "agents:\n  - id: hera\n    name: Hera\n    brand: openrouter\n")
	secrets := t.TempDir()
	write(secrets, "or.txt", "sk-deneme-123\n")
	write(env.workDir, "not.txt", "portakal\n")

	out, errOut, err := env.run(t, "", "-secrets-dir", secrets, "-p", "not.txt'de ne yazıyor?")
	if err != nil {
		t.Fatalf("runChat: %v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(out, "portakal yazıyor") || auth != "Bearer sk-deneme-123" || len(requests) != 2 {
		t.Fatalf("%d istek, Authorization %q\n%s", len(requests), auth, out)
	}
	if strings.Contains(out+errOut, "sk-deneme-123") {
		t.Error("anahtar ekrana yazıldı")
	}
	second, _ := json.Marshal(requests[1]["messages"])
	if !strings.Contains(string(second), `"tool_call_id":"c1"`) || !strings.Contains(string(second), "portakal") {
		t.Errorf("araç sonucu modele dönmedi: %s", second)
	}
}
