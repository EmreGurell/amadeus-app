//go:build live

// Live verification against a real Chat Completions server (H3.1b). Defaults
// to the local Ollama's OpenAI-compatible endpoint:
//
//	go test -tags live ./internal/harness/provider/openaicompat/ -run TestLive -v
//
// AMADEUS_COMPAT_PRESET, _BASE_URL, _MODEL and _KEY_FILE (a path, never the key
// itself) point it at another provider. The log carries counts, never the key.
package openaicompat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func liveProvider(t *testing.T) (*Provider, string) {
	t.Helper()
	pre, ok := preset.Named(env("AMADEUS_COMPAT_PRESET", "openai-compat"))
	if !ok {
		t.Fatal("unknown preset")
	}
	url := os.Getenv("AMADEUS_COMPAT_BASE_URL")
	if url == "" && pre.BaseURL == "" {
		url = "http://127.0.0.1:11434/v1"
	}
	key := ""
	if path := os.Getenv("AMADEUS_COMPAT_KEY_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		key = strings.TrimSpace(string(data))
	}
	return New(pre, key, WithBaseURL(url)), env("AMADEUS_COMPAT_MODEL", "qwen3:8b")
}

// counting notes what each request got back.
type counting struct {
	*Provider
	t *testing.T
}

func (c counting) Complete(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	var thinking, text int
	res, err := c.Provider.Complete(ctx, req, func(e harness.ProviderEvent) {
		switch e.Type {
		case harness.EventThinking:
			thinking++
		case harness.EventText:
			text++
		}
		onEvent(e)
	})
	c.t.Logf("istek: %d ileti, %d araç → %s, %d çağrı, metin parçası %d, düşünme parçası %d, girdi %d, önbellek %d, çıktı %d (hata: %v)",
		len(req.Messages), len(req.Tools), res.StopReason, len(res.ToolCalls), text, thinking,
		res.InputTokens, res.CacheReadInputTokens, res.OutputTokens, err)
	return res, err
}

// TestLiveToolLoop: the model calls a tool, sees its result and answers from
// it. The word is not in the prompt, so a right answer needs the file. The
// prompt spells the path out: with an open prompt qwen3:8b called Read with
// "/not.txt" in 3 of the 4 runs whose calls were logged (2026-11-24) and
// usually reported the tool's not_found, which is not what this test measures.
func TestLiveToolLoop(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "not.txt"), []byte("parola: zerdali-417\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, model := liveProvider(t)
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionSession, nil
	}))
	loop, err := harness.New(counting{p, t}, tools.NewCoreRegistry(wd),
		harness.WithGate(gate), harness.WithModel(model), harness.WithMaxTurns(8),
		harness.WithSystemPrompt("Sen bir asistansın. Dosyaları araçlarla okursun, tahmin etmezsin."))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	var answer strings.Builder
	res, err := loop.Run(ctx, harness.RunRequest{SessionID: "live-compat", Prompt: "Çalışma dizinindeki not.txt dosyasını oku (yol: \"not.txt\", başında / yok) ve içindeki parolayı bana aynen yaz."},
		func(e router.StreamEvent) {
			if e.Type == "text" {
				answer.WriteString(e.Delta)
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sonuç: %s; girdi %d, çıktı %d", res.Describe(), res.InputTokens, res.OutputTokens)
	// What was asked of the tools and what came back: a wrong answer is the
	// model's when these are what the server sent and the tool said.
	for _, m := range res.Messages {
		for _, c := range m.ToolCalls {
			t.Logf("çağrı %s %s", c.Name, c.Input)
		}
		if m.Role == harness.RoleTool {
			t.Logf("sonuç (hata %v): %.120q", m.IsError, m.Content)
		}
	}
	if res.ToolCalls < 1 || res.Turns < 2 {
		t.Errorf("turns %d, tool calls %d: no tool loop happened", res.Turns, res.ToolCalls)
	}
	if !strings.Contains(answer.String(), "zerdali-417") {
		t.Errorf("answer does not carry the file's word: %q", answer.String())
	}
	if res.InputTokens == 0 || res.OutputTokens == 0 {
		t.Error("no usage reported")
	}
}
