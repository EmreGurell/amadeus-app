package httpapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
)

// H3.6d: a native main chat's reasoning effort.

const effortModelList = `{"data":[
	{"id":"vendor/m","context_length":200000,"effort":{"supported_levels":["low","high"],"default_level":"high"}},
	{"id":"vendor/plain","context_length":200000}]}`

func (l *fakeLLM) raw(t *testing.T, i int) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.raws) {
		t.Fatalf("provider got %d requests, want more than %d", len(l.raws), i)
	}
	return l.raws[i]
}

// The chosen effort goes with every request of the turn, the tool loop's later
// ones too, and with a resumed chat's turn when the client sends it again; a
// turn without one sends no reasoning field.
func TestNativeChatEffortReachesEveryRequest(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.models = effortModelList
	if err := os.WriteFile(filepath.Join(f.workDir, "a.txt"), []byte("içerik"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.llm.queue(sseTools(llmCall{"call_r", "Read", `{"path":"a.txt"}`}), sseText("okudum"))
	s := f.start(t, map[string]any{"effort": "high"})
	session := s.expect(t, "session")[0]
	if done := eventsOfTypeTurn(s.rest(t), "done"); len(done) != 1 {
		t.Fatalf("turn: %s", turnEventTypes(s.events))
	}
	if f.llm.count() != 2 {
		t.Fatalf("%d requests", f.llm.count())
	}
	for i := 0; i < 2; i++ {
		if raw := f.llm.raw(t, i); !strings.HasSuffix(raw, `,"reasoning_effort":"high"}`) {
			t.Fatalf("request %d without the effort: ...%s", i, raw[max(0, len(raw)-80):])
		}
	}

	f.llm.queue(sseText("yine"))
	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ikinci", "effort": "low"})
	s2.rest(t)
	if raw := f.llm.raw(t, 2); !strings.HasSuffix(raw, `,"reasoning_effort":"low"}`) {
		t.Fatalf("resumed turn: ...%s", raw[max(0, len(raw)-80):])
	}

	f.llm.queue(sseText("üçüncü"))
	s3 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "üçüncü"})
	s3.rest(t)
	if raw := f.llm.raw(t, 3); strings.Contains(raw, "reasoning") {
		t.Fatalf("a turn without an effort sent one: %s", raw)
	}
	// The gateway keeps no effort of its own: the chat's record has none.
	if rec := recordFile(t, f, session.CLISessionID); strings.Contains(rec, "effort") {
		t.Fatalf("record %s", rec)
	}
}

