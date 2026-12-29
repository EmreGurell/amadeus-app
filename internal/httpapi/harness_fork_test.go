package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/requestlog"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// Tests for H2.8d: branching a native session from one of its completed
// turns (POST /v1/harness/sessions/{id}/fork).

func postFork(t *testing.T, f *harnessFixture, session, body string) (int, harnessForkResponse, string) {
	t.Helper()
	w := f.do(t, http.MethodPost, "/v1/harness/sessions/"+session+"/fork", body)
	var resp harnessForkResponse
	if w.Code == http.StatusCreated {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code, resp, w.Body.String()
}

func mustFork(t *testing.T, f *harnessFixture, session, body string) harnessForkResponse {
	t.Helper()
	code, resp, raw := postFork(t, f, session, body)
	if code != http.StatusCreated {
		t.Fatalf("fork %s %s = %d: %s", session, body, code, raw)
	}
	return resp
}

// withoutBookkeeping is what a provider sees of messages.
func withoutBookkeeping(ms []harness.Message) []harness.Message {
	out := make([]harness.Message, len(ms))
	for i, m := range ms {
		m.TurnID, m.TurnEnd = "", nil
		out[i] = m
	}
	return out
}

// waitForForkIdle waits until the session is one a fork is let into. The log
// says "completed" a moment before the worker lets go of the turn's command.
func waitForForkIdle(t *testing.T, f *harnessFixture, session string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := f.deps.checkForkIdle(context.Background(), session)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not become idle: %v", session, err)
		}
		time.Sleep(time.Millisecond)
	}
}

func runTurn(t *testing.T, f *harnessFixture, session, turnID, prompt string, turns int) {
	t.Helper()
	postTurn(t, f, turnBody(f, session, "cmd-"+turnID, turnID, prompt))
	waitForCompletedTurnsOrDump(t, f, session, turns)
	waitForForkIdle(t, f, session)
	// The projection says completed before the worker settles the command;
	// a fork in between is refused as a turn still queued.
	waitInboxStatus(t, f, "cmd-"+turnID, "completed")
}

