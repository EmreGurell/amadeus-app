//go:build live

package httpapi

import (
	"strings"
	"testing"
)

// The same path against the local Ollama's OpenAI compatible endpoint:
//
//	go test -tags live ./internal/httpapi/ -run TestLiveOpenAICompatibleAccount -v
func TestLiveOpenAICompatibleAccount(t *testing.T) {
	models, answer := runCompatAccount(t,
		`{"id":"yerel-1","brand":"openai-compat","local":true,"active":true,"base_url":"http://127.0.0.1:11434/v1"}`,
		"yerel-1", "qwen3:8b", "Yalnız şu kelimeyle cevap ver: portakal")
	t.Logf("models: %s", models)
	t.Logf("answer: %s", answer)
	if !strings.Contains(models, `"qwen3:8b"`) || !strings.Contains(strings.ToLower(answer), "portakal") {
		t.Fatal("unexpected")
	}
}
