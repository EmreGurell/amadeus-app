package httpapi

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H3.2b: a native main chat's branch starts from a real copy of its parent's
// conversation when it can, and from the client's rebuilt context otherwise.

// rebuiltContext is what the client sends as the branch's prompt: the
// parent's history as text, which a real branch must not send again.
const rebuiltContext = "YENIDEN-KURULAN-BAGLAM önceki konuşma\n\ndal sorusu"

// nativeTurnDone runs one turn and returns its session and done events.
func nativeTurnDone(t *testing.T, f *nativeChatFixture, extra map[string]any) (session, done turnregistry.Event) {
	t.Helper()
	s := f.start(t, extra)
	session = s.expect(t, "session")[0]
	dones := eventsOfTypeTurn(s.rest(t), "done")
	if len(dones) != 1 {
		t.Fatalf("turn: %s", turnEventTypes(s.events))
	}
	return session, dones[0]
}

func nativeForkExtra(parentCLI, anchor string, extra map[string]any) map[string]any {
	body := map[string]any{"prompt": rebuiltContext, "display_prompt": "dal sorusu",
		"fork": map[string]any{"cli_session_id": parentCLI, "anchor": anchor, "prompt": "dal sorusu"}}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// parentChat is a parent's state on disk, compared byte for byte.
type parentChat struct {
	cli, sessionID string
	record         string
	conversation   []byte
}

func snapshotParent(t *testing.T, f *nativeChatFixture, cli, sessionID string) parentChat {
	t.Helper()
	return parentChat{cli: cli, sessionID: sessionID, record: recordFile(t, f, cli), conversation: conversationFile(t, f, sessionID)}
}

func (p parentChat) assertUnchanged(t *testing.T, f *nativeChatFixture) {
	t.Helper()
	if got := recordFile(t, f, p.cli); got != p.record {
		t.Fatalf("parent record changed:\n%s\n%s", p.record, got)
	}
	if got := conversationFile(t, f, p.sessionID); string(got) != string(p.conversation) {
		t.Fatalf("parent conversation changed")
	}
}

// requestTexts is every message text of a provider request, joined.
func requestTexts(req llmRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Role + ":" + m.text() + "\n")
	}
	return b.String()
}

// twoTurnParent: a first turn that calls a tool, a second with words a
// branch at the first must never see.
func twoTurnParent(t *testing.T, f *nativeChatFixture, extra map[string]any) (session, first, second turnregistry.Event) {
	t.Helper()
	f.llm.queue(sseTools(llmCall{"call_g", "Glob", `{"pattern":"*"}`}), sseText("birinci yanıt"), sseText("ikinci yanıt GELECEK"))
	firstExtra := map[string]any{"prompt": "birinci soru"}
	for k, v := range extra {
		firstExtra[k] = v
	}
	session, first = nativeTurnDone(t, f, firstExtra)
	secondExtra := map[string]any{"prompt": "ikinci soru GELECEK", "cli_session_id": session.CLISessionID}
	for k, v := range extra {
		secondExtra[k] = v
	}
	_, second = nativeTurnDone(t, f, secondExtra)
	return session, first, second
}