func forkOrigin(t *testing.T, f *harnessFixture, session string) (harnessForkOrigin, int) {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	created := 0
	var origin harnessForkOrigin
	for _, e := range events {
		if e.Type != sessionlog.SessionCreated {
			continue
		}
		created++
		var p struct {
			ForkedFrom harnessForkOrigin `json:"forked_from"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		origin = p.ForkedFrom
	}
	return origin, created
}

// Criterion: a branch from the end and one from a turn in the middle carry
// exactly the parent's messages up to there; a turn on the branch sends that
// prefix plus its prompt; later turns on the parent and on the branch do not
// see each other; the parent's log is untouched; the branch's first request
// starts a request-log chain of its own.
func TestForkFromEndAndMiddleThenBothSidesRunIndependently(t *testing.T) {
	fake := newHeldOllama(script(
		finalTurn("cevap bir"), finalTurn("cevap iki"), finalTurn("dal cevabı"),
		finalTurn("ana üç cevabı"), finalTurn("dal iki cevabı"),
	))
	f := newHarnessFixture(t, fake.start(t))
	reqLog, err := requestlog.Open(filepath.Join(t.TempDir(), "requests.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reqLog.Close() })
	f.deps.Engine.RequestLog = reqLog
	stop := startWorker(t, f)
	defer stop()

	runTurn(t, f, "s-ana", "turn-a", "bir", 1)
	runTurn(t, f, "s-ana", "turn-b", "iki", 2)
	parent := savedConversation(t, f, "s-ana")
	parentTypes := eventTypes(t, f, "s-ana")

	mid := mustFork(t, f, "s-ana", `{"turn_id":"turn-a","new_session_id":"s-dal"}`)
	if mid.SessionID != "s-dal" || mid.ForkedFrom != (harnessForkOrigin{"s-ana", "turn-a"}) || mid.Messages != 2 {
		t.Fatalf("mid fork = %+v", mid)
	}
	if got := savedConversation(t, f, "s-dal"); !reflect.DeepEqual(got, withoutBookkeeping(parent[:2])) {
		t.Fatalf("branch conversation = %+v", got)
	}
	end := mustFork(t, f, "s-ana", ``)
	if !strings.HasPrefix(end.SessionID, "fork-") || end.ForkedFrom != (harnessForkOrigin{"s-ana", "turn-b"}) || end.Messages != 4 {
		t.Fatalf("end fork = %+v", end)
	}
	if got := savedConversation(t, f, end.SessionID); !reflect.DeepEqual(got, withoutBookkeeping(parent)) {
		t.Fatalf("end branch conversation = %+v", got)
	}
	if origin, created := forkOrigin(t, f, "s-dal"); created != 1 || origin != mid.ForkedFrom {
		t.Fatalf("branch session.created × %d, origin %+v", created, origin)
	}
	if types := eventTypes(t, f, "s-dal"); len(types) != 1 {
		t.Fatalf("branch log = %v", types)
	}
	if got := eventTypes(t, f, "s-ana"); !reflect.DeepEqual(got, parentTypes) {
		t.Fatalf("parent log changed: %v -> %v", parentTypes, got)
	}
	if p, _ := f.events.ReadProjection(context.Background(), "s-ana"); p.Turns != 2 || p.Status != "completed" {
		t.Fatalf("parent projection = %+v", p)
	}

	// A turn on the branch: the parent's prefix up to turn-a, then its prompt.
	runTurn(t, f, "s-dal", "turn-d", "dal", 1)
	parentB, branchD := fake.request(1).Messages, fake.request(2).Messages
	if len(branchD) != len(parentB) || !reflect.DeepEqual(branchD[:len(branchD)-1], parentB[:len(parentB)-1]) {
		t.Fatalf("branch request is not the parent's prefix:\nparent %+v\nbranch %+v", parentB, branchD)
	}
	if role, content := lastWire(fake.request(2), 0); role != "user" || content != "dal" {
		t.Fatalf("branch request ends with %s %q", role, content)
	}
	if origin, created := forkOrigin(t, f, "s-dal"); created != 1 || origin != mid.ForkedFrom {
		t.Fatalf("after a turn: session.created × %d, origin %+v", created, origin)
	}
	// The branch's log holds only its own turns: the parent's turn-a it
	// carries cannot be named on it, and the refusal says so.
	if code, _, raw := postFork(t, f, "s-dal", `{"turn_id":"turn-a"}`); code != http.StatusNotFound || !strings.Contains(raw, "bu oturum bir dal") {
		t.Fatalf("parent's turn on the branch = %d %s", code, raw)
	}
	if code, _, raw := postFork(t, f, "s-ana", `{"turn_id":"turn-yok"}`); code != http.StatusNotFound || strings.Contains(raw, "bir dal") {
		t.Fatalf("unknown turn on the parent = %d %s", code, raw)
	}

	runTurn(t, f, "s-ana", "turn-c", "üç", 3)
	if users := wireUsers(fake.request(3)); !reflect.DeepEqual(users, []string{"bir", "iki", "üç"}) {
		t.Fatalf("parent request users = %v", users)
	}
	runTurn(t, f, "s-dal", "turn-e", "dal iki", 2)
	if users := wireUsers(fake.request(4)); !reflect.DeepEqual(users, []string{"bir", "dal", "dal iki"}) {
		t.Fatalf("branch request users = %v", users)
	}
	if got := savedConversation(t, f, end.SessionID); !reflect.DeepEqual(got, withoutBookkeeping(parent)) {
		t.Fatalf("an idle branch changed: %+v", got)
	}

	// The branch's requests form their own chain: its first request has no
	// parent row (Reconstruct refuses a chain whose root points elsewhere)
	// and rebuilds to exactly what was sent; the parent's chain still
	// rebuilds after them.
	for i, tc := range []struct {
		session string
		seq     int64
		sent    fakeOllamaRequest
	}{
		{"s-dal", 1, fake.request(2)}, {"s-dal", 2, fake.request(4)}, {"s-ana", 3, fake.request(3)},
	} {
		rebuilt, err := reqLog.Reconstruct(context.Background(), tc.session, tc.seq)
		if err != nil {
			t.Fatalf("%d: Reconstruct(%s, %d): %v", i, tc.session, tc.seq, err)
		}
		var got []string
		for _, m := range rebuilt.Messages {
			got = append(got, m.Role+":"+m.Content)
		}
		var want []string
		for _, m := range tc.sent.Messages {
			if m.Role != "system" {
				want = append(want, m.Role+":"+m.Content)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%d: rebuilt %v, sent %v", i, got, want)
		}
	}
}

// seedTurn is one turn of a hand-made session log.
type seedTurn struct {
	id        string
	end       sessionlog.Type
	compacted bool
}

// seedSession writes a conversation and a session log the way the gateway
// leaves them, for states a live run cannot produce on demand (a
// conversation saved before turns were stamped, a compaction).
func seedSession(t *testing.T, f *harnessFixture, session string, messages []harness.Message, turns ...seedTurn) {
	t.Helper()
	if messages != nil {
		if err := f.conversations.Save(session, messages); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	appendEv := func(typ sessionlog.Type, turn string) {
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: session, Type: typ, TurnID: turn}); err != nil {
			t.Fatal(err)
		}
	}
	appendEv(sessionlog.SessionCreated, "")
	for _, tr := range turns {
		appendEv(sessionlog.TurnStarted, tr.id)
		if tr.compacted {
			appendEv(sessionlog.ContextCompacted, tr.id)
		}
		appendEv(tr.end, tr.id)
	}
}

func msg(role, content, turn string) harness.Message {
	return harness.Message{Role: role, Content: content, TurnID: turn}
}

// Criterion: a conversation saved before turns were stamped can only branch
// from its end: with no turn_id, or naming the session's last turn; and only
// while no turn started after that one, since a later turn may have saved the
// conversation (a turn-limit stop) or be between its save and turn.completed.
func TestForkOfAnUnstampedConversationOnlyFromTheEnd(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	conv := []harness.Message{
		msg("user", "bir", ""), msg("assistant", "cevap bir", ""),
		msg("user", "iki", ""), msg("assistant", "cevap iki", ""),
	}
	done := sessionlog.TurnCompleted
	seedSession(t, f, "s-eski", conv, seedTurn{"t1", done, false}, seedTurn{"t2", done, false})

	end := mustFork(t, f, "s-eski", `{}`)
	if end.Messages != 4 || end.ForkedFrom.TurnID != "t2" {
		t.Fatalf("end fork = %+v", end)
	}
	last := mustFork(t, f, "s-eski", `{"turn_id":"t2"}`)
	if last.Messages != 4 || !reflect.DeepEqual(savedConversation(t, f, last.SessionID), conv) {
		t.Fatalf("last-turn fork = %+v", last)
	}
	code, _, raw := postFork(t, f, "s-eski", `{"turn_id":"t1"}`)
	if code != http.StatusConflict || !strings.Contains(raw, "işaretli değil") {
		t.Fatalf("middle turn of an unstamped conversation = %d %s", code, raw)
	}

	for _, end := range []sessionlog.Type{sessionlog.TurnFailed, sessionlog.TurnInterrupted} {
		session := "s-eski-" + strings.TrimPrefix(string(end), "turn.")
		seedSession(t, f, session, conv, seedTurn{"t1", done, false}, seedTurn{"t2", done, false}, seedTurn{"t3", end, false})
		for _, body := range []string{``, `{"turn_id":"t2"}`} {
			code, _, raw := postFork(t, f, session, body)
			if code != http.StatusConflict || !strings.Contains(raw, "doğrulanamıyor") {
				t.Fatalf("%s %s = %d %s", session, body, code, raw)
			}
		}
	}
}

// Criterion: a native turn stopped by its turn limit saves the conversation
// and ends with turn.failed; a branch from the end stops at the turn before
// it, and the failed turn itself cannot be named.
func TestForkFromTheEndSkipsATurnStoppedByItsTurnLimit(t *testing.T) {
	fake := newHeldOllama(func(idx int) (int, string) {
		if idx == 0 {
			return http.StatusOK, finalTurn("cevap bir")
		}
		return http.StatusOK, toolTurn("Read", `{"path":"notes.md"}`)
	})
	f := newHarnessFixture(t, fake.start(t))
	if err := os.WriteFile(filepath.Join(f.workDir, "notes.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// One attempt: on its final attempt a turn-limit stop ends with
	// turn.failed (with retries left the recorder defers the failure and the
	// log says completed, which the branch then follows).
	stop := startWorkerAttempts(t, f, 1)
	defer stop()
	runTurn(t, f, "s-sinir", "turn-a", "bir", 1)
	postTurn(t, f, turnBody(f, "s-sinir", "cmd-turn-b", "turn-b", "oku", `"max_turns":1`))
	waitInboxStatus(t, f, "cmd-turn-b", "completed")
	if ev := terminalEvent(t, f, "s-sinir", "turn-b"); ev.Type != sessionlog.TurnFailed {
		t.Fatalf("turn-b ended %s", ev.Type)
	}
	parent := savedConversation(t, f, "s-sinir")
	if parent[len(parent)-1].TurnID != "turn-b" {
		t.Fatalf("the failed turn was not saved: %+v", parent)
	}

	end := mustFork(t, f, "s-sinir", ``)
	if end.ForkedFrom.TurnID != "turn-a" || end.Messages != 2 {
		t.Fatalf("end fork = %+v", end)
	}
	if got := savedConversation(t, f, end.SessionID); !reflect.DeepEqual(got, withoutBookkeeping(parent[:2])) {
		t.Fatalf("end branch = %+v", got)
	}
	if code, _, raw := postFork(t, f, "s-sinir", `{"turn_id":"turn-b"}`); code != http.StatusConflict || !strings.Contains(raw, "tamamlanmamış") {
		t.Fatalf("failed turn = %d %s", code, raw)
	}
}

// Criterion: between a native turn's conversation save and its turn.completed
// a branch does not take that turn: the live request is refused as a running
// turn, and the cut itself, on the state the log and the conversation are in
// during that window, stops at the last completed turn.
func TestForkBetweenAConversationSaveAndTurnCompleted(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("cevap bir"), finalTurn("cevap iki")))
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()
	runTurn(t, f, "s-ara", "turn-a", "bir", 1)

	type outcome struct {
		res harnessForkResponse
		err error
	}
	inWindow := make(chan outcome, 1)
	afterNativeConversationSave = func(id string) error {
		if id == "turn-b" {
			res, err := f.deps.ForkSession(context.Background(), "s-ara", "", "")
			inWindow <- outcome{res, err}
		}
		return nil
	}
	t.Cleanup(func() { afterNativeConversationSave = nil })
	runTurn(t, f, "s-ara", "turn-b", "iki", 2)
	got := <-inWindow
	var refused *forkError
	switch {
	case errors.As(got.err, &refused):
		if refused.status != http.StatusConflict || !strings.Contains(refused.msg, "süren") {
			t.Fatalf("in-window refusal = %d %s", refused.status, refused.msg)
		}
	case got.err != nil:
		t.Fatal(got.err)
	default:
		if got.res.ForkedFrom.TurnID != "turn-a" || got.res.Messages != 2 {
			t.Fatalf("in-window branch took the unfinished turn: %+v", got.res)
		}
	}

	// The window's state, cut directly: turn-b is saved, not completed.
	saved := savedConversation(t, f, "s-ara")
	h := forkHistory{
		order:           map[string]int{"turn-a": 0, "turn-b": 1},
		completed:       map[string]bool{"turn-a": true},
		cli:             map[string]bool{},
		latestCompleted: "turn-a",
	}
	prefix, turn, err := h.cut(saved, "")
	if err != nil || turn != "turn-a" || !reflect.DeepEqual(prefix, withoutBookkeeping(saved[:2])) {
		t.Fatalf("cut = %+v %q %v", prefix, turn, err)
	}
	if _, _, err := h.cut(saved, "turn-b"); !errors.As(err, &refused) || !strings.Contains(refused.msg, "tamamlanmamış") {
		t.Fatalf("cut at the unfinished turn = %v", err)
	}
}

// Criterion: a session with no completed turn has no point to branch from.
func TestForkWithoutACompletedTurn(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	seedSession(t, f, "s-bos", []harness.Message{msg("user", "bir", "t1"), msg("assistant", "yarım", "t1")},
		seedTurn{"t1", sessionlog.TurnFailed, false})
	if code, _, raw := postFork(t, f, "s-bos", ``); code != http.StatusConflict || !strings.Contains(raw, "tamamlanmış tur yok") {
		t.Fatalf("no completed turn = %d %s", code, raw)
	}
	// A branch that ran nothing yet: its log is session.created alone.
	seedSession(t, f, "s-kok", []harness.Message{msg("user", "bir", "t1"), msg("assistant", "cevap", "t1")},
		seedTurn{"t1", sessionlog.TurnCompleted, false})
	branch := mustFork(t, f, "s-kok", ``)
	if code, _, raw := postFork(t, f, branch.SessionID, ``); code != http.StatusConflict || !strings.Contains(raw, "tamamlanmış tur yok") {
		t.Fatalf("idle branch = %d %s", code, raw)
	}
}

// Criterion: after a compaction, a turn behind the summary can no longer be
// branched from; the compacting turn and later ones can, and the branch
// keeps the summary as it is.
func TestForkAroundACompaction(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	done := sessionlog.TurnCompleted
	summary := harness.Message{Role: "user", Content: "<özet>bir, iki, üç</özet>", TurnID: "t3"}
	conv := []harness.Message{
		summary,
		msg("user", "iki", "t2"), msg("assistant", "cevap iki", "t2"),
		msg("user", "üç", "t3"), msg("assistant", "cevap üç", "t3"),
		msg("user", "dört", "t4"), msg("assistant", "cevap dört", "t4"),
	}
	seedSession(t, f, "s-sik", conv,
		seedTurn{"t1", done, false}, seedTurn{"t2", done, false}, seedTurn{"t3", done, true}, seedTurn{"t4", done, false})

	for _, turn := range []string{"t1", "t2"} {
		code, _, raw := postFork(t, f, "s-sik", `{"turn_id":"`+turn+`"}`)
		if code != http.StatusConflict || !strings.Contains(raw, "sıkıştırılıp") {
			t.Fatalf("%s = %d %s", turn, code, raw)
		}
	}
	at3 := mustFork(t, f, "s-sik", `{"turn_id":"t3"}`)
	if got := savedConversation(t, f, at3.SessionID); !reflect.DeepEqual(got, withoutBookkeeping(conv[:5])) || got[0].Content != summary.Content {
		t.Fatalf("t3 branch = %+v", got)
	}
	at4 := mustFork(t, f, "s-sik", `{"turn_id":"t4"}`)
	if at4.Messages != 7 {
		t.Fatalf("t4 branch = %+v", at4)
	}

	// A compaction by a turn stopped at its turn limit counts too: that turn
	// saved the conversation and still ended with turn.failed.
	failed := []harness.Message{
		{Role: "user", Content: "<özet>bir, iki, üç</özet>", TurnID: "t3"},
		msg("user", "iki", "t2"), msg("assistant", "cevap iki", "t2"),
		msg("user", "üç", "t3"), msg("assistant", "yarım", "t3"),
	}
	seedSession(t, f, "s-sik-sinir", failed,
		seedTurn{"t1", done, false}, seedTurn{"t2", done, false}, seedTurn{"t3", sessionlog.TurnFailed, true})
	for _, body := range []string{``, `{"turn_id":"t1"}`, `{"turn_id":"t2"}`} {
		code, _, raw := postFork(t, f, "s-sik-sinir", body)
		if code != http.StatusConflict || !strings.Contains(raw, "sıkıştırılıp") {
			t.Fatalf("behind a failed turn's compaction, %s = %d %s", body, code, raw)
		}
	}
}

// Criterion: every refusal says why, with the status the other harness
// routes use for the same kind of problem.
func TestForkRefusals(t *testing.T) {
	fake := newHeldOllama(script(
		finalTurn("cevap"),
		toolTurn("Write", `{"path":"a.txt","content":"x"}`),
		finalTurn("yazdım"),
		finalTurn("tuttum"),
	), 3)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()
	runTurn(t, f, "s-ana", "turn-a", "bir", 1)

	done := sessionlog.TurnCompleted
	// A CLI or bridge session: a log, no gateway conversation.
	seedSession(t, f, "s-cli", nil, seedTurn{"t1", done, false})
	// A completed turn whose saved conversation ends in a call without a
	// result (no live run writes that; the copy must still refuse it).
	seedSession(t, f, "s-yarim", []harness.Message{
		msg("user", "yaz", "t1"),
		{Role: "assistant", ToolCalls: []harness.ToolCall{{ID: "c1", Name: "Write", Input: json.RawMessage(`{}`)}}, TurnID: "t1"},
	}, seedTurn{"t1", done, false})
	seedSession(t, f, "s-kesik", []harness.Message{msg("user", "bir", "t1"), msg("assistant", "cevap", "t1")},
		seedTurn{"t1", done, false}, seedTurn{"t2", sessionlog.TurnInterrupted, false})

	for _, tc := range []struct {
		name, session, body string
		code                int
		reason              string
	}{
		{"cli session", "s-cli", ``, http.StatusConflict, "native konuşması yok"},
		{"unknown session", "s-yok", ``, http.StatusNotFound, "oturum bulunamadı"},
		{"invalid session id", "s$x", ``, http.StatusBadRequest, "geçersiz session_id"},
		{"invalid new id", "s-ana", `{"new_session_id":"../x"}`, http.StatusBadRequest, "geçersiz new_session_id"},
		{"new id is the parent", "s-ana", `{"new_session_id":"s-ana"}`, http.StatusConflict, "kullanımda"},
		{"new id has a log", "s-ana", `{"new_session_id":"s-cli"}`, http.StatusConflict, "kullanımda"},
		{"new id has a conversation", "s-ana", `{"new_session_id":"s-kesik"}`, http.StatusConflict, "kullanımda"},
		{"unknown turn", "s-ana", `{"turn_id":"turn-yok"}`, http.StatusNotFound, "böyle bir tur yok"},
		{"interrupted turn", "s-kesik", `{"turn_id":"t2"}`, http.StatusConflict, "tamamlanmamış"},
		{"tool call without result", "s-yarim", `{"turn_id":"t1"}`, http.StatusConflict, "araç çağrısı"},
		{"unknown field", "s-ana", `{"turn":"turn-a"}`, http.StatusBadRequest, "geçersiz JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, raw := postFork(t, f, tc.session, tc.body)
			if code != tc.code || !strings.Contains(raw, tc.reason) {
				t.Fatalf("= %d %s, want %d %q", code, raw, tc.code, tc.reason)
			}
		})
	}
	if w := f.do(t, http.MethodGet, "/v1/harness/sessions/s-ana/fork", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d", w.Code)
	}

	// A new id a turn is queued under, before anything of it is logged.
	if _, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: "cmd-sirada", SessionID: "s-sirada", Type: "turn.start", ActorKind: sessionlog.ActorClient,
		Payload: json.RawMessage(`{}`),
	}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if code, _, raw := postFork(t, f, "s-ana", `{"new_session_id":"s-sirada"}`); code != http.StatusConflict || !strings.Contains(raw, "kullanımda") {
		t.Fatalf("queued new id = %d %s", code, raw)
	}

	// An approval waiting.
	postTurn(t, f, turnBody(f, "s-ana", "cmd-onay", "turn-onay", "dosyayı yaz"))
	parked := waitForBrokerPending(t, f)
	if code, _, raw := postFork(t, f, "s-ana", ``); code != http.StatusConflict || !strings.Contains(raw, "onay bekleyen") {
		t.Fatalf("waiting approval = %d %s", code, raw)
	}
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`); w.Code != http.StatusOK {
		t.Fatalf("approval = %d: %s", w.Code, w.Body.String())
	}
	waitForCompletedTurnsOrDump(t, f, "s-ana", 2)

	// A turn running (its model request is held).
	postTurn(t, f, turnBody(f, "s-ana", "cmd-uzun", "turn-uzun", "bekle"))
	fake.waitEntered(t, 3)
	if code, _, raw := postFork(t, f, "s-ana", `{"turn_id":"turn-a"}`); code != http.StatusConflict || !strings.Contains(raw, "süren") {
		t.Fatalf("running turn = %d %s", code, raw)
	}
	fake.let(3)
	waitForCompletedTurnsOrDump(t, f, "s-ana", 3)
	waitForForkIdle(t, f, "s-ana")
	mustFork(t, f, "s-ana", `{"turn_id":"turn-a"}`)
}

// Criterion: a room participant's session branches into a session of its
// own: not a participant, and its turns are not charged to the room.
func TestForkOfARoomParticipantIsNotInTheRoom(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("odada cevap"), finalTurn("dalda cevap")))
	f := newHarnessFixture(t, fake.start(t))
	rooms := withRooms(t, f, "s-oda")
	stop := startWorker(t, f)
	defer stop()
	runTurn(t, f, "s-oda", "turn-oda", "selam", 1)
	turnsBefore, _ := roomUsage(t, f, rooms["s-oda"])

	branch := mustFork(t, f, "s-oda", `{"new_session_id":"s-oda-dal"}`)
	if _, found, err := f.deps.Engine.Room.RoomForSession(context.Background(), branch.SessionID); err != nil || found {
		t.Fatalf("branch is in a room: found=%v err=%v", found, err)
	}
	runTurn(t, f, branch.SessionID, "turn-dal", "dalda devam", 1)
	if turns, _ := roomUsage(t, f, rooms["s-oda"]); turns != turnsBefore {
		t.Fatalf("room turns %d -> %d after a branch turn", turnsBefore, turns)
	}
	participants, err := f.deps.Engine.Room.Participants(context.Background(), rooms["s-oda"])
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range participants {
		if p.SessionID == branch.SessionID {
			t.Fatalf("branch joined the room: %+v", p)
		}
	}
}

