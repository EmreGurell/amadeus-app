//go:build live

// Live end-to-end verification against the real ChatGPT-subscription backend
// (Amadeus#20, Adım 8). Excluded from the normal run by the `live` tag: it
// spends real plan quota and needs a logged-in Codex home.
//
//	codex login                       # into the account you want to use
//	AMADEUS_CODEX_HOME=~/.amadeus-test/codex-1 \
//	  go test -tags live ./internal/harness/provider/openai/ -run TestLive -v
//
// This step was filed as a bet: the endpoint is not a documented contract. The
// test is what turns that bet into a fact, and it stays runnable so the day
// OpenAI changes something, it fails here rather than in a real session.
package openai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

func liveCredential(t *testing.T) Credential {
	t.Helper()
	home := os.Getenv("AMADEUS_CODEX_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".amadeus-test", "codex-1")
	}
	cred, err := CredentialFromCodexAuth(filepath.Join(home, "auth.json"))
	if err != nil {
		t.Skipf("codex kimliği yok (%s): %v", home, err)
	}
	return cred
}

// TestLiveModelList is the cheap probe: it costs no generation and confirms
// both that the credential works and which model slugs this account may use.
// Run it first when something breaks - a wrong model name is the most likely
// cause and looks nothing like one in the error.
func TestLiveModelList(t *testing.T) {
	models, err := New(liveCredential(t)).Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	t.Logf("bu hesabın kullanabildiği modeller: %v", models)
	if len(models) == 0 {
		t.Fatal("model listesi boş")
	}
}

// TestLiveToolLoop drives the real subscription through a real task: the same
// four checks as the Ollama step, against a provider whose contract is not
// documented.
func TestLiveToolLoop(t *testing.T) {
	cred := liveCredential(t)

	model := os.Getenv("AMADEUS_CODEX_MODEL")
	if model == "" {
		// Cheapest slug seen on this account (2026-09-02). Overridable
		// because the list is account-specific.
		model = "gpt-5.4-mini"
	}

	workdir := t.TempDir()
	target := filepath.Join(workdir, "notlar.txt")
	if err := os.WriteFile(target, []byte("durum: eski\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wd, err := tools.NewWorkdir(workdir)
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewCoreRegistry(wd)

	var asked []string
	receiptsDir := t.TempDir()
	gate := approval.NewGate(
		approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
			asked = append(asked, strings.Join(req.Signatures, ","))
			t.Logf("onay istendi: %s (%s)", req.Summary, req.Risk)
			return approval.DecisionSession, nil
		}),
	)

	loop, err := harness.New(
		New(cred, WithReasoningEffort("none")),
		registry,
		harness.WithGate(gate),
		harness.WithReceipts(receipt.NewWriter(receiptsDir)),
		harness.WithModel(model),
		harness.WithMaxTurns(12),
		harness.WithSystemPrompt(
			"Sen bir kodlama asistanısın. Araçları kullanarak görevi tamamla. "+
				"İş bitince kısaca sonucu yaz."),
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	var events []router.StreamEvent
	res, err := loop.Run(ctx, harness.RunRequest{
		SessionID: "live-codex-1",
		AgentID:   "hades",
		AccountID: "codex-1",
		Brand:     "codex",
		Prompt: "notlar.txt dosyasını oku. İçindeki 'eski' kelimesini 'yeni' ile değiştir. " +
			"Sonra `cat notlar.txt` çalıştırıp doğrula.",
	}, func(e router.StreamEvent) { events = append(events, e) })

	if err != nil {
		t.Fatalf("Run: %v (events: %d)", err, len(events))
	}
	t.Logf("sonuç: %s", res.Describe())
	t.Logf("onay imzaları: %v", asked)

	if res.Turns < 2 {
		t.Errorf("Turns = %d, want at least 2 - one turn means no results were fed back", res.Turns)
	}
	if res.ToolCalls < 2 {
		t.Errorf("ToolCalls = %d, want at least 2", res.ToolCalls)
	}
	if len(asked) == 0 {
		t.Error("the approval gate was never consulted")
	}

	// Usage must be reported, and it must be plan usage: CostUSD stays nil
	// because a subscription has no per-request price.
	if res.InputTokens == 0 {
		t.Error("no token usage reported")
	}
	if res.CostUSD != nil {
		t.Errorf("CostUSD = %v, want nil - this is plan usage, not a metered API call", *res.CostUSD)
	}

	// The check that separates "the model said it did it" from "it did it".
	final, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dosyanın son hali: %q", final)
	if strings.Contains(string(final), "eski") {
		t.Errorf("file still contains 'eski': %q", final)
	}
	if !strings.Contains(string(final), "yeni") {
		t.Errorf("file does not contain 'yeni': %q", final)
	}
}
