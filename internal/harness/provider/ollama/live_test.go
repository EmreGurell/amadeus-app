//go:build live

// Live end-to-end verification against a real Ollama server (Amadeus#20,
// Adım 7). Excluded from the normal test run by the `live` build tag, because
// it needs a running server and a pulled model:
//
//	ollama serve            # if it is not already running
//	ollama pull qwen3:8b
//	go test -tags live ./internal/harness/provider/ollama/ -run TestLive -v
//
// This is the step's acceptance criteria expressed as code, so it can be
// re-run after any change to the loop rather than being a one-off session
// someone has to remember.
package ollama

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

const liveModel = "qwen3:8b"

// TestLiveToolLoop drives a real model through a real task and checks the four
// things Amadeus#20 requires of this step: a multi-turn loop, tool calls
// passing the approval gate, receipts recording them, and a filesystem change
// that actually happened.
func TestLiveToolLoop(t *testing.T) {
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

	// Record every decision the gate makes, approving writes and commands so
	// the run can complete unattended - the approval PATH is what is under
	// test here, not a human's answer.
	var (
		asked     []string
		receiptsD = t.TempDir()
	)
	gate := approval.NewGate(
		approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
			asked = append(asked, strings.Join(req.Signatures, ","))
			t.Logf("onay istendi: %s (%s)", req.Summary, req.Risk)
			return approval.DecisionSession, nil
		}),
		approval.WithAudit(filepath.Join(receiptsD, "approvals.jsonl")),
	)

	writer := receipt.NewWriter(receiptsD)
	loop, err := harness.New(
		New(WithThinking(false)), // thinking off: a small model spends a lot of its budget there
		registry,
		harness.WithGate(gate),
		harness.WithReceipts(writer),
		harness.WithModel(liveModel),
		harness.WithMaxTurns(12),
		harness.WithSystemPrompt(
			"Sen bir kodlama asistanısın. Araçları kullanarak görevi tamamla. "+
				"Her adımda tek bir araç çağır. İş bitince kısaca sonucu yaz."),
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	var events []router.StreamEvent
	res, err := loop.Run(ctx, harness.RunRequest{
		SessionID: "live-1",
		AgentID:   "crook",
		AccountID: "ollama-qwen3-8b",
		Brand:     "ollama",
		Prompt: "notlar.txt dosyasını oku. İçindeki 'eski' kelimesini 'yeni' ile değiştir. " +
			"Sonra `cat notlar.txt` komutunu çalıştırıp değişikliği doğrula.",
	}, func(e router.StreamEvent) { events = append(events, e) })

	if err != nil {
		t.Fatalf("Run: %v (events: %d)", err, len(events))
	}
	t.Logf("sonuç: %s", res.Describe())

	// (a) a real loop, not a one-shot call - the exact thing Faz 4 lacked when
	// its orchestrator failed.
	//
	// The criterion is "the provider was called again WITH tool results",
	// which is what makes this a loop. An earlier version of this test
	// demanded three turns, assuming one tool per turn; the first live run
	// showed qwen3 asking for all three tools in a single turn and answering
	// in the second. That is a better outcome, not a worse one, and the
	// assertion was measuring the model's batching style rather than the
	// loop's existence.
	if res.Turns < 2 {
		t.Errorf("Turns = %d, want at least 2 - one turn means no results were ever fed back", res.Turns)
	}
	if res.ToolCalls < 2 {
		t.Errorf("ToolCalls = %d, want at least 2 (read, then modify)", res.ToolCalls)
	}
	// Tool results reaching the model is the loop's defining property, so it
	// is asserted directly rather than inferred from the turn count.
	var sawToolResult bool
	for _, m := range res.Messages {
		if m.Role == harness.RoleTool && m.Content != "" {
			sawToolResult = true
		}
	}
	if !sawToolResult {
		t.Error("no tool result was fed back into the conversation")
	}

	// (b) writes and commands went through the gate.
	if len(asked) == 0 {
		t.Error("the approval gate was never consulted")
	}
	t.Logf("onay imzaları: %v", asked)

	// (c) receipts recorded what the agent did.
	entries, err := os.ReadDir(receiptsD)
	if err != nil {
		t.Fatal(err)
	}
	var receiptFile string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "receipts-") {
			receiptFile = filepath.Join(receiptsD, e.Name())
		}
	}
	if receiptFile == "" {
		t.Fatal("no receipt file written")
	}
	data, err := os.ReadFile(receiptFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"result":"tool_call"`) {
		t.Errorf("receipts have no tool_call lines:\n%s", data)
	}

	// (d) the filesystem actually changed. This is the check that separates
	// "the model said it did it" from "it did it" - Faz 4's failing side
	// described its work convincingly and changed zero files.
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