// Criterion: a steer the turn absorbed is in the branch once, still marked
// as joining the turn.
func TestForkOfATurnWithAnAbsorbedSteerCarriesItOnce(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk cevap"), finalTurn("steer cevabı"), finalTurn("ikinci")), 0)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-steer", "cmd-run", "turn-run", "başla"))
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", turnBody(f, "s-steer", "cmd-steer", "turn-steer", "bunu da yap"))
	fake.let(0)
	waitForCompletedTurnsOrDump(t, f, "s-steer", 1)
	runTurn(t, f, "s-steer", "turn-2", "sonra", 2)

	branch := mustFork(t, f, "s-steer", `{"turn_id":"turn-run"}`)
	got := savedConversation(t, f, branch.SessionID)
	if countContent(got, harness.RoleUser, "bunu da yap") != 1 || countContent(got, harness.RoleUser, "sonra") != 0 {
		t.Fatalf("branch = %+v", got)
	}
	if !containsMessage(got, harness.Message{Role: harness.RoleUser, Content: "bunu da yap", MidTurn: true}) {
		t.Fatalf("steer lost its mid-turn mark: %+v", got)
	}
}

// Criterion: a branch turn that reuses one of the parent's turn ids and is
// retried before it saved anything runs the model: the copied messages do
// not carry the parent's turn ids, so N39 does not take them for the
// branch turn's own saved result.
func TestForkedMessagesDoNotCountAsABranchTurnsSavedResult(t *testing.T) {
	var mu sync.Mutex
	failedOnce := false
	fake := newHeldOllama(func(idx int) (int, string) {
		if idx == 1 {
			mu.Lock()
			defer mu.Unlock()
			if !failedOnce {
				failedOnce = true
				return http.StatusBadRequest, "geçici hata"
			}
		}
		if idx == 0 {
			return http.StatusOK, finalTurn("ana cevap")
		}
		return http.StatusOK, finalTurn("dal cevabı")
	})
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorkerAttempts(t, f, 3)
	defer stop()
	runTurn(t, f, "s-ana", "turn-a", "bir", 1)
	branch := mustFork(t, f, "s-ana", ``)

	postTurn(t, f, turnBody(f, branch.SessionID, "cmd-dal", "turn-a", "dalda"))
	waitForCompletedTurnsOrDump(t, f, branch.SessionID, 1)
	got := savedConversation(t, f, branch.SessionID)
	if countContent(got, harness.RoleAssistant, "dal cevabı") != 1 || countContent(got, harness.RoleUser, "dalda") != 1 {
		t.Fatalf("branch turn did not run again after its failed attempt: %+v (requests %d)", got, fake.count())
	}
}