// A refused effort is a 400 before anything happens: no request to the
// provider, a new chat leaves no record, alias, conversation or scratch
// folder, a resumed one keeps its bytes (no mark) and is not left busy, and
// the text never quotes what the client sent unchecked.
func TestNativeChatEffortRefusalsLeaveNothing(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.models = effortModelList
	// LM Studio's preset has no place for an effort.
	lm := fmt.Sprintf(`{"id":"lm-1","brand":"lmstudio","local":true,"active":true,"base_url":%q}`, f.llmURL+"/v1")
	if rec := f.do(t, http.MethodPost, "/v1/accounts", lm); rec.Code != http.StatusCreated {
		t.Fatalf("lmstudio account: %d %s", rec.Code, rec.Body.String())
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "lm", Name: "LM", Brand: "lmstudio", Engine: agents.EngineNative, AccountID: "lm-1", Model: "vendor/m"}); err != nil {
		t.Fatal(err)
	}
	cli, sessionID := f.firstTurn(t)
	recordsBefore := chatRecordFiles(t, f.sessions)
	recordBefore := recordFile(t, f, cli)
	workspaceBefore, _ := os.ReadDir(f.sessions.workspace)
	store, _ := f.sessions.nativeConversations()
	conversationsBefore, _ := os.ReadDir(store.Dir())

	odd := `hi"gh<x>`
	long := strings.Repeat("h", 40)
	for name, tc := range map[string]struct {
		extra map[string]any
		want  string
	}{
		"not listed":        {map[string]any{"effort": "xhigh"}, "geçerli düzeyler: low, high"},
		"model lists none":  {map[string]any{"effort": "low", "model": "vendor/plain"}, "efor düzeyleri bilinmiyor"},
		"odd characters":    {map[string]any{"effort": odd}, "Geçersiz efor değeri"},
		"too long":          {map[string]any{"effort": long}, "Geçersiz efor değeri"},
		"preset takes none": {map[string]any{"effort": "low", "agent_id": "lm"}, "efor seçimini desteklemiyor"},
	} {
		for variant, more := range map[string]map[string]any{
			"new chat":         {"workdir": nil, "prompt": "ilk"},
			"new chat, folder": {"prompt": "ilk"},
			"resumed chat":     {"cli_session_id": cli, "prompt": "ikinci"},
		} {
			if tc.extra["agent_id"] == "lm" && variant == "resumed chat" {
				continue // another agent's chat
			}
			extra := map[string]any{}
			for k, v := range more {
				extra[k] = v
			}
			for k, v := range tc.extra {
				extra[k] = v
			}
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
			body := rec.Body.String()
			if rec.Code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
				t.Errorf("%s, %s: %d %s", name, variant, rec.Code, body)
			}
			if strings.Contains(body, "xhigh") || strings.Contains(body, "<x>") || strings.Contains(body, `hi\"gh`) || strings.Contains(body, long) {
				t.Errorf("%s, %s: the refusal quotes the request: %s", name, variant, body)
			}
			assertNoKey(t, name, body)
		}
	}
	if got := chatRecordFiles(t, f.sessions); strings.Join(got, ",") != strings.Join(recordsBefore, ",") {
		t.Fatalf("records %v, before %v", got, recordsBefore)
	}
	if got, _ := os.ReadDir(f.sessions.workspace); len(got) != len(workspaceBefore) {
		t.Fatalf("scratch folders %d, before %d", len(got), len(workspaceBefore))
	}
	if got, _ := os.ReadDir(store.Dir()); len(got) != len(conversationsBefore) {
		t.Fatalf("conversations %d, before %d", len(got), len(conversationsBefore))
	}
	if got := recordFile(t, f, cli); got != recordBefore {
		t.Fatalf("record %s, before %s", got, recordBefore)
	}
	if !f.deps.startSession(sessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(sessionID)
	if f.llm.count() != 1 {
		t.Fatalf("a refused turn reached the provider: %d", f.llm.count())
	}
	// The chat goes on, with an effort it takes.
	f.llm.queue(sseText("tamam"))
	s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "ikinci", "effort": "high"})
	if done := eventsOfTypeTurn(s.rest(t), "done"); len(done) != 1 {
		t.Fatalf("resume: %s", turnEventTypes(s.events))
	}
}

// A manual compaction's summary request carries no effort, whatever the
// client sends with it; the effort is not checked against the list there
// either (nothing is sent).
func TestNativeChatCompactSendsNoEffort(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.models = effortModelList
	session := chatWithTurns(t, f, 6)
	f.llm.queue(sseText("ÖZET: altı soru."))
	s := f.start(t, f.compactBody(session.CLISessionID, map[string]any{"effort": "xhigh"}))
	s.expect(t, "session", "compacting", "compact", "done")
	s.rest(t)
	summary := f.llm.raw(t, f.llm.count()-1)
	if !strings.Contains(summary, summaryInstructionStart) || strings.Contains(summary, "reasoning") {
		t.Fatalf("summary request: ...%s", summary[max(0, len(summary)-120):])
	}
}

// The bridge keeps its refusal: an agent of claude or codex (whatever its
// engine) takes no effort on the main chat, and fast stays refused on a
// native agent (TestNativeChatRefusals).
func TestEffortStillRefusedForBridgeAgents(t *testing.T) {
	f := newNativeChatFixture(t)
	for _, a := range []agents.Agent{
		{ID: "claude-native", Name: "C", Brand: "claude", Engine: agents.EngineNative},
		{ID: "codex-cli", Name: "X", Brand: "codex"},
	} {
		if err := f.deps.Engine.Agents.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"claude-native", "codex-cli", "yok"} {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"agent_id": id, "effort": "high"}))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "effort cannot be used with agent_id") {
			t.Errorf("%s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	if f.llm.count() != 0 {
		t.Fatalf("a refused turn reached the provider: %d", f.llm.count())
	}
}
