package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/chatresume"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

type journalTurnResponse struct {
	OK        bool              `json:"ok"`
	SessionID string            `json:"session_id"`
	TurnID    string            `json:"turn_id"`
	Rows      []chatjournal.Row `json:"rows"`
	Complete  bool              `json:"complete"`
	Truncated bool              `json:"truncated"`
	Code      string            `json:"code"`
}

func getJournalTurn(t *testing.T, h http.Handler, path string, headers map[string]string) (int, journalTurnResponse) {
	t.Helper()
	rec := doRequest(t, h, http.MethodGet, path, "", headers)
	var out journalTurnResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// (VPS-2b) One turn by its opening message's id: the desktop reads the
// gateway's own resume turn there once the turn listing let it go.
func TestChatJournalTurnRoute(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	if rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil); rec.Code != http.StatusOK {
		t.Fatalf("turn: %d %s", rec.Code, rec.Body.String())
	}
	flushJournal(t, cj)

	code, resp := getJournalTurn(t, h, "/v1/chat/conversations/c1/turn?client_message_id=m1", nil)
	if code != http.StatusOK || !resp.OK || !resp.Complete || resp.Truncated || resp.TurnID == "" || resp.SessionID != "c1" {
		t.Fatalf("turn: %d %+v", code, resp)
	}
	if got := strings.Join(kinds(resp.Rows), ","); got != "user_message,item,item,terminal" {
		t.Fatalf("rows: %s", got)
	}
	for _, row := range resp.Rows {
		if row.TurnID != resp.TurnID {
			t.Fatalf("a row of another turn: %+v", row)
		}
	}

	// Unknown: the id, the chat.
	for _, path := range []string{"/v1/chat/conversations/c1/turn?client_message_id=m2",
		"/v1/chat/conversations/c2/turn?client_message_id=m1"} {
		if code, resp := getJournalTurn(t, h, path, nil); code != http.StatusNotFound || resp.Code != "turn_not_found" {
			t.Fatalf("%s: %d %+v", path, code, resp)
		}
	}
	// Malformed ids and escapes never reach the journal.
	for _, path := range []string{
		"/v1/chat/conversations/c1/turn",
		"/v1/chat/conversations/c1/turn?client_message_id=",
		"/v1/chat/conversations/c1/turn?client_message_id=..%2Fm1",
		"/v1/chat/conversations/c1/turn?client_message_id=a%20b",
		"/v1/chat/conversations/c1/turn?client_message_id=" + strings.Repeat("a", 200),
		"/v1/chat/conversations/.c1/turn?client_message_id=m1",
		"/v1/chat/conversations/c1%2F..%2Fc2/turn?client_message_id=m1",
	} {
		if code := doRequest(t, h, http.MethodGet, path, "", nil).Code; code != http.StatusBadRequest && code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, code)
		}
		if code, resp := getJournalTurn(t, h, path, nil); code == http.StatusOK || resp.OK {
			t.Fatalf("%s answered: %d", path, code)
		}
	}
	// The owner's only: a paired device is refused, a bad device id too.
	if code, resp := getJournalTurn(t, h, "/v1/chat/conversations/c1/turn?client_message_id=m1",
		map[string]string{deviceIDHeader: "device-1"}); code != http.StatusForbidden || resp.Code != "owner_only" || len(resp.Rows) != 0 {
		t.Fatalf("device: %d %+v", code, resp)
	}
	if code, _ := getJournalTurn(t, h, "/v1/chat/conversations/c1/turn?client_message_id=m1",
		map[string]string{deviceIDHeader: "bad id!"}); code != http.StatusBadRequest {
		t.Fatalf("bad device: %d", code)
	}
	if rec := doRequest(t, h, http.MethodPost, "/v1/chat/conversations/c1/turn?client_message_id=m1", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
}

func TestChatJournalTurnRouteAuthAndSwitch(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandlerWithToken(t, testRouter(t, journalExec()), cj, "s3cret")
	if rec := doRequest(t, h, http.MethodGet, "/v1/chat/conversations/c1/turn?client_message_id=m1", "", nil); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("without a token: %d", rec.Code)
	}
	// The journal off: no route.
	off := testChatJournalHandler(t, testRouter(t, journalExec()), nil)
	if rec := doRequest(t, off, http.MethodGet, "/v1/chat/conversations/c1/turn?client_message_id=m1", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("journal off: %d", rec.Code)
	}
}