// Criterion (-race): branching while turns run on the parent never yields a
// torn or inconsistent copy: every branch is a whole prefix of the parent's
// final conversation ending at a turn boundary.
func TestForkWhileTheParentRunsTurns(t *testing.T) {
	fake := newHeldOllama(script())
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()
	runTurn(t, f, "s-yaris", "turn-0", "başla", 1)

	const turns = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	var branches []harnessForkResponse
	stopForks := make(chan struct{})
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stopForks:
					return
				default:
				}
				body := ``
				if i%2 == 1 {
					body = `{"turn_id":"turn-0"}`
				}
				w := f.do(t, http.MethodPost, "/v1/harness/sessions/s-yaris/fork", body)
				switch w.Code {
				case http.StatusCreated:
					var resp harnessForkResponse
					if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					branches = append(branches, resp)
					mu.Unlock()
				case http.StatusConflict:
				default:
					t.Errorf("fork = %d: %s", w.Code, w.Body.String())
					return
				}
			}
		}(g)
	}
	for i := 1; i <= turns; i++ {
		runTurn(t, f, "s-yaris", fmt.Sprintf("turn-%d", i), fmt.Sprintf("adım %d", i), i+1)
	}
	close(stopForks)
	wg.Wait()

	stamped := savedConversation(t, f, "s-yaris")
	final := withoutBookkeeping(stamped)
	if len(branches) == 0 {
		t.Fatal("no fork succeeded")
	}
	for _, b := range branches {
		got := savedConversation(t, f, b.SessionID)
		if len(got) != b.Messages || len(got) == 0 || len(got)%2 != 0 || !reflect.DeepEqual(got, final[:len(got)]) {
			t.Fatalf("branch %s (%+v) is not a whole prefix: %+v", b.SessionID, b, got)
		}
		if stamped[len(got)-1].TurnID != b.ForkedFrom.TurnID {
			t.Fatalf("branch %s names %q but ends at %q", b.SessionID, b.ForkedFrom.TurnID, stamped[len(got)-1].TurnID)
		}
		if _, created := forkOrigin(t, f, b.SessionID); created != 1 {
			t.Fatalf("branch %s session.created × %d", b.SessionID, created)
		}
	}
}

