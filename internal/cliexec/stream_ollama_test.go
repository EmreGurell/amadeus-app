package cliexec

import (
	"slices"
	"testing"
)

func TestOllamaStreamArgs_IncludesHidethinking(t *testing.T) {
	// Without --hidethinking, reasoning models stream raw chain-of-thought
	// as if it were the answer - confirmed live 2026-08-24 (see package doc).
	args := OllamaStreamArgs("qwen3:8b", "hello")
	if !slices.Contains(args, "--hidethinking") {
		t.Errorf("expected --hidethinking in args, got %v", args)
	}
	if !slices.Contains(args, "qwen3:8b") || !slices.Contains(args, "hello") {
		t.Errorf("expected model and prompt in args, got %v", args)
	}
}

func TestOllamaTextEvent(t *testing.T) {
	e := OllamaTextEvent([]byte("hi"))
	if e.Type != "text" || e.Delta != "hi" {
		t.Errorf("unexpected event: %+v", e)
	}
}

func TestOllamaDoneEvent_NoSessionOrCost(t *testing.T) {
	e := OllamaDoneEvent()
	if e.Type != "done" {
		t.Errorf("unexpected type: %q", e.Type)
	}
	if e.CLISessionID != "" {
		t.Errorf("expected empty CLISessionID (ollama has no resume concept), got %q", e.CLISessionID)
	}
	if e.CostUSD != nil {
		t.Errorf("expected nil CostUSD (Amadeus#14: not tracked for local models), got %v", e.CostUSD)
	}
}

func TestOllamaErrorEvent(t *testing.T) {
	e := OllamaErrorEvent("model not found")
	if e.Type != "error" || e.Message != "model not found" {
		t.Errorf("unexpected event: %+v", e)
	}
}
