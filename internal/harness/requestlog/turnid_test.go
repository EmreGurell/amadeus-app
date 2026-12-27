package requestlog

import (
	"bytes"
	"context"
	"testing"

	"amadeus/internal/harness"
)

// N39: Message.TurnID survives the request log, and a message without it
// encodes exactly as before the field existed.
func TestTurnIDRoundTripsAndIsAbsentWhenEmpty(t *testing.T) {
	s := openMem(t)
	want := baseRequest(append(conversation(1),
		harness.Message{Role: harness.RoleUser, Content: "dur", TurnID: "turn-1"},
		harness.Message{Role: harness.RoleTool, Content: "ok", ToolCallID: "c1", TurnID: "turn-1", TurnEnd: &harness.TurnEnd{Stop: "tur sınırına ulaşıldı (1)"}}))
	record(t, s, "s1", 1, want)
	got, err := s.Reconstruct(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "turn id", got, want)

	marked, err := encodeMessage(harness.Message{Role: harness.RoleUser, Content: "dur", TurnID: "turn-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(marked, []byte(`{"role":"user","content":"dur","turn_id":"turn-1"}`)) {
		t.Fatalf("marked message = %s", marked)
	}
}

// N39: Message.TurnEnd survives the request log with every field, nil stays
// nil (a message without it encodes exactly as before the field existed) and
// a cost of zero stays a known zero.
func TestTurnEndRoundTripsAndIsAbsentWhenNil(t *testing.T) {
	s := openMem(t)
	cost, zero := 0.1234, 0.0
	want := baseRequest(append(conversation(1),
		harness.Message{Role: harness.RoleAssistant, Content: "tamam", TurnID: "turn-1", TurnEnd: &harness.TurnEnd{
			InputTokens: 1, OutputTokens: 2, CacheReadInputTokens: 3, CacheCreationInputTokens: 4,
			CostUSD: &cost, ContextTokens: 5, ContextWindow: 6,
		}},
		harness.Message{Role: harness.RoleAssistant, Content: "yine", TurnID: "turn-2", TurnEnd: &harness.TurnEnd{CostUSD: &zero}},
		harness.Message{Role: harness.RoleAssistant, Content: "boş", TurnID: "turn-3", TurnEnd: &harness.TurnEnd{}},
	))
	record(t, s, "s1", 1, want)
	got, err := s.Reconstruct(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "turn end", got, want)
	n := len(got.Messages)
	if got.Messages[n-2].TurnEnd.CostUSD == nil || got.Messages[n-1].TurnEnd == nil {
		t.Fatalf("zero cost or empty end lost: %+v", got.Messages[n-2:])
	}

	plain, err := encodeMessage(harness.Message{Role: harness.RoleAssistant, Content: "tamam", TurnID: "turn-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, []byte(`{"role":"assistant","content":"tamam","turn_id":"turn-1"}`)) {
		t.Fatalf("message without an end = %s", plain)
	}
}