// cliTurnExecutor plays a CLI that answers every turn at once and names its
// own session in done, as the Claude and Codex parsers do.
type cliTurnExecutor struct{}

func (cliTurnExecutor) Run(context.Context, accounts.Account, string, []string, string, *agents.Agent) (router.Result, error) {
	return router.Result{}, nil
}

func (cliTurnExecutor) RunStream(_ context.Context, _ accounts.Account, _ string, _ []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	onEvent(router.StreamEvent{Type: "text", Delta: "cli cevabı"})
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "cli-oturum"})
	return router.Result{}, nil
}

// Criterion: the engine is chosen per turn, so one session can run native
// turns and then a CLI turn, which leaves the native conversation stale. A
// branch from the end (the CLI turn) or from the CLI turn is refused, and so
// is one from a native turn after it (the native conversation skipped it); a
// native turn before the CLI turn still branches, with exactly the prefix the
// native loop held at that turn.
func TestForkOfASessionThatRanNativeThenCLI(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("cevap bir"), finalTurn("cevap iki"), finalTurn("cevap dört")))
	f := newHarnessFixture(t, fake.start(t))
	if err := f.deps.Engine.Accounts.Add(accounts.Account{
		ID: claudeInputAccount, Brand: "claude", Command: "claude", Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{
		ID: claudeInputAgent, Name: "Claude CLI", Brand: "claude", AccountID: claudeInputAccount, Engine: agents.EngineCLI,
	}); err != nil {
		t.Fatal(err)
	}
	f.deps.Router = router.New(f.deps.Engine.Accounts, cliTurnExecutor{}, receipt.NewWriter(t.TempDir()),
		router.WithAgents(f.deps.Engine.Agents))
	stop := startWorker(t, f)
	defer stop()

	runTurn(t, f, "s-karma", "turn-a", "bir", 1)
	runTurn(t, f, "s-karma", "turn-b", "iki", 2)
	native := savedConversation(t, f, "s-karma")
	postTurn(t, f, claudeBody(f, "s-karma", "cmd-turn-c", "turn-c", "üç"))
	waitForCompletedTurnsOrDump(t, f, "s-karma", 3)
	waitInboxStatus(t, f, "cmd-turn-c", "completed")
	if ev := terminalEvent(t, f, "s-karma", "turn-c"); !strings.Contains(string(ev.Payload), `"cli_session_id":"cli-oturum"`) {
		t.Fatalf("the CLI turn ended %s %s", ev.Type, ev.Payload)
	}
	if got := savedConversation(t, f, "s-karma"); !reflect.DeepEqual(got, native) {
		t.Fatalf("the CLI turn changed the native conversation: %+v", got)
	}

	for _, body := range []string{``, `{"turn_id":"turn-c"}`} {
		if code, _, raw := postFork(t, f, "s-karma", body); code != http.StatusConflict || !strings.Contains(raw, "tur CLI ya da bridge motoruyla koştu") {
			t.Fatalf("after a CLI turn, fork %s = %d %s", body, code, raw)
		}
	}
	mid := mustFork(t, f, "s-karma", `{"turn_id":"turn-b"}`)
	if mid.ForkedFrom.TurnID != "turn-b" || mid.Messages != 4 || !reflect.DeepEqual(savedConversation(t, f, mid.SessionID), withoutBookkeeping(native)) {
		t.Fatalf("native prefix before the CLI turn = %+v", mid)
	}

	// Native again: its conversation went on from turn-b without turn-c.
	runTurn(t, f, "s-karma", "turn-d", "dört", 4)
	for _, body := range []string{``, `{"turn_id":"turn-d"}`} {
		if code, _, raw := postFork(t, f, "s-karma", body); code != http.StatusConflict || !strings.Contains(raw, "bu turdan önce CLI ya da bridge") {
			t.Fatalf("native after CLI, fork %s = %d %s", body, code, raw)
		}
	}
	mustFork(t, f, "s-karma", `{"turn_id":"turn-a"}`)
}