// (1, 5, 8) A branch at the first turn of a two-turn chat with a tool call.
func TestNativeChatForkBranchesTheConversation(t *testing.T) {
	f := newNativeChatFixture(t)
	session, first, second := twoTurnParent(t, f, nil)
	if !nativeForkAnchorPattern.MatchString(first.ForkAnchor) || first.ForkAnchor == second.ForkAnchor {
		t.Fatalf("anchors %q %q", first.ForkAnchor, second.ForkAnchor)
	}
	parent := snapshotParent(t, f, session.CLISessionID, session.SessionID)
	requests := f.llm.count()

	f.llm.queue(sseText("dal yanıtı"))
	s := f.start(t, nativeForkExtra(session.CLISessionID, first.ForkAnchor, nil))
	branch := s.expect(t, "session")[0]
	if branch.ForkMode != router.ForkModeSession || branch.SessionID == session.SessionID || branch.CLISessionID == session.CLISessionID ||
		!chatForkIDPattern.MatchString(branch.CLISessionID) {
		t.Fatalf("branch session %+v", branch.StreamEvent)
	}
	dones := eventsOfTypeTurn(s.rest(t), "done")
	if len(dones) != 1 || dones[0].ForkAnchor != s.turnID || dones[0].CLISessionID != branch.CLISessionID {
		t.Fatalf("branch done %s", turnEventTypes(s.events))
	}
	req := f.llm.request(t, requests)
	assertValidHistory(t, req)
	var roles []string
	for _, m := range req.Messages {
		if m.Role != "system" {
			roles = append(roles, m.Role+":"+m.text())
		}
	}
	if got := strings.Join(roles, "|"); got != "user:birinci soru|assistant:|tool:"+toolResultText(t, req)+"|assistant:birinci yanıt|user:dal sorusu" {
		t.Fatalf("branch request %q", got)
	}
	if texts := requestTexts(req); strings.Contains(texts, "GELECEK") || strings.Contains(texts, "YENIDEN-KURULAN") {
		t.Fatalf("branch request carries the later turn or the rebuilt context:\n%s", texts)
	}
	parent.assertUnchanged(t, f)
	saved := f.conversation(t, branch.SessionID)
	if len(saved) != 6 || saved[4].Content != "dal sorusu" || saved[5].Content != "dal yanıtı" {
		t.Fatalf("branch conversation %+v", saved)
	}
	var branchMeta chatMetadata
	f.sessions.mu.Lock()
	branchMeta, _, _ = f.sessions.readAliasLocked(chatAlias(branch.CLISessionID, "openai-compat"))
	f.sessions.mu.Unlock()
	parentMeta, _ := f.sessions.chatMetadataForCLI(session.CLISessionID)
	if branchMeta.AccountID != parentMeta.AccountID || branchMeta.Endpoint != parentMeta.Endpoint || branchMeta.WorkDir != parentMeta.WorkDir ||
		branchMeta.HistoryUnsaved {
		t.Fatalf("branch record %+v, parent %+v", branchMeta, parentMeta)
	}

	// The branch goes on as a chat of its own.
	f.llm.queue(sseText("dal devam"))
	nativeTurnDone(t, f, map[string]any{"cli_session_id": branch.CLISessionID, "prompt": "dal ikinci"})
	if got := userTexts(f.llm.request(t, f.llm.count()-1)); strings.Join(got, "|") != "birinci soru|dal sorusu|dal ikinci" {
		t.Fatalf("branch follow-up %q", got)
	}
	// And so does the parent, without the branch.
	f.llm.queue(sseText("ana devam"))
	nativeTurnDone(t, f, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ana üçüncü"})
	if got := userTexts(f.llm.request(t, f.llm.count()-1)); strings.Join(got, "|") != "birinci soru|ikinci soru GELECEK|ana üçüncü" {
		t.Fatalf("parent follow-up %q", got)
	}

	// A branch of the branch at a turn it inherited.
	f.llm.queue(sseText("torun"))
	again := f.start(t, nativeForkExtra(branch.CLISessionID, first.ForkAnchor, nil))
	if ev := again.expect(t, "session")[0]; ev.ForkMode != router.ForkModeSession {
		t.Fatalf("branch of a branch %+v", ev.StreamEvent)
	}
	again.rest(t)
	if got := userTexts(f.llm.request(t, f.llm.count()-1)); strings.Join(got, "|") != "birinci soru|dal sorusu" {
		t.Fatalf("branch of a branch %q", got)
	}
}

func toolResultText(t *testing.T, req llmRequest) string {
	t.Helper()
	for _, m := range req.Messages {
		if m.Role == "tool" {
			return m.text()
		}
	}
	t.Fatal("no tool result")
	return ""
}

// assertRebuilt: the turn ran as a new chat on the rebuilt context, as
// before H3.2b.
func assertRebuilt(t *testing.T, f *nativeChatFixture, extra map[string]any, wantMode string) turnregistry.Event {
	t.Helper()
	requests := f.llm.count()
	f.llm.queue(sseText("yeni sohbet"))
	s := f.start(t, extra)
	session := s.expect(t, "session")[0]
	if session.ForkMode != wantMode {
		t.Fatalf("fork_mode %q, want %q", session.ForkMode, wantMode)
	}
	if len(eventsOfTypeTurn(s.rest(t), "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(s.events))
	}
	req := f.llm.request(t, requests)
	if got := userTexts(req); len(got) != 1 || got[0] != rebuiltContext {
		t.Fatalf("rebuilt request users %q", got)
	}
	if saved := f.conversation(t, session.SessionID); len(saved) != 2 {
		t.Fatalf("rebuilt chat conversation %d", len(saved))
	}
	return session
}

// (4) Every branch that cannot be real runs on the rebuilt context, in the
// same request, and leaves the parent as it was.
func TestNativeChatForkFallsBackToTheRebuiltContext(t *testing.T) {
	f := newNativeChatFixture(t)
	session, first, second := twoTurnParent(t, f, nil)
	parent := snapshotParent(t, f, session.CLISessionID, session.SessionID)
	cli := session.CLISessionID
	for name, tc := range map[string]struct {
		extra map[string]any
		mode  string
	}{
		"unknown parent":   {nativeForkExtra("11111111-2222-4333-8444-555555555555", first.ForkAnchor, nil), router.ForkModeRebuilt},
		"another agent":    {nativeForkExtra(cli, first.ForkAnchor, map[string]any{"agent_id": "medea"}), router.ForkModeRebuilt},
		"another folder":   {nativeForkExtra(cli, first.ForkAnchor, map[string]any{"workdir": t.TempDir()}), router.ForkModeRebuilt},
		"no folder":        {nativeForkExtra(cli, first.ForkAnchor, map[string]any{"workdir": nil}), router.ForkModeRebuilt},
		"unknown anchor":   {nativeForkExtra(cli, "turn-ap-0123456789abcdef", nil), router.ForkModeRebuilt},
		"a CLI's uuid":     {nativeForkExtra(cli, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", nil), router.ForkModeRebuilt},
		"malformed anchor": {nativeForkExtra(cli, "turn-ap-../../x", nil), ""},
		"too long anchor":  {nativeForkExtra(cli, second.ForkAnchor+"0", nil), ""},
	} {
		t.Run(name, func(t *testing.T) {
			assertRebuilt(t, f, tc.extra, tc.mode)
			parent.assertUnchanged(t, f)
		})
	}

	// No account serves the parent's endpoint any more: the agent now runs
	// on an account elsewhere (the same server under another name, so the
	// rebuilt chat still reaches it), its old accounts are disabled
	// (H3.2c: an agent that merely moved still branches on the parent's).
	other := fmt.Sprintf(`{"id":"oc-3","brand":"openai-compat","auth":"api-key","api_key":%q,"active":true,"base_url":%q}`,
		nativeTestKey, strings.Replace(f.llmURL, "127.0.0.1", "localhost", 1)+"/v1")
	if rec := f.do(t, http.MethodPost, "/v1/accounts", other); rec.Code != http.StatusCreated {
		t.Fatalf("account oc-3: %d %s", rec.Code, rec.Body.String())
	}
	setAccountsActive(t, f, false, "oc-1", "oc-2")
	agent, _ := f.deps.Engine.Agents.Resolve("kirke")
	agent.AccountID = "oc-3"
	if err := f.deps.Engine.Agents.Update(agent.ID, agent); err != nil {
		t.Fatal(err)
	}
	assertRebuilt(t, f, nativeForkExtra(cli, first.ForkAnchor, nil), router.ForkModeRebuilt)
	agent.AccountID = "oc-1"
	if err := f.deps.Engine.Agents.Update(agent.ID, agent); err != nil {
		t.Fatal(err)
	}
	setAccountsActive(t, f, true, "oc-1", "oc-2")
	parent.assertUnchanged(t, f)

	// A parent whose last turn is not known to be saved.
	f.sessions.mu.Lock()
	rec := f.sessions.records[chatAlias(cli, "openai-compat")]
	f.sessions.mu.Unlock()
	if err := f.sessions.markNativeTurn(rec, rec.ReadAttachments); err != nil {
		t.Fatal(err)
	}
	assertRebuilt(t, f, nativeForkExtra(cli, first.ForkAnchor, nil), router.ForkModeRebuilt)
	if err := f.sessions.clearNativeTurn(rec, ""); err != nil {
		t.Fatal(err)
	}

	// A tool call without its result at the cut.
	store, _ := f.sessions.nativeConversations()
	conv := f.conversation(t, session.SessionID)
	var broken []harness.Message
	for _, m := range conv {
		if m.Role != harness.RoleTool {
			broken = append(broken, m)
		}
	}
	if err := store.Save(session.SessionID, broken); err != nil {
		t.Fatal(err)
	}
	assertRebuilt(t, f, nativeForkExtra(cli, first.ForkAnchor, nil), router.ForkModeRebuilt)
	if err := store.Save(session.SessionID, conv); err != nil {
		t.Fatal(err)
	}

	// The parent is running a turn.
	release := make(chan struct{})
	f.llm.queue(func(w http.ResponseWriter) { <-release; sseText("geç yanıt")(w) })
	before := f.llm.count()
	running := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "üçüncü"})
	running.expect(t, "session")
	waitForRequests(t, f, before+1)
	assertRebuilt(t, f, nativeForkExtra(cli, first.ForkAnchor, nil), router.ForkModeRebuilt)
	close(release)
	running.rest(t)

	// A stopped turn: its anchor never came with a done, and its last
	// message carries no end.
	release = make(chan struct{})
	f.llm.queue(func(w http.ResponseWriter) { <-release })
	stopped := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "durdurulacak"})
	stopped.expect(t, "session")
	f.cancelTurn(t, stopped.turnID)
	stopped.rest(t)
	close(release)
	assertRebuilt(t, f, nativeForkExtra(cli, stopped.turnID, nil), router.ForkModeRebuilt)
}

