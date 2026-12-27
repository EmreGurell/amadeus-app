package approval

import (
	"testing"

	"amadeus/internal/harness/memory"
)

// H4.1c: in a read-only memory view (memory.write_policy none) the gate does
// not ask about a Memory write - the tool and the store refuse it, so a card
// would ask the person to approve something that cannot happen. Out of a
// read-only view the same call is a write that asks.
func TestReadOnlyMemoryViewAsksNothing(t *testing.T) {
	calls := []string{
		`{"action":"add","scope":"shared","content":"x"}`,
		`{"action":"write","content":"x"}`,
		`{"action":"replace","scope":"agent","old_text":"a","new_text":"b"}`,
		`{"action":"remove","scope":"project","old_text":"a"}`,
		`{"action":"bilinmeyen"}`,
	}
	readOnly := memory.View{AgentID: "salt", ProjectID: 2, ReadOnly: true}
	writable := memory.View{AgentID: "salt", ProjectID: 2}
	for _, input := range calls {
		if req := ClassifyIn(memoryCall(input), readOnly); req.NeedsApproval() {
			t.Fatalf("read-only %s: risk %s, signatures %v", input, req.Risk, req.Signatures)
		}
		if req := ClassifyIn(memoryCall(input), writable); !req.NeedsApproval() {
			t.Fatalf("writable %s: needs no approval", input)
		}
		gate := NewGate(nil, WithMemoryView(readOnly))
		if _, ask := gate.WouldAsk(memoryCall(input)); ask {
			t.Fatalf("read-only gate would ask for %s", input)
		}
	}
}