// Criterion: a completed turn missing from the native conversation between
// stamped ones (another engine's turn whose turn.completed names no CLI
// session) makes the later turns unbranchable; turns before it still branch.
func TestForkRefusesAPrefixThatSkipsACompletedTurn(t *testing.T) {
	conv := []harness.Message{
		msg("user", "bir", "t1"), msg("assistant", "cevap bir", "t1"),
		msg("user", "üç", "t3"), msg("assistant", "cevap üç", "t3"),
	}
	h := forkHistory{
		order:           map[string]int{"t1": 0, "t2": 1, "t3": 2},
		completed:       map[string]bool{"t1": true, "t2": true, "t3": true},
		cli:             map[string]bool{},
		latestCompleted: "t3",
	}
	var refused *forkError
	for _, turn := range []string{"", "t3"} {
		if _, _, err := h.cut(conv, turn); !errors.As(err, &refused) || !strings.Contains(refused.msg, "içermiyor") {
			t.Fatalf("cut %q = %v", turn, err)
		}
	}
	if _, _, err := h.cut(conv, "t2"); !errors.As(err, &refused) || !strings.Contains(refused.msg, "kayıtlı değil") {
		t.Fatalf("cut t2 = %v", err)
	}
	prefix, turn, err := h.cut(conv, "t1")
	if err != nil || turn != "t1" || len(prefix) != 2 {
		t.Fatalf("cut t1 = %+v %q %v", prefix, turn, err)
	}
}

