package turnregistry

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amadeus/internal/router"
)

func startTestTurn(t *testing.T, r *Registry, run func(context.Context, func(router.StreamEvent)) error, release func(router.StreamEvent)) (*Turn, *Subscription) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	turn, err := r.Start(Info{SessionID: "chat", Brand: "codex"}, cancel, func(emit func(router.StreamEvent)) error { return run(ctx, emit) }, release)
	if err != nil {
		t.Fatal(err)
	}
	sub := turn.InitialSubscription()
	t.Cleanup(sub.Close)
	return turn, sub
}
func TestReplayCancelAndShutdown(t *testing.T) {
	r := New()
	defer r.Shutdown()
	started := make(chan struct{})
	turn, sub := startTestTurn(t, r, func(ctx context.Context, emit func(router.StreamEvent)) error {
		emit(router.StreamEvent{Type: "session", CLISessionID: "provider"})
		emit(router.StreamEvent{Type: "text", Delta: "working"})
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	<-started
	events, finished, err, _ := sub.Read(1)
	if err != nil || finished || len(events) != 1 || events[0].Seq != 2 {
		t.Fatalf("replay: %v %v %v", events, finished, err)
	}
	if info := r.List(); len(info) != 1 || info[0].CLISessionID != "provider" || info[0].LastSeq != 2 {
		t.Fatalf("list: %+v", info)
	}
	if found, finished := r.Ack(turn.ID()); !found || finished {
		t.Fatal("acked running turn")
	}
	sub.Close()
	if !r.Cancel(turn.ID()) || !r.Cancel(turn.ID()) {
		t.Fatal("cancel not idempotent")
	}
	<-turn.Done()
	if r.List()[0].State != "cancelled" {
		t.Fatal(r.List())
	}
	if found, finished := r.Ack(turn.ID()); !found || !finished {
		t.Fatal("ack failed")
	}
	if _, ok := r.Subscribe(turn.ID()); ok {
		t.Fatal("acked turn still retained")
	}
	var stopped atomic.Int32
	for i := 0; i < 3; i++ {
		startTestTurn(t, r, func(ctx context.Context, _ func(router.StreamEvent)) error {
			<-ctx.Done()
			stopped.Add(1)
			return ctx.Err()
		}, nil)
	}
	r.Shutdown()
	if stopped.Load() != 3 {
		t.Fatal("shutdown left running executors")
	}
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := r.Start(Info{}, cancel, func(func(router.StreamEvent)) error { return nil }, nil); !errors.Is(err, ErrClosed) {
		t.Fatal("accepted turn after shutdown")
	}
}
func TestExpiryEvictionAndLogBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New()
		r.maxTurns = 2
		r.maxBytes = 128
		defer r.Shutdown()
		running, _ := startTestTurn(t, r, func(ctx context.Context, _ func(router.StreamEvent)) error { <-ctx.Done(); return ctx.Err() }, nil)
		first, sub := startTestTurn(t, r, func(_ context.Context, emit func(router.StreamEvent)) error {
			for i := 0; i < 20; i++ {
				emit(router.StreamEvent{Type: "text", Delta: "large retained text"})
			}
			return nil
		}, nil)
		<-first.Done()
		r.mu.Lock()
		size := first.bytes
		r.mu.Unlock()
		if size > 128 {
			t.Fatal(size)
		}
		if _, _, err, _ := sub.Read(0); !errors.Is(err, ErrCursorExpired) {
			t.Fatal("silent replay gap")
		}
		time.Sleep(time.Second)
		second, _ := startTestTurn(t, r, func(context.Context, func(router.StreamEvent)) error { return nil }, nil)
		<-second.Done()
		if len(r.List()) != 2 {
			t.Fatal("count bound")
		}
		if _, ok := r.Subscribe(first.ID()); ok {
			t.Fatal("oldest finished not evicted")
		}
		if s, ok := r.Subscribe(running.ID()); !ok {
			t.Fatal("running evicted")
		} else {
			s.Close()
		}
		time.Sleep(FinishedTTL)
		if len(r.List()) != 1 || r.List()[0].TurnID != running.ID() {
			t.Fatal("expiry removed running or kept finished")
		}
	})
}
func TestImageCleanupWaitsForAckExpiryAndInflightSubscribers(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		t.Run(map[bool]string{false: "undelivered", true: "delivered"}[delivered], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				for _, expire := range []bool{false, true} {
					r := New()
					var releases atomic.Int32
					turn, sub := startTestTurn(t, r, func(_ context.Context, emit func(router.StreamEvent)) error {
						emit(router.StreamEvent{Type: "image_generation", Attachment: &router.GeneratedImageAttachment{ID: "image"}})
						return nil
					}, func(router.StreamEvent) { releases.Add(1) })
					<-turn.Done()
					if releases.Load() != 0 {
						t.Fatal("image lost before ack/expiry")
					}
					if expire {
						time.Sleep(FinishedTTL)
						r.List()
					} else {
						r.Ack(turn.ID())
					}
					if releases.Load() != 0 {
						t.Fatal("cleanup raced in-flight subscriber")
					}
					if delivered {
						sub.Received(1)
					}
					sub.Close()
					expected := int32(1)
					if delivered {
						expected = 0
					}
					if releases.Load() != expected {
						t.Fatalf("releases=%d want=%d", releases.Load(), expected)
					}
					r.Shutdown()
				}
			})
		})
	}
}

