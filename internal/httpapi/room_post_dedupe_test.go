package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRoomPostMessageRetryWithSameClientMessageIDPostsOnce(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	if create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-idem"}`); create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	body := `{"message":"merhaba grup","client_message_id":"cmid-1"}`

	first := f.do(t, http.MethodPost, "/v1/rooms/rm-idem/messages", body)
	second := f.do(t, http.MethodPost, "/v1/rooms/rm-idem/messages", body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("statuses = %d, %d: %s / %s", first.Code, second.Code, first.Body.String(), second.Body.String())
	}
	var a, b roomPostMessageResponse
	if err := json.Unmarshal(first.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if a.Replayed || !b.Replayed || a.Seq == 0 || a.Seq != b.Seq {
		t.Fatalf("first = %+v, second = %+v; want the same seq and only the second marked replayed", a, b)
	}
	msgs, err := f.deps.Engine.Room.Messages(context.Background(), "rm-idem", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("messages = %+v, want exactly one posted message", msgs)
	}
}

func TestRoomPostMessageWithoutClientMessageIDStillPostsEveryTime(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	if create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-no-id"}`); create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	for i := 0; i < 2; i++ {
		if w := f.do(t, http.MethodPost, "/v1/rooms/rm-no-id/messages", `{"message":"aynı metin"}`); w.Code != http.StatusOK {
			t.Fatalf("post %d status = %d: %s", i, w.Code, w.Body.String())
		}
	}
	msgs, err := f.deps.Engine.Room.Messages(context.Background(), "rm-no-id", 0, 0)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("messages = %+v, %v; want both posts kept", msgs, err)
	}
}

func TestRoomPostMessageRefusesReusedClientMessageIDWithAnotherMessage(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	if create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-reuse"}`); create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	if w := f.do(t, http.MethodPost, "/v1/rooms/rm-reuse/messages", `{"message":"bir","client_message_id":"cmid-r"}`); w.Code != http.StatusOK {
		t.Fatalf("first status = %d: %s", w.Code, w.Body.String())
	}
	w := f.do(t, http.MethodPost, "/v1/rooms/rm-reuse/messages", `{"message":"iki","client_message_id":"cmid-r"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("reused id status = %d, want 409: %s", w.Code, w.Body.String())
	}
	if msgs, _ := f.deps.Engine.Room.Messages(context.Background(), "rm-reuse", 0, 0); len(msgs) != 1 {
		t.Fatalf("messages = %+v, want only the first", msgs)
	}
}

func TestRoomPostMessageRejectsOverlongClientMessageID(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{turns: []string{finalTurn("tamam")}}).start(t), (&fakeOllama{}).start(t))
	if create := f.do(t, http.MethodPost, "/v1/rooms",
		`{"target_agent_id":"pilot","task":"iş","work_dir":"`+f.workDir+`","room_id":"rm-long"}`); create.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", create.Code, create.Body.String())
	}
	w := f.do(t, http.MethodPost, "/v1/rooms/rm-long/messages", `{"message":"x","client_message_id":"`+strings.Repeat("a", maxClientMessageIDLength+1)+`"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
}

func TestRoomPostDedupeFailureFreesTheKeyForTheRetry(t *testing.T) {
	d := newRoomPostDedupe()
	ctx := context.Background()
	owner, _, err := d.begin(ctx, "r\x00k", "fp")
	if err != nil || !owner {
		t.Fatalf("first begin = %v, %v", owner, err)
	}
	d.finish("r\x00k", nil) // the first attempt failed
	owner, replay, err := d.begin(ctx, "r\x00k", "fp")
	if err != nil || !owner || replay != nil {
		t.Fatalf("retry after failure = owner %v, replay %v, err %v; want to run for real", owner, replay, err)
	}
}

func TestRoomPostDedupeConcurrentDuplicateWaitsForTheFirstReply(t *testing.T) {
	d := newRoomPostDedupe()
	ctx := context.Background()
	if owner, _, err := d.begin(ctx, "r\x00k", "fp"); err != nil || !owner {
		t.Fatalf("first begin = %v, %v", owner, err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	var got *roomPostMessageResponse
	var owner2 bool
	go func() {
		defer wg.Done()
		owner2, got, _ = d.begin(ctx, "r\x00k", "fp")
	}()
	time.Sleep(20 * time.Millisecond) // let the duplicate start waiting
	d.finish("r\x00k", &roomPostMessageResponse{Seq: 7})
	wg.Wait()
	if owner2 || got == nil || got.Seq != 7 {
		t.Fatalf("duplicate = owner %v, reply %+v; want the first attempt's reply", owner2, got)
	}
}

func TestRoomPostDedupeWaiterGivesUpWhenItsRequestEnds(t *testing.T) {
	d := newRoomPostDedupe()
	if owner, _, _ := d.begin(context.Background(), "r\x00k", "fp"); !owner {
		t.Fatal("first begin must own the key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := d.begin(ctx, "r\x00k", "fp"); err == nil {
		t.Fatal("a waiter whose request ended must not block forever")
	}
}

func TestRoomPostDedupeForgetsRepliesAfterTheTTLAndBoundsMemory(t *testing.T) {
	d := newRoomPostDedupe()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	ctx := context.Background()
	d.begin(ctx, "r\x00old", "fp")
	d.finish("r\x00old", &roomPostMessageResponse{Seq: 1})
	now = now.Add(roomPostDedupeTTL + time.Second)
	if owner, _, _ := d.begin(ctx, "r\x00old", "fp"); !owner {
		t.Fatal("an expired reply must not be replayed")
	}
	d.finish("r\x00old", nil)

	for i := 0; i < roomPostDedupeMaxEntries+50; i++ {
		key := "r\x00" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		d.begin(ctx, key, "fp")
		d.finish(key, &roomPostMessageResponse{Seq: i})
		now = now.Add(time.Millisecond)
	}
	d.mu.Lock()
	size := len(d.entries)
	d.mu.Unlock()
	if size > roomPostDedupeMaxEntries {
		t.Fatalf("entries = %d, want at most %d", size, roomPostDedupeMaxEntries)
	}
}