// forkLoadHook sets afterForkConversationLoad for one test and counts its
// calls (one per snapshot attempt).
func forkLoadHook(t *testing.T, fn func(call int)) *int {
	t.Helper()
	calls := 0
	afterForkConversationLoad = func(string) {
		calls++
		if fn != nil {
			fn(calls)
		}
	}
	t.Cleanup(func() { afterForkConversationLoad = nil })
	return &calls
}

// A native turn that starts and completes between the load of the parent's
// conversation and the read of its log: the branch is either the whole new
// conversation named by that turn, or refused; never the old conversation
// under the new turn's name.
func checkForkAcrossATurnBetweenTheReads(t *testing.T, stampedSeed bool) {
	fake := newHeldOllama(script(finalTurn("cevap üç")))
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()
	stamp := func(id string) string {
		if stampedSeed {
			return id
		}
		return ""
	}
	conv := []harness.Message{
		msg("user", "bir", stamp("t1")), msg("assistant", "cevap bir", stamp("t1")),
		msg("user", "iki", stamp("t2")), msg("assistant", "cevap iki", stamp("t2")),
	}
	done := sessionlog.TurnCompleted
	seedSession(t, f, "s-arada", conv, seedTurn{"t1", done, false}, seedTurn{"t2", done, false})

	calls := forkLoadHook(t, func(call int) {
		if call == 1 {
			runTurn(t, f, "s-arada", "t3", "üç", 3)
		}
	})
	code, res, raw := postFork(t, f, "s-arada", ``)
	final := savedConversation(t, f, "s-arada")
	if len(final) != 6 || final[5].TurnID != "t3" {
		t.Fatalf("the turn between the reads did not save: %+v", final)
	}
	switch code {
	case http.StatusCreated:
		got := savedConversation(t, f, res.SessionID)
		if res.ForkedFrom.TurnID != "t3" || res.Messages != 6 || !reflect.DeepEqual(got, withoutBookkeeping(final)) {
			t.Fatalf("branch across the turn = %+v: %+v", res, got)
		}
	case http.StatusConflict:
	default:
		t.Fatalf("fork = %d %s", code, raw)
	}
	// Nothing moves on the second read: the snapshot is taken there.
	if code != http.StatusCreated || *calls != 2 {
		t.Fatalf("fork = %d after %d reads: %s", code, *calls, raw)
	}
}

