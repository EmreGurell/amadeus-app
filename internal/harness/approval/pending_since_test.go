package approval

import (
	"context"
	"sync"
	"testing"
	"time"
)

// steppedClock is a broker clock a test moves by hand.
type steppedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *steppedClock) read() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *steppedClock) set(at time.Time) { c.mu.Lock(); c.now = at; c.mu.Unlock() }

// Since is the moment the request was opened, read from the broker's clock,
// and Pending lists requests in the order they were raised - by time, and by
// the order they were raised when the clock did not move between them, not
// by their ids.
func TestPendingSinceIsTheOpeningTimeInRaisedOrder(t *testing.T) {
	clock := &steppedClock{}
	b := NewBroker()
	b.now = clock.read
	t0 := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ask := func(id string, at time.Time, n int) {
		t.Helper()
		clock.set(at)
		askAsync(t, b, ctx, cancel, Request{ID: id, SessionID: "s", Tool: "Bash"})
		waitForPending(t, b, n)
	}
	ask("ap-z", t0, 1)
	ask("ap-b", t0.Add(time.Minute), 2)
	// Same moment as ap-b, raised after it: its id sorts first, its place
	// does not.
	ask("ap-a", t0.Add(time.Minute), 3)

	got := b.Pending()
	want := []struct {
		id    string
		since time.Time
	}{{"ap-z", t0}, {"ap-b", t0.Add(time.Minute)}, {"ap-a", t0.Add(time.Minute)}}
	for i, w := range want {
		if got[i].ID != w.id || !got[i].Since.Equal(w.since) {
			t.Fatalf("pending[%d] = %s @ %s, want %s @ %s", i, got[i].ID, got[i].Since, w.id, w.since)
		}
	}

	// The clock moving on does not move a request that is already open.
	clock.set(t0.Add(time.Hour))
	if first := b.Pending()[0]; !first.Since.Equal(t0) {
		t.Fatalf("since moved to %s", first.Since)
	}
	if err := b.Decide("ap-z", DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if first := waitForPending(t, b, 2)[0]; first.ID != "ap-b" || !first.Since.Equal(t0.Add(time.Minute)) {
		t.Fatalf("oldest after the first answer = %s @ %s", first.ID, first.Since)
	}
}

// The wall clock set back between two requests (an NTP step, a changed
// timezone setting gone wrong): Since says what the clock said, and Pending
// still lists them in the order they were raised.
func TestPendingKeepsTheRaisedOrderWhenTheClockGoesBack(t *testing.T) {
	clock := &steppedClock{}
	b := NewBroker()
	b.now = clock.read
	t0 := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clock.set(t0)
	askAsync(t, b, ctx, cancel, Request{ID: "ap-first", SessionID: "s", Tool: "Bash"})
	waitForPending(t, b, 1)
	clock.set(t0.Add(-time.Hour))
	askAsync(t, b, ctx, cancel, Request{ID: "ap-second", SessionID: "s", Tool: "Bash"})
	waitForPending(t, b, 2)
	clock.set(t0.Add(-2 * time.Hour))
	askAsync(t, b, ctx, cancel, Request{ID: "ap-third", SessionID: "s", Tool: "Bash"})
	got := waitForPending(t, b, 3)

	want := []struct {
		id    string
		since time.Time
	}{{"ap-first", t0}, {"ap-second", t0.Add(-time.Hour)}, {"ap-third", t0.Add(-2 * time.Hour)}}
	for i, w := range want {
		if got[i].ID != w.id || !got[i].Since.Equal(w.since) {
			t.Fatalf("pending[%d] = %s @ %s, want %s @ %s", i, got[i].ID, got[i].Since, w.id, w.since)
		}
	}
	// The first one answered, the next in raised order leads.
	if err := b.Decide("ap-first", DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if first := waitForPending(t, b, 2)[0]; first.ID != "ap-second" {
		t.Fatalf("oldest after the first answer = %s", first.ID)
	}
}

// A Broker that was not built by NewBroker still stamps its requests.
func TestPendingSinceWithoutNewBroker(t *testing.T) {
	b := &Broker{notify: map[string]notifier{}, waiting: map[string]*waiter{}}
	before := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	askAsync(t, b, ctx, cancel, Request{ID: "ap-1", SessionID: "s", Tool: "Bash"})
	p := waitForPending(t, b, 1)
	if p[0].Since.Before(before) || p[0].Since.After(time.Now()) {
		t.Fatalf("since %s outside the ask", p[0].Since)
	}
}
