package router

import (
	"encoding/json"
	"strings"
	"testing"
)

// The client reads these exact names from done (packages/chat-core
// transcript.ts); an absent pair must mean "unknown", never 0%.
func TestStreamEventDoneContextFieldsOmittedUnlessSet(t *testing.T) {
	bare, err := json.Marshal(StreamEvent{Type: "done", InputTokens: 4})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bare), "context_") {
		t.Fatalf("done without context = %s", bare)
	}
	full, err := json.Marshal(StreamEvent{Type: "done", ContextTokens: 46203, ContextWindow: 200000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(full), `"context_tokens":46203`) || !strings.Contains(string(full), `"context_window":200000`) {
		t.Fatalf("done with context = %s", full)
	}
}