func TestForkAcrossATurnBetweenTheReadsOfAnUnstampedConversation(t *testing.T) {
	checkForkAcrossATurnBetweenTheReads(t, false)
}

func TestForkAcrossATurnBetweenTheReadsOfAStampedConversation(t *testing.T) {
	checkForkAcrossATurnBetweenTheReads(t, true)
}

// Criterion: with nothing moving, the conversation and the log are read once.
func TestForkOfAQuietSessionReadsOnce(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	conv := []harness.Message{msg("user", "bir", "t1"), msg("assistant", "cevap bir", "t1")}
	seedSession(t, f, "s-sakin", conv, seedTurn{"t1", sessionlog.TurnCompleted, false})
	calls := forkLoadHook(t, nil)
	if res := mustFork(t, f, "s-sakin", ``); res.ForkedFrom.TurnID != "t1" || res.Messages != 2 {
		t.Fatalf("fork = %+v", res)
	}
	if *calls != 1 {
		t.Fatalf("reads = %d", *calls)
	}
}

// Criterion: a session whose log moves on every read is refused as busy
// after a bounded number of reads.
func TestForkOfASessionThatKeepsMovingIsRefused(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	conv := []harness.Message{msg("user", "bir", "t1"), msg("assistant", "cevap bir", "t1")}
	seedSession(t, f, "s-hareketli", conv, seedTurn{"t1", sessionlog.TurnCompleted, false})
	calls := forkLoadHook(t, func(call int) {
		turn := fmt.Sprintf("x%d", call)
		for _, typ := range []sessionlog.Type{sessionlog.TurnStarted, sessionlog.TurnFailed} {
			if _, err := f.events.Append(context.Background(), sessionlog.Event{SessionID: "s-hareketli", Type: typ, TurnID: turn}); err != nil {
				t.Error(err)
			}
		}
	})
	code, _, raw := postFork(t, f, "s-hareketli", ``)
	if code != http.StatusConflict || !strings.Contains(raw, "meşgul") {
		t.Fatalf("moving session = %d %s", code, raw)
	}
	if *calls != forkSnapshotAttempts {
		t.Fatalf("reads = %d, want %d", *calls, forkSnapshotAttempts)
	}
}