func TestShutdownRetiresImagesAndProtectsInflightSubscribers(t *testing.T) {
	for _, scenario := range []string{"detached-before-image", "shutdown-image", "inflight-undelivered", "inflight-delivered"} {
		t.Run(scenario, func(t *testing.T) {
			r := New()
			defer r.Shutdown()
			var released atomic.Int32
			produce := make(chan struct{})
			turn, sub := startTestTurn(t, r, func(ctx context.Context, emit func(router.StreamEvent)) error {
				if scenario == "detached-before-image" {
					<-produce
				} else {
					// Also cover images emitted while cancellation is unwinding.
					<-ctx.Done()
				}
				emit(router.StreamEvent{Type: "image_generation", Attachment: &router.GeneratedImageAttachment{ID: "shutdown-image"}})
				return ctx.Err()
			}, func(router.StreamEvent) { released.Add(1) })
			detached := scenario == "detached-before-image" || scenario == "shutdown-image"
			if detached {
				sub.Close()
			}
			if scenario == "detached-before-image" {
				close(produce)
				<-turn.Done()
				if released.Load() != 0 {
					t.Fatal("image released before shutdown")
				}
			}
			r.Shutdown()
			if len(r.List()) != 0 {
				t.Error("shutdown retained turn records")
			}
			if extra, ok := r.Subscribe(turn.ID()); ok {
				extra.Close()
				t.Error("shutdown turn still accepts subscribers")
			}
			if !detached {
				if released.Load() != 0 {
					t.Fatal("shutdown released an image while a subscriber was writing")
				}
				events, finished, _, _ := sub.Read(0)
				if !finished || len(events) != 1 || events[0].Attachment.ID != "shutdown-image" {
					t.Fatalf("in-flight replay lost: %+v, finished=%v", events, finished)
				}
				if scenario == "inflight-delivered" {
					sub.Received(events[0].Seq)
				}
				sub.Close()
			}
			r.Shutdown()
			sub.Close()
			want := int32(1)
			if scenario == "inflight-delivered" {
				want = 0
			}
			if released.Load() != want {
				t.Fatalf("release callbacks=%d, want %d", released.Load(), want)
			}
		})
	}
}

func TestLogIsImmutableAndEventCountBounded(t *testing.T) {
	r := New()
	r.maxEvents = 2
	defer r.Shutdown()
	turn, sub := startTestTurn(t, r, func(_ context.Context, emit func(router.StreamEvent)) error {
		data := []byte(`{"value":1}`)
		attachment := &router.GeneratedImageAttachment{ID: "original"}
		emit(router.StreamEvent{Type: "tool_use", Input: data, Attachment: attachment})
		data[9] = '9'
		attachment.ID = "mutated"
		return nil
	}, nil)
	<-turn.Done()
	events, _, _, _ := sub.Read(0)
	if string(events[0].Input) != `{"value":1}` || events[0].Attachment.ID != "original" {
		t.Fatal("executor mutated replay")
	}
	bounded, _ := startTestTurn(t, r, func(_ context.Context, emit func(router.StreamEvent)) error {
		for i := 0; i < 10; i++ {
			emit(router.StreamEvent{Type: "text"})
		}
		return nil
	}, nil)
	<-bounded.Done()
	r.mu.Lock()
	n := len(bounded.log)
	r.mu.Unlock()
	if n != 2 {
		t.Fatalf("event count=%d", n)
	}
}
func TestRunCleanupExpiresWithoutRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New()
		defer r.Shutdown()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go r.RunCleanup(ctx)
		var released atomic.Int32
		turn, sub := startTestTurn(t, r, func(_ context.Context, emit func(router.StreamEvent)) error {
			emit(router.StreamEvent{Type: "image_generation", Attachment: &router.GeneratedImageAttachment{ID: "unseen"}})
			return nil
		}, func(router.StreamEvent) { released.Add(1) })
		<-turn.Done()
		sub.Close()
		time.Sleep(FinishedTTL + time.Minute)
		synctest.Wait()
		if released.Load() != 1 {
			t.Fatal("idle cleanup did not reclaim expired image")
		}
	})
}
