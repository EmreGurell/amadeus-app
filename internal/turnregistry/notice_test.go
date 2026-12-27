package turnregistry

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/router"
)

// H7.3a: a turn's listing names its last user_notice (id and time, never the
// text: the listing is open to paired devices); a turn without one has no
// last_notice at all, and other events leave it as it is.
func TestListingNamesTheLastNotice(t *testing.T) {
	r := New()
	defer r.Shutdown()
	first := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	// The run says when its events are in (emit returns once the event is
	// kept) and waits for the test to go on: no polling, no clock.
	reached := make(chan struct{})
	step := make(chan struct{})
	turn, _ := startTestTurn(t, r, func(ctx context.Context, emit func(router.StreamEvent)) error {
		emit(router.StreamEvent{Type: "text", Delta: "çalışıyor"})
		reached <- struct{}{}
		<-step
		emit(router.StreamEvent{Type: "user_notice", NoticeID: "ntc_1", Title: "Durum", Message: "derleme bitti gizli-metin", At: &first})
		emit(router.StreamEvent{Type: "user_notice", NoticeID: "ntc_2", Message: "testler bitti", At: &second})
		emit(router.StreamEvent{Type: "text", Delta: "devam"})
		reached <- struct{}{}
		<-step
		return nil
	}, nil)
	listing := func() (Info, string) {
		t.Helper()
		for _, info := range r.List() {
			if info.TurnID == turn.ID() {
				data, err := json.Marshal(info)
				if err != nil {
					t.Fatal(err)
				}
				return info, string(data)
			}
		}
		t.Fatal("turn not listed")
		return Info{}, ""
	}
	<-reached
	if info, data := listing(); info.LastSeq != 1 || info.LastNotice != nil || strings.Contains(data, "last_notice") {
		t.Fatalf("a turn without a notice: %s", data)
	}
	step <- struct{}{}
	<-reached
	info, data := listing()
	if info.LastSeq != 4 || info.LastNotice == nil || info.LastNotice.ID != "ntc_2" || !info.LastNotice.At.Equal(second) {
		t.Fatalf("listing %s", data)
	}
	if !strings.Contains(data, `"last_notice":{"id":"ntc_2","at":"2026-12-09T10:01:00Z"}`) || strings.Contains(data, "testler") ||
		strings.Contains(data, "gizli") || strings.Contains(data, "Durum") {
		t.Fatalf("listing carries more than the id and time: %s", data)
	}
	close(step)
	<-turn.Done()
	if info, _ := listing(); info.LastNotice == nil || info.LastNotice.ID != "ntc_2" {
		t.Fatalf("a finished turn forgot its notice: %+v", info)
	}
}

// Fix round 1, finding 3: a finished turn takes no more events. A notice
// that comes after its run returned (a sink called late) is not kept, does
// not move last_seq and is not the listing's last_notice.
func TestFinishedTurnTakesNoEvent(t *testing.T) {
	r := New()
	defer r.Shutdown()
	var late func(router.StreamEvent)
	turn, sub := startTestTurn(t, r, func(ctx context.Context, emit func(router.StreamEvent)) error {
		emit(router.StreamEvent{Type: "text", Delta: "bitti"})
		late = emit
		return nil
	}, nil)
	<-turn.Done()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	late(router.StreamEvent{Type: EventUserNotice, NoticeID: "ntc_late", Message: "geç", At: &at})
	late(router.StreamEvent{Type: "text", Delta: "geç"})
	events, finished, _, _ := sub.Read(0)
	if !finished || len(events) != 1 || events[0].Type != "text" || events[0].Delta != "bitti" {
		t.Fatalf("events %+v finished %v", events, finished)
	}
	for _, info := range r.List() {
		if info.TurnID == turn.ID() && (info.LastSeq != 1 || info.LastNotice != nil || info.State != "completed") {
			t.Fatalf("listing %+v", info)
		}
	}
}

// Fix round 3, finding 2: the turn takes no event from the moment its run
// returns, before its cancel is called and its state changes. The cancel is
// held on a channel while a late notice comes: it is not kept, and last_seq
// and last_notice stay as the run left them. The run's own last events are.
func TestTurnTakesNoEventWhileItsRunIsBeingCancelled(t *testing.T) {
	r := New()
	defer r.Shutdown()
	cancelling := make(chan struct{})
	release := make(chan struct{})
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	// Runs before r.Shutdown (deferred later): a failed check never leaves
	// the held cancel waiting.
	defer letGo()
	var first sync.Once
	cancel := func() {
		first.Do(func() {
			close(cancelling)
			<-release
		})
	}
	var late func(router.StreamEvent)
	turn, err := r.Start(Info{SessionID: "chat", Brand: "codex"}, cancel, func(emit func(router.StreamEvent)) error {
		at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		emit(router.StreamEvent{Type: EventUserNotice, NoticeID: "ntc_1", Message: "bitti", At: &at})
		emit(router.StreamEvent{Type: "usage"})
		emit(router.StreamEvent{Type: "done"})
		late = emit
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub := turn.InitialSubscription()
	defer sub.Close()
	<-cancelling
	at := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	late(router.StreamEvent{Type: EventUserNotice, NoticeID: "ntc_late", Message: "geç", At: &at})
	late(router.StreamEvent{Type: "text", Delta: "geç"})
	for _, info := range r.List() {
		if info.TurnID == turn.ID() && (info.LastSeq != 3 || info.LastNotice == nil || info.LastNotice.ID != "ntc_1") {
			t.Fatalf("while cancelling: %+v", info)
		}
	}
	letGo()
	<-turn.Done()
	events, finished, _, _ := sub.Read(0)
	if !finished || len(events) != 3 || events[0].Type != EventUserNotice || events[1].Type != "usage" || events[2].Type != "done" {
		t.Fatalf("events %+v finished %v", events, finished)
	}
	for _, info := range r.List() {
		if info.TurnID == turn.ID() && (info.LastSeq != 3 || info.LastNotice == nil || info.LastNotice.ID != "ntc_1" || info.State != "completed") {
			t.Fatalf("finished: %+v", info)
		}
	}
}

// The event itself carries id, title, message and at, as the wire names them.
func TestUserNoticeWireShape(t *testing.T) {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	data, err := json.Marshal(router.StreamEvent{Type: "user_notice", NoticeID: "ntc_1", Title: "Durum", Message: "bitti", At: &at})
	if err != nil {
		t.Fatal(err)
	}
	// (retry_at's zero time follows on every event, as before.)
	if !strings.HasPrefix(string(data), `{"type":"user_notice","message":"bitti","id":"ntc_1","title":"Durum","at":"2026-12-09T10:00:00Z",`) {
		t.Fatalf("wire %s", data)
	}
	// No title: no field.
	data, _ = json.Marshal(router.StreamEvent{Type: "user_notice", NoticeID: "ntc_1", Message: "bitti", At: &at})
	if strings.Contains(string(data), "title") {
		t.Fatalf("wire %s", data)
	}
	// Any other event says none of the three.
	data, _ = json.Marshal(router.StreamEvent{Type: "text", Delta: "x"})
	if strings.Contains(string(data), `"id"`) || strings.Contains(string(data), `"at"`) {
		t.Fatalf("wire %s", data)
	}
}