// waitForRequests waits until the provider has had n requests.
func waitForRequests(t *testing.T, f *nativeChatFixture, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for f.llm.count() < n {
		if time.Now().After(deadline) {
			t.Fatalf("provider has %d requests, want %d", f.llm.count(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// (3) A compacted conversation: a branch at an earlier turn would carry the
// summary of what came after it, so it is rebuilt; at the last turn the copy
// is the whole conversation and the branch is real.
func TestNativeChatForkAndCompaction(t *testing.T) {
	t.Run("manual", func(t *testing.T) {
		f := newNativeChatFixture(t)
		f.llm.mu.Lock()
		f.llm.models = largeWindowModels
		f.llm.mu.Unlock()
		var session turnregistry.Event
		var anchors []string
		for i := 0; i < 6; i++ {
			f.llm.queue(sseText("yanıt " + strings.Repeat("y", 1500)))
			extra := map[string]any{"prompt": "soru " + strings.Repeat("s", 600)}
			if i > 0 {
				extra["cli_session_id"] = session.CLISessionID
			}
			ev, done := nativeTurnDone(t, f, extra)
			if i == 0 {
				session = ev
			}
			anchors = append(anchors, done.ForkAnchor)
		}
		f.llm.queue(sseText("ÖZET-GIZLI: altı soru soruldu"))
		s := f.start(t, f.compactBody(session.CLISessionID, nil))
		s.expect(t, "session", "compacting", "compact", "done")
		s.rest(t)
		if saved := f.conversation(t, session.SessionID); !saved[0].Summary || saved[0].TurnID != "" {
			t.Fatalf("manual summary %+v", saved[0])
		}
		parent := snapshotParent(t, f, session.CLISessionID, session.SessionID)

		for _, anchor := range anchors[:5] {
			before := f.llm.count()
			assertRebuilt(t, f, nativeForkExtra(session.CLISessionID, anchor, nil), router.ForkModeRebuilt)
			if strings.Contains(requestTexts(f.llm.request(t, before)), "ÖZET-GIZLI") {
				t.Fatal("an early branch got the summary")
			}
		}
		f.llm.queue(sseText("son dal"))
		last := f.start(t, nativeForkExtra(session.CLISessionID, anchors[5], nil))
		if ev := last.expect(t, "session")[0]; ev.ForkMode != router.ForkModeSession {
			t.Fatalf("branch at the last turn %+v", ev.StreamEvent)
		}
		last.rest(t)
		if texts := requestTexts(f.llm.request(t, f.llm.count()-1)); !strings.Contains(texts, "ÖZET-GIZLI") || strings.Contains(texts, "YENIDEN-KURULAN") {
			t.Fatalf("branch at the last turn:\n%s", texts)
		}
		parent.assertUnchanged(t, f)
	})

	t.Run("automatic", func(t *testing.T) {
		f := newNativeChatFixture(t)
		session, first, second := twoTurnParent(t, f, nil)
		f.llm.queue(sseText("üçüncü yanıt"))
		_, third := nativeTurnDone(t, f, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "üçüncü soru"})
		// What an automatic compaction during the third turn leaves: its
		// summary, stamped with that turn, in front of the kept tail.
		conv := f.conversation(t, session.SessionID)
		var compacted []harness.Message
		compacted = append(compacted, harness.Message{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] OTOMATIK-OZET üçüncü soru", TurnID: third.ForkAnchor, Summary: true})
		for _, m := range conv {
			if m.TurnID != first.ForkAnchor {
				compacted = append(compacted, m)
			}
		}
		store, _ := f.sessions.nativeConversations()
		if err := store.Save(session.SessionID, compacted); err != nil {
			t.Fatal(err)
		}
		parent := snapshotParent(t, f, session.CLISessionID, session.SessionID)
		for _, anchor := range []string{first.ForkAnchor, second.ForkAnchor} {
			before := f.llm.count()
			assertRebuilt(t, f, nativeForkExtra(session.CLISessionID, anchor, nil), router.ForkModeRebuilt)
			if strings.Contains(requestTexts(f.llm.request(t, before)), "OTOMATIK-OZET") {
				t.Fatal("an early branch got the summary")
			}
		}
		f.llm.queue(sseText("son dal"))
		last := f.start(t, nativeForkExtra(session.CLISessionID, third.ForkAnchor, nil))
		if ev := last.expect(t, "session")[0]; ev.ForkMode != router.ForkModeSession {
			t.Fatalf("branch at the last turn %+v", ev.StreamEvent)
		}
		last.rest(t)
		if !strings.Contains(requestTexts(f.llm.request(t, f.llm.count()-1)), "OTOMATIK-OZET") {
			t.Fatal("branch at the last turn lost the summary")
		}
		parent.assertUnchanged(t, f)
	})
}

// (2, 6) An image of the parent reaches the branch's model from the copied
// reference; the branch's own attachments are the only ones it takes.
func TestNativeChatForkImagesAndAttachments(t *testing.T) {
	f := newImageChat(t, imageModels)
	pic := noisyPNG(t, 7, 32, 24)
	img := f.uploadAttachment(t, "ekran.png", "image/png", string(pic), "")
	oldText := f.uploadAttachment(t, "eski.txt", "text/plain", "ESKI-EK-ICERIGI", "")
	f.llm.queue(sseText("gördüm"))
	session, first := nativeTurnDone(t, f.nativeChatFixture, map[string]any{"attachments": []string{img.ID, oldText.ID}, "model": "vendor/goren"})
	parent := snapshotParent(t, f.nativeChatFixture, session.CLISessionID, session.SessionID)

	own := f.uploadAttachment(t, "yeni.txt", "text/plain", "YENI-EK-ICERIGI", "")
	f.llm.queue(sseText("dalda gördüm"))
	requests := f.llm.count()
	// The client sends the earlier files again for the rebuilt context; the
	// branch takes only its message's own.
	s := f.start(t, nativeForkExtra(session.CLISessionID, first.ForkAnchor, map[string]any{
		"model": "vendor/goren", "attachments": []string{img.ID, oldText.ID, own.ID},
		"fork": map[string]any{"cli_session_id": session.CLISessionID, "anchor": first.ForkAnchor, "prompt": "dal sorusu", "attachments": []string{own.ID}},
	}))
	if ev := s.expect(t, "session")[0]; ev.ForkMode != router.ForkModeSession {
		t.Fatalf("branch %+v", ev.StreamEvent)
	}
	s.rest(t)
	users := providerUsers(t, f.llm.request(t, requests))
	if len(users) != 2 || len(users[0].images) != 1 || users[0].images[0] != dataURI("image/png", pic) || len(users[1].images) != 0 {
		t.Fatalf("branch users %+v", users)
	}
	if !strings.Contains(users[0].text, "ESKI-EK-ICERIGI") || strings.Contains(users[1].text, "ESKI-EK-ICERIGI") ||
		!strings.Contains(users[1].text, "YENI-EK-ICERIGI") || !strings.HasPrefix(users[1].text, "dal sorusu") ||
		strings.Contains(users[1].text, "YENIDEN-KURULAN") {
		t.Fatalf("branch texts %+v", users)
	}
	parent.assertUnchanged(t, f.nativeChatFixture)

	// An image the branch's model does not take is refused after the record
	// was made: nothing is left of the branch, the parent is untouched.
	recordsBefore := chatRecordFiles(t, f.sessions)
	store, _ := f.sessions.nativeConversations()
	conversationsBefore, _ := os.ReadDir(store.Dir())
	second := f.uploadAttachment(t, "ikinci.png", "image/png", string(noisyPNG(t, 8, 8, 8)), "")
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(nativeForkExtra(session.CLISessionID, first.ForkAnchor, map[string]any{
		"attachments": []string{second.ID},
		"fork":        map[string]any{"cli_session_id": session.CLISessionID, "anchor": first.ForkAnchor, "prompt": "dal sorusu", "attachments": []string{second.ID}},
	})))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("image for a model that does not see: %d %s", rec.Code, rec.Body.String())
	}
	if got := chatRecordFiles(t, f.sessions); strings.Join(got, ",") != strings.Join(recordsBefore, ",") {
		t.Fatalf("records %v, before %v", got, recordsBefore)
	}
	if got, _ := os.ReadDir(store.Dir()); len(got) != len(conversationsBefore) {
		t.Fatalf("conversations %d, before %d", len(got), len(conversationsBefore))
	}
	parent.assertUnchanged(t, f.nativeChatFixture)
}

// (6) A branch that fails after its record was made leaves nothing behind:
// no record, no conversation, no mark, no session held, no folder; the
// parent is untouched.
func TestNativeChatForkFailureLeavesNothing(t *testing.T) {
	f := newNativeChatFixture(t)
	session, first, _ := twoTurnParent(t, f, map[string]any{"workdir": nil})
	parent := snapshotParent(t, f, session.CLISessionID, session.SessionID)
	parentMeta, _ := f.sessions.chatMetadataForCLI(session.CLISessionID)
	recordsBefore := chatRecordFiles(t, f.sessions)
	workspaceBefore, _ := os.ReadDir(f.sessions.workspace)
	store, _ := f.sessions.nativeConversations()
	conversationsBefore, _ := os.ReadDir(store.Dir())
	f.sessions.mu.Lock()
	memoryBefore := len(f.sessions.records)
	f.sessions.mu.Unlock()
	assertNothingLeft := func(t *testing.T) {
		t.Helper()
		if got := chatRecordFiles(t, f.sessions); strings.Join(got, ",") != strings.Join(recordsBefore, ",") {
			t.Fatalf("records %v, before %v", got, recordsBefore)
		}
		if got, _ := os.ReadDir(f.sessions.workspace); len(got) != len(workspaceBefore) {
			t.Fatalf("scratch folders %d, before %d", len(got), len(workspaceBefore))
		}
		if got, _ := os.ReadDir(store.Dir()); len(got) != len(conversationsBefore) {
			t.Fatalf("conversations %d, before %d", len(got), len(conversationsBefore))
		}
		f.sessions.mu.Lock()
		memory := len(f.sessions.records)
		f.sessions.mu.Unlock()
		if memory != memoryBefore {
			t.Fatalf("in-memory records %d, before %d", memory, memoryBefore)
		}
		if _, err := os.Stat(parentMeta.WorkDir); err != nil {
			t.Fatalf("the parent's scratch folder: %v", err)
		}
		parent.assertUnchanged(t, f)
	}
	forkExtra := nativeForkExtra(session.CLISessionID, first.ForkAnchor, map[string]any{"workdir": nil})
	requests := f.llm.count()

	// The mark cannot be written.
	f.sessions.mu.Lock()
	f.sessions.failSave = func(meta chatMetadata) error {
		if meta.HistoryUnsaved {
			return errors.New("disk dolu")
		}
		return nil
	}
	f.sessions.mu.Unlock()
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(forkExtra))
	f.sessions.mu.Lock()
	f.sessions.failSave = nil
	f.sessions.mu.Unlock()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("mark failed: %d %s", rec.Code, rec.Body.String())
	}
	assertNothingLeft(t)

	// The registry starts nothing: the branch's copied conversation was
	// written and is taken back.
	registry := turnregistry.New()
	registry.Shutdown()
	shut := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t),
		f.deps.Engine.Agents, testRoomsDeps(t), testSkillsDeps(t), f.deps.Engine.Accounts, testAccountAuthDeps(t), f.deps,
		WithSecretsDir(f.secrets), WithChatStreamSessions(f.sessions), WithTurnRegistry(registry))
	refused := httptest.NewRecorder()
	shut.ServeHTTP(refused, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(f.body(forkExtra))))
	if refused.Code != http.StatusServiceUnavailable {
		t.Fatalf("registry closed: %d %s", refused.Code, refused.Body.String())
	}
	assertNothingLeft(t)
	if f.llm.count() != requests {
		t.Fatalf("a failed branch reached the provider")
	}
	if !f.deps.startSession(session.SessionID) {
		t.Fatal("the parent's session is held")
	}
	f.deps.finishSession(session.SessionID)

	// The parent still branches, and goes on.
	f.llm.queue(sseText("dal"), sseText("ana"))
	s := f.start(t, forkExtra)
	if ev := s.expect(t, "session")[0]; ev.ForkMode != router.ForkModeSession {
		t.Fatalf("branch after failures %+v", ev.StreamEvent)
	}
	s.rest(t)
	nativeTurnDone(t, f, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ana devam", "workdir": nil})
}

