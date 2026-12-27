package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
)

// (7, H3.2c) Text streamed by a request that then fails is taken back before
// the switch (provider_retry), on the stream and in the conversation.
func TestNativeFailoverAfterPartialText(t *testing.T) {
	f := newFailoverFixture(t)
	f.llm.queue(func(w http.ResponseWriter) {
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "yarım"}}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, `data: {"error":{"message":"geçici aksaklık","code":503}}`+"\n\n")
	}, quotaReply(), sseText("tam yanıt"))
	s := f.start(t, f.body(nil))
	session := s.expect(t, "session", "text", "provider_retry", "provider_retry", "account_switch", "text", "done")[0]
	s.rest(t)
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[1].Content != "tam yanıt" {
		t.Fatalf("saved %+v", saved)
	}
	if got := strings.Join(f.served(t), ","); got != "fa-1,fa-1,fa-2" {
		t.Fatalf("served %s", got)
	}
}

// The journal keeps the switch as the notice line a reloaded chat shows, and
// the answer once.
func TestJournalKeepsTheAccountSwitch(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	deps := chatStreamDeps{journal: cj}
	turn := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "say"}, "turn-1")
	notice := "Hesap değişti: a → b (kota doldu)"
	for _, ev := range []router.StreamEvent{
		{Type: "text", Delta: "yarım"},
		{Type: "provider_retry", Message: notice},
		{Type: "account_switch", Message: notice, FromAccount: "a", ToAccount: "b", ErrorClass: "quota_exhausted"},
		{Type: "text", Delta: "tam"},
		{Type: "done"},
	} {
		turn.Event(ev)
	}
	turn.Finish(context.Background(), nil)
	flushJournal(t, cj)
	h := testChatJournalHandler(t, testRouter(t, &fakeExecutor{}), cj)
	_, items := getItems(t, h, "")
	last := lastItem(items.Rows)
	ids := make([]string, 0, len(last))
	for id := range last {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var shown []string
	for _, id := range ids {
		d := last[id]
		if d.Status == chatjournal.StatusCanceled || d.Type == "session" {
			continue
		}
		shown = append(shown, d.Type+":"+d.Text)
		// L1: the accounts and the reason ride in the notice's input.
		if d.Type == "fast_warning" && string(d.Input) != `{"from_account":"a","to_account":"b","error_class":"quota_exhausted"}` {
			t.Fatalf("notice input %s", d.Input)
		}
	}
	if got := strings.Join(shown, "|"); got != "fast_warning:"+notice+"|text:tam" {
		t.Fatalf("journal shows %q", got)
	}
}
