package requestlog

import (
	"bytes"
	"context"
	"testing"

	"amadeus/internal/harness"
)

// H2.9e: Message.Summary survives the request log, and a message without it
// encodes exactly as before the field existed.
func TestSummaryRoundTripsAndIsAbsentWhenFalse(t *testing.T) {
	s := openMem(t)
	want := baseRequest(append([]harness.Message{{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] ...", Summary: true}}, conversation(1)...))
	record(t, s, "s1", 1, want)
	got, err := s.Reconstruct(context.Background(), "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "summary", got, want)
	if !got.Messages[0].Summary {
		t.Fatal("Summary lost in the log")
	}

	plain, err := encodeMessage(harness.Message{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] ..."})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, []byte(`{"role":"user","content":"[Amadeus bağlam özeti] ..."}`)) {
		t.Fatalf("plain message = %s", plain)
	}
}
