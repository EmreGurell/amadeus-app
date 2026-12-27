package turnregistry

import (
	"context"
	"sync"
	"testing"

	"amadeus/internal/router"
)

func watchersOf(t *testing.T, r *Registry, id string) int {
	t.Helper()
	for _, w := range r.ListWatched() {
		if w.TurnID == id {
			return w.Watchers
		}
	}
	t.Fatalf("turn %s not listed", id)
	return -1
}

// Watchers counts the open subscriptions: the starter's own while it is
// held, each client attached since, and nobody once they have all left.
func TestListWatchedCountsOpenSubscriptions(t *testing.T) {
	r := New()
	defer r.Shutdown()
	turn, initial := startTestTurn(t, r, func(ctx context.Context, _ func(router.StreamEvent)) error {
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	id := turn.ID()
	if got := watchersOf(t, r, id); got != 1 {
		t.Fatalf("with the starter's subscription: %d", got)
	}
	// What a turn the gateway starts itself does (startDetached).
	initial.Close()
	if got := watchersOf(t, r, id); got != 0 {
		t.Fatalf("after the first subscription is let go: %d", got)
	}
	a, _ := r.Subscribe(id)
	if got := watchersOf(t, r, id); got != 1 {
		t.Fatalf("one client: %d", got)
	}
	b, _ := r.Subscribe(id)
	if got := watchersOf(t, r, id); got != 2 {
		t.Fatalf("two clients: %d", got)
	}
	a.Close()
	a.Close() // closing twice counts once
	if got := watchersOf(t, r, id); got != 1 {
		t.Fatalf("one left: %d", got)
	}
	b.Close()
	if got := watchersOf(t, r, id); got != 0 {
		t.Fatalf("all left: %d", got)
	}
	// List is unchanged: the same turns, in the same order.
	if list := r.List(); len(list) != 1 || list[0].TurnID != id || list[0].State != "running" {
		t.Fatalf("List = %+v", list)
	}
}

// Under -race: subscriptions coming and going while the listing is read.
func TestListWatchedRacesSubscriptions(t *testing.T) {
	r := New()
	defer r.Shutdown()
	turn, initial := startTestTurn(t, r, func(ctx context.Context, _ func(router.StreamEvent)) error {
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	initial.Close()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if sub, ok := r.Subscribe(turn.ID()); ok {
					sub.Close()
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				for _, w := range r.ListWatched() {
					if w.Watchers < 0 || w.Watchers > 8 {
						t.Errorf("watchers = %d", w.Watchers)
					}
				}
			}
		}()
	}
	wg.Wait()
	if got := watchersOf(t, r, turn.ID()); got != 0 {
		t.Fatalf("after everyone left: %d", got)
	}
}