// (VPS-2b) A generated image of a turn nobody took: a client's turn releases
// it when the turn is retired (acked, expired) or the gateway shuts down, as
// before; the gateway's own resume turn, journaled, keeps it for the desktop
// that reads the turn back from the journal later.
func TestResumeTurnImageOutlivesRetirement(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	readOnly := openReadOnlyChatJournal(t)
	cases := []struct {
		name string
		deps chatStreamDeps
		body chatStreamRequest
		kept bool
	}{
		{"gateway resume, journaled", chatStreamDeps{journal: cj}, chatStreamRequest{autoResumed: true, ConversationID: "chat-7"}, true},
		{"client turn", chatStreamDeps{journal: cj}, chatStreamRequest{ConversationID: "chat-7"}, false},
		{"gateway resume, journal off", chatStreamDeps{}, chatStreamRequest{autoResumed: true, ConversationID: "chat-7"}, false},
		{"gateway resume, no conversation", chatStreamDeps{journal: cj}, chatStreamRequest{autoResumed: true}, false},
		// A journal opened read-only (newer schema) writes no row naming the file.
		{"gateway resume, journal read-only", chatStreamDeps{journal: readOnly}, chatStreamRequest{autoResumed: true, ConversationID: "chat-7"}, false},
	}
	for _, c := range cases {
		for _, end := range []string{"ack", "shutdown"} {
			t.Run(c.name+"/"+end, func(t *testing.T) {
				store, err := NewAttachmentStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				source := filepath.Join(t.TempDir(), "generated.png")
				writeAttachmentTestPNG(t, source)
				image, err := store.ImportGeneratedImage(source)
				if err != nil {
					t.Fatal(err)
				}
				deps := c.deps
				deps.attachments = store
				reg := turnregistry.New()
				ctx, cancel := context.WithCancel(context.Background())
				emitted := make(chan struct{})
				turn, err := reg.Start(turnregistry.Info{}, cancel, func(emit func(router.StreamEvent)) error {
					emit(router.StreamEvent{Type: "image_generation", Status: "completed",
						Attachment: &router.GeneratedImageAttachment{ID: image.ID, Name: image.Name, MIME: image.MIME}})
					close(emitted)
					if end == "shutdown" {
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				}, undeliveredImageRelease(deps, c.body))
				if err != nil {
					t.Fatal(err)
				}
				// Nobody attached: the first subscription goes without taking anything.
				turn.InitialSubscription().Close()
				<-emitted
				if end == "ack" {
					<-turn.Done()
					if found, finished := reg.Ack(turn.ID()); !found || !finished {
						t.Fatalf("ack: %v %v", found, finished)
					}
				} else {
					reg.Shutdown()
				}
				_, err = store.Get(image.ID)
				if c.kept && err != nil {
					t.Fatalf("the image was removed: %v", err)
				}
				if !c.kept && !errors.Is(err, errAttachmentNotFound) {
					t.Fatalf("the image was kept: %v", err)
				}
			})
		}
	}
}

// A subscriber that took the image keeps it whatever the turn: unchanged.
func TestDeliveredImageIsKept(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "generated.png")
	writeAttachmentTestPNG(t, source)
	image, err := store.ImportGeneratedImage(source)
	if err != nil {
		t.Fatal(err)
	}
	reg := turnregistry.New()
	_, cancel := context.WithCancel(context.Background())
	turn, err := reg.Start(turnregistry.Info{}, cancel, func(emit func(router.StreamEvent)) error {
		emit(router.StreamEvent{Type: "image_generation", Status: "completed", Attachment: &router.GeneratedImageAttachment{ID: image.ID}})
		return nil
	}, undeliveredImageRelease(chatStreamDeps{attachments: store}, chatStreamRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	<-turn.Done()
	sub := turn.InitialSubscription()
	sub.Received(1)
	sub.Close()
	reg.Ack(turn.ID())
	if _, err := store.Get(image.ID); err != nil {
		t.Fatalf("a delivered image was removed: %v", err)
	}
}

// resumeFromJournal lets the fired resume turn go from the turn listing (the
// desktop's ack; 24 hours or a restart do the same) and reads it back from the
// journal by its opener's id, as the desktop does: complete, the opener marked
// as the gateway's continue message, the answer, the end.
func resumeFromJournal(t *testing.T, h http.Handler, cj *ChatJournal, limitTurn, firedTurn string) journalTurnResponse {
	t.Helper()
	if rec := doRequest(t, h, http.MethodPost, "/v1/chat/turns/"+firedTurn+"/ack", "", nil); rec.Code/100 != 2 {
		t.Fatalf("ack: %d %s", rec.Code, rec.Body.String())
	}
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/turns", "", nil)
	if strings.Contains(rec.Body.String(), firedTurn) {
		t.Fatalf("still listed: %s", rec.Body.String())
	}
	flushJournal(t, cj)
	code, resp := getJournalTurn(t, h, "/v1/chat/conversations/c1/turn?client_message_id=resume:"+limitTurn, nil)
	if code != http.StatusOK || !resp.Complete || resp.Truncated || resp.TurnID != firedTurn || len(resp.Rows) < 3 {
		t.Fatalf("journal turn: %d %+v", code, resp)
	}
	var opener chatjournal.UserMessageData
	if err := json.Unmarshal(resp.Rows[0].Data, &opener); err != nil || resp.Rows[0].Kind != chatjournal.KindUserMessage ||
		resp.Rows[0].ClientMessageID != "resume:"+limitTurn || opener.Text != chatResumePrompt || string(opener.Input) != chatResumeInputMarker {
		t.Fatalf("opener: %+v %+v", resp.Rows[0], opener)
	}
	last := resp.Rows[len(resp.Rows)-1]
	var end chatjournal.TerminalData
	_ = json.Unmarshal(last.Data, &end)
	if last.Kind != chatjournal.KindTerminal || end.Reason != chatjournal.TermDone {
		t.Fatalf("end: %+v", last)
	}
	for _, row := range resp.Rows {
		if row.TurnID != firedTurn {
			t.Fatalf("a row of another turn: %+v", row)
		}
	}
	return resp
}

// (VPS-2b, bridge impact) A bridge chat's and a native chat's gateway resume
// write the same journal rows, and both are read back the same way once the
// turn listing let them go.
func TestResumeTurnReadBackFromJournal(t *testing.T) {
	t.Run("bridge", func(t *testing.T) {
		f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
		f.resetIn(time.Hour)
		f.modes("claude-a", "epoch")
		limitTurn, _ := f.post(map[string]any{"prompt": "orijinal istek", "auto_resume": true, "conversation_id": "c1",
			"client_message_id": "m1"}, nil)
		in := mustIntent(t, f.sched, limitTurn)
		f.clock.until(t, in.FireAt, statusIs(t, f.sched, limitTurn, chatresume.StatusFired))
		fired := mustIntent(t, f.sched, limitTurn)
		readTurn(t, f.server.URL, fired.FiredTurnID)
		resp := resumeFromJournal(t, f.h, f.cj, limitTurn, fired.FiredTurnID)
		if got := strings.Join(kinds(resp.Rows), ","); !strings.Contains(got, "item") {
			t.Fatalf("rows: %s", got)
		}
	})
	t.Run("native", func(t *testing.T) {
		n := newResumeNative(t)
		limitTurn, _ := n.limit(t, map[string]any{"auto_resume": true})
		in := mustIntent(t, n.sched, limitTurn)
		n.llm.queue(sseText("Devam ettim."))
		n.clock.until(t, in.FireAt, statusIs(t, n.sched, limitTurn, chatresume.StatusFired))
		fired := mustIntent(t, n.sched, limitTurn)
		readTurn(t, n.server.URL, fired.FiredTurnID)
		resp := resumeFromJournal(t, n.handler, n.cj, limitTurn, fired.FiredTurnID)
		var text chatjournal.ItemData
		for _, row := range resp.Rows {
			if row.Kind == chatjournal.KindItem {
				_ = json.Unmarshal(row.Data, &text)
				if text.Type == chatjournal.TypeText {
					break
				}
			}
		}
		if text.Text != "Devam ettim." {
			t.Fatalf("answer: %+v", text)
		}
	})
}

// openReadOnlyChatJournal opens a journal whose file carries a newer schema:
// it opens read-only and takes no writes.
func openReadOnlyChatJournal(t *testing.T) *ChatJournal {
	t.Helper()
	cj, path := openTestChatJournal(t, chatjournal.Options{})
	if err := cj.J.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE journal_meta SET value='999' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	j, err := chatjournal.Open(path, chatjournal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close(context.Background()) })
	if !j.ReadOnly() {
		t.Fatal("a newer-schema journal must open read-only")
	}
	return NewChatJournal(j)
}