// (7) A chat without a folder: the branch runs in the parent's scratch
// folder, and taking back a branch that never ran leaves that folder.
func TestNativeChatForkSharesTheScratchFolder(t *testing.T) {
	f := newNativeChatFixture(t)
	session, first, _ := twoTurnParent(t, f, map[string]any{"workdir": nil})
	parentMeta, _ := f.sessions.chatMetadataForCLI(session.CLISessionID)
	if !f.sessions.isScratchWorkdir(parentMeta.WorkDir) {
		t.Fatalf("parent folder %s", parentMeta.WorkDir)
	}
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"dal.txt","content":"x"}`}), sseText("yazdım"))
	s := f.start(t, nativeForkExtra(session.CLISessionID, first.ForkAnchor, map[string]any{"workdir": nil}))
	events := s.expect(t, "session", "tool_use", "approval_request")
	branch := events[0]
	if branch.ForkMode != router.ForkModeSession {
		t.Fatalf("branch %+v", branch.StreamEvent)
	}
	f.decide(t, events[2].ApprovalID, "once")
	s.rest(t)
	if _, err := os.Stat(filepath.Join(parentMeta.WorkDir, "dal.txt")); err != nil {
		t.Fatalf("the branch did not write in the parent's folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.sessions.workspace, branch.SessionID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the branch got a folder of its own: %v", err)
	}
	branchMeta, _ := f.sessions.chatMetadataForCLI(branch.CLISessionID)
	if branchMeta.WorkDir != parentMeta.WorkDir {
		t.Fatalf("branch folder %s, parent %s", branchMeta.WorkDir, parentMeta.WorkDir)
	}
	// Taking back the branch's record (what a branch that never ran gets)
	// removes only a folder named after the branch itself.
	f.sessions.discardNative(&chatSession{chatMetadata: branchMeta})
	if _, err := os.Stat(parentMeta.WorkDir); err != nil {
		t.Fatalf("the parent's folder went with the branch: %v", err)
	}
	// The other way round: the parent's own folder is shared, and the gateway
	// removes a chat's scratch folder only for a chat that never ran, which a
	// parent never is; both chats go on in it.
	f.llm.queue(sseText("ana"))
	nativeTurnDone(t, f, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ana", "workdir": nil})
}

// (10) Two branches of the same parent at once: each is its own chat with
// its own copy, the parent is untouched.
func TestNativeChatForkConcurrentBranches(t *testing.T) {
	f := newNativeChatFixture(t)
	session, first, _ := twoTurnParent(t, f, nil)
	parent := snapshotParent(t, f, session.CLISessionID, session.SessionID)
	f.llm.queue(sseText("dal"), sseText("dal"))
	var wg sync.WaitGroup
	branches := make([]turnregistry.Event, 2)
	failures := make(chan string, 2)
	for i := range branches {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := f.body(nativeForkExtra(session.CLISessionID, first.ForkAnchor, nil))
			res, err := http.Post(f.server.URL+"/v1/chat/stream", "application/json", strings.NewReader(body))
			if err != nil {
				failures <- err.Error()
				return
			}
			defer res.Body.Close()
			events := decodeTurnEventsFrom(res)
			if len(events) == 0 || events[0].Type != "session" || len(eventsOfTypeTurn(events, "done")) != 1 {
				failures <- "branch " + turnEventTypes(events)
				return
			}
			branches[i] = events[0]
		}(i)
	}
	wg.Wait()
	close(failures)
	for msg := range failures {
		t.Fatal(msg)
	}
	if branches[0].SessionID == branches[1].SessionID || branches[0].ForkMode != router.ForkModeSession || branches[1].ForkMode != router.ForkModeSession {
		t.Fatalf("branches %+v %+v", branches[0].StreamEvent, branches[1].StreamEvent)
	}
	for _, b := range branches {
		if saved := f.conversation(t, b.SessionID); len(saved) != 6 || saved[4].Content != "dal sorusu" {
			t.Fatalf("branch conversation %+v", saved)
		}
	}
	parent.assertUnchanged(t, f)
}

func decodeTurnEventsFrom(res *http.Response) []turnregistry.Event {
	var events []turnregistry.Event
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var ev turnregistry.Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type != "" {
			events = append(events, ev)
		}
	}
	return events
}

// (8) Bridge: an anchor shaped like a native one is dropped on a Claude chat
// as every non-uuid anchor was: the CLI is not asked to branch and the
// session event says nothing.
func TestChatStreamForkIgnoresANativeAnchor(t *testing.T) {
	f := newForkFixture(t)
	f.startParent(nil)
	f.mode("open")
	body := forkBody(nil)
	body["fork"] = map[string]any{"cli_session_id": forkParentID, "anchor": "turn-ap-0123456789abcdef", "prompt": "düz istem"}
	events := f.post(body)
	requireNoError(t, events)
	if args := f.call(2, "args"); strings.Contains(args, "--resume-session-at") || strings.Contains(args, "turn-ap-") {
		t.Fatalf("branch tried: %s", args)
	}
	if session, _ := eventOf(events, "session"); session.ForkMode != "" {
		t.Fatalf("session event %+v", session)
	}
}

func TestChatStreamForkUsable(t *testing.T) {
	base := chatStreamRequest{Prompt: "x"}
	for anchor, want := range map[string]bool{
		"dddddddd-dddd-4ddd-8ddd-dddddddddddd": true,
		"turn-ap-0123456789abcdef":             true,
		"turn-ap-1732812345678901234":          true,
		"turn-ap-0123456789ABCDEF":             false,
		"turn-ap-0123456789abcde":              false,
		"turn-0123456789abcdef":                false,
		"--resume-session-at":                  false,
		"":                                     false,
	} {
		f := &chatStreamFork{CLISessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Anchor: anchor, Prompt: "p"}
		if got := f.usable(base); got != want {
			t.Errorf("anchor %q usable %v, want %v", anchor, got, want)
		}
	}
	// A real registry id has the native shape.
	if id := turnregistry.NewTurnID(); !nativeForkAnchorPattern.MatchString(id) {
		t.Fatalf("turn id %q", id)
	}
}
