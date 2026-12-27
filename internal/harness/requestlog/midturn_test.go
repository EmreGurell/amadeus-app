package requestlog

import (
	"bytes"
	"context"
	"testing"

	"amadeus/internal/harness"
)

// H2.8a: Message.MidTurn survives the request log, and a message without it
// encodes exactly as before the field existed.
func TestMidTurnRoundTripsAndIsAbsentWhenFalse(t *testing.T) {
	s := openMem(t)
	want := baseRequest(append(conversation(1), harness.Message{Role: harness.RoleUser, Content: "dur", MidTurn: true}))
	record(t, s, "s1", 1, want)
	got, err := s.Reconstruct(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "mid-turn", got, want)

	plain, err := encodeMessage(harness.Message{Role: harness.RoleUser, Content: "dur"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, []byte(`{"role":"user","content":"dur"}`)) {
		t.Fatalf("plain message = %s", plain)
	}
}
