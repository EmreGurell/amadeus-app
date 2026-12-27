package requestlog

import (
	"bytes"
	"context"
	"testing"

	"amadeus/internal/harness"
)

// Message.Reasoning (H3.1b) survives the request log, and a message without it
// encodes exactly as before the field existed.
func TestReasoningRoundTripsAndIsAbsentWhenEmpty(t *testing.T) {
	s := openMem(t)
	want := baseRequest(append(conversation(1), harness.Message{Role: harness.RoleAssistant, Content: "a", Reasoning: "önce \xff düşün"}))
	record(t, s, "s1", 1, want)
	got, err := s.Reconstruct(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "reasoning", got, want)
	plain, err := encodeMessage(harness.Message{Role: harness.RoleAssistant, Content: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, []byte(`{"role":"assistant","content":"a"}`)) {
		t.Fatalf("plain message = %s", plain)
	}
}
