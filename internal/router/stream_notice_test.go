package router

import "testing"

// The gateway's own line before the CLI runs is no answer: another account can
// still take the turn (a usage limit right after it).
func TestNoticeIsNotResponseContent(t *testing.T) {
	var seen []string
	out := newStreamOut(func(e StreamEvent) { seen = append(seen, e.Type) })
	out.executorEvent(StreamEvent{Type: "notice", Message: "x"})
	if out.hasEvent() || len(seen) != 1 {
		t.Fatalf("hasEvent=%v seen=%v", out.hasEvent(), seen)
	}
	out.executorEvent(StreamEvent{Type: "text", Delta: "a"})
	if !out.hasEvent() {
		t.Fatal("text did not count as response content")
	}
}
