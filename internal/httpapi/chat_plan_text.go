package httpapi

import (
	"context"
	"strings"
	"sync"
	"time"

	"amadeus/internal/router"
)

// planTextWait is how long the plan question waits for the stream to deliver
// the ExitPlanMode call it refers to; the CLI's question and its stream event
// travel separately.
const planTextWait = 2 * time.Second

// planTextTracker remembers, per ExitPlanMode call of one turn, the assistant
// text written just before it: the text blocks after the last tool result.
// Claude in plan mode sometimes writes its plan as plain text instead of a
// plan file, and the CLI then sends no plan in its question.
type planTextTracker struct {
	mu      sync.Mutex
	blocks  []string
	byCall  map[string]string
	changed chan struct{}
}

func newPlanTextTracker() *planTextTracker {
	return &planTextTracker{byCall: map[string]string{}, changed: make(chan struct{})}
}

func (t *planTextTracker) observe(e router.StreamEvent) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch e.Type {
	case "text":
		if strings.TrimSpace(e.Delta) != "" {
			t.blocks = append(t.blocks, e.Delta)
		}
	case "tool_result":
		t.blocks = nil
	case "tool_use":
		if e.Tool == "ExitPlanMode" && e.CallID != "" {
			t.byCall[e.CallID] = strings.TrimSpace(strings.Join(t.blocks, "\n\n"))
			close(t.changed)
			t.changed = make(chan struct{})
		}
	}
}

// textBefore is the text written before the ExitPlanMode call callID, waiting
// briefly for its event; "" when there is none.
func (t *planTextTracker) textBefore(ctx context.Context, callID string) string {
	if t == nil || callID == "" {
		return ""
	}
	timeout := time.NewTimer(planTextWait)
	defer timeout.Stop()
	for {
		t.mu.Lock()
		text, ok := t.byCall[callID]
		changed := t.changed
		t.mu.Unlock()
		if ok {
			return text
		}
		select {
		case <-changed:
		case <-timeout.C:
			return ""
		case <-ctx.Done():
			return ""
		}
	}
}
