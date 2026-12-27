package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H7.3d-1: Artifact in the gateway's main chat - native (a person's turn and a
// goal turn nobody reads) and the Claude / Codex bridge - its user_artifact
// event, the stored versions, the journal's item and its import, and the
// -artifact switch.

// artifactMark stands in a page's body: it must be nowhere but in the stored
// page and the model's own conversation.
const artifactMark = "GOVDE-ISARETI-7319"

func artifactPage(n int) string {
	return "<!doctype html><p class=\"a\">" + artifactMark + "</p>\n" + strings.Repeat("<i>ş</i>\n", n/10)
}

func artifactArgs(t *testing.T, fields map[string]any) string {
	t.Helper()
	in := map[string]any{"action": "publish", "title": "Haftalık rapor"}
	for k, v := range fields {
		in[k] = v
	}
	return toolInput(t, in)
}

// artifactID is the id a publish call returned.
func artifactID(t *testing.T, output string, version int) string {
	t.Helper()
	var out struct {
		Published  bool   `json:"published"`
		ArtifactID string `json:"artifact_id"`
		Version    int    `json:"version"`
	}
	if err := json.Unmarshal([]byte(output), &out); err != nil || !out.Published || out.Version != version || !strings.HasPrefix(out.ArtifactID, "art_") {
		t.Fatalf("result %q, want version %d (%v)", output, version, err)
	}
	return out.ArtifactID
}

// journalArtifactItems are the user_artifact items the journal kept, in order,
// and the journal's rows as they are.
func journalArtifactItems(t *testing.T, r *router.Router, cj *ChatJournal) ([]chatjournal.ItemData, string) {
	t.Helper()
	flushJournal(t, cj)
	_, items := getItems(t, testChatJournalHandler(t, r, cj), "")
	raw, err := json.Marshal(items.Rows)
	if err != nil {
		t.Fatal(err)
	}
	var out []chatjournal.ItemData
	seen := map[string]bool{}
	latest := lastItem(items.Rows)
	for _, row := range items.Rows {
		if row.Kind != chatjournal.KindItem || seen[row.ItemID] {
			continue
		}
		seen[row.ItemID] = true
		if d := latest[row.ItemID]; d.ArtifactID != "" {
			out = append(out, d)
		}
	}
	return out, string(raw)
}

// A person's native chat: publish, then an update on its next turn; no card in
// any mode, plan mode included; the page is nowhere on the stream or in the
// journal, and the attachment endpoint serves it as any markup (N117).
func TestNativeChatArtifact(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"ask", map[string]any{"approval_mode": "ask"}},
		{"full_auto", map[string]any{"approval_mode": "full_auto"}},
		{"plan", map[string]any{"approval_mode": "ask", "plan_mode": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f := newNativeChatFixture(t, WithChatJournal(cj))
			withPlanStore(t, f)
			page := artifactPage(200 << 10)
			writeSendFile(t, filepath.Join(f.workDir, "out", "iki.html"), "<p>iki</p>")
			f.llm.queue(sseTools(llmCall{"c_p", tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page, "title": "Haftalık\nrapor password=hunter2x"})}), sseText("devam"))
			body := map[string]any{"conversation_id": "c1"}
			for k, v := range tc.body {
				body[k] = v
			}
			_, _, events := f.runTurn(t, body)
			r := resultsByCall(events)["c_p"]
			if r.IsError {
				t.Fatalf("result %+v", r.StreamEvent)
			}
			id := artifactID(t, r.Output, 1)
			if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
				t.Fatalf("card %+v", asks[0].StreamEvent)
			}
			want := fmt.Sprintf(`{"action":"publish","title":"Haftalık rapor password=[gizlendi]","bytes":%d}`, len(page))
			if use := string(eventsOfTypeTurn(events, "tool_use")[0].Input); use != want {
				t.Fatalf("tool_use input %.300s", use)
			}
			if raw, _ := json.Marshal(events); strings.Contains(string(raw), artifactMark) {
				t.Fatal("the page is on the stream")
			}
			shown := eventsOfTypeTurn(events, "user_artifact")
			if len(shown) != 1 {
				t.Fatalf("user_artifact events %d in %s", len(shown), turnEventTypes(events))
			}
			ev := shown[0]
			if !strings.HasPrefix(ev.NoticeID, "uar_") || ev.ArtifactID != id || ev.Version != 1 || ev.Title != "Haftalık rapor password=[gizlendi]" ||
				ev.Size != int64(len(page)) || ev.At == nil || ev.AttachmentID == "" {
				t.Fatalf("event %+v", ev.StreamEvent)
			}
			raw, _ := json.Marshal(ev.StreamEvent)
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil || wire["id"] != ev.NoticeID || wire["artifact_id"] != id || wire["version"] != float64(1) ||
				wire["attachment_id"] != ev.AttachmentID || wire["size"] != float64(len(page)) || wire["title"] == nil || wire["at"] == nil {
				t.Fatalf("wire %s (%v)", raw, err)
			}
			// Served as it was before: never drawn in the gateway's own origin.
			got := f.do(t, http.MethodGet, "/v1/attachments/"+ev.AttachmentID, "")
			if got.Code != http.StatusOK || got.Body.String() != page || !strings.Contains(got.Header().Get("Content-Security-Policy"), "sandbox") ||
				!strings.HasPrefix(got.Header().Get("Content-Disposition"), "attachment") {
				t.Fatalf("download %d %v", got.Code, got.Header())
			}
			// Kept with its chat past the uploads' cleanup.
			if err := f.attachments.CleanupExpired(time.Now().Add(48 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			a, err := f.attachments.Get(ev.AttachmentID)
			if err != nil || !a.Attached || a.Owner != attachmentOwnerServer || a.Sent == nil || a.Sent.ConversationID != "c1" || a.Sent.SessionID == "" ||
				a.Name != "Haftalık rapor password=[gizlendi].html" {
				t.Fatalf("attachment %+v (%v)", a, err)
			}

			// The chat's next turn puts a new version in its place, from a file.
			f.llm.queue(sseTools(llmCall{"c_u", tools.ToolArtifact, artifactArgs(t, map[string]any{"action": "update", "artifact_id": id, "path": "out/iki.html"})}), sseText("bitti"))
			next := map[string]any{"conversation_id": "c1", "cli_session_id": lastCLISession(events)}
			for k, v := range tc.body {
				next[k] = v
			}
			_, _, events = f.runTurn(t, next)
			if r := resultsByCall(events)["c_u"]; r.IsError || artifactID(t, r.Output, 2) != id {
				t.Fatalf("update %+v", r.StreamEvent)
			}
			second := eventsOfTypeTurn(events, "user_artifact")[0]
			if second.ArtifactID != id || second.Version != 2 || second.AttachmentID == ev.AttachmentID || second.Size != 10 {
				t.Fatalf("second %+v", second.StreamEvent)
			}

			items, rows := journalArtifactItems(t, f.router, cj)
			if strings.Contains(rows, artifactMark) {
				t.Fatal("the page is in the journal")
			}
			if len(items) != 2 {
				t.Fatalf("journal items %+v", items)
			}
			d := items[0]
			if d.Type != journalTypeNotice || d.Status != chatjournal.StatusCompleted || d.ArtifactID != id || d.Version != 1 || d.PublishID != ev.NoticeID ||
				d.AttachmentID != ev.AttachmentID || d.Size != ev.Size || d.Title != ev.Title || d.At != ev.At.UTC().Format(time.RFC3339Nano) ||
				d.NoticeID != "" || d.FileID != "" || d.Text != "Artifact hazır: "+ev.Title+" (sürüm 1)" {
				t.Fatalf("journal item %+v", d)
			}
			if items[1].Version != 2 || items[1].AttachmentID != second.AttachmentID {
				t.Fatalf("second item %+v", items[1])
			}
			// The turn listing says nothing of it.
			if _, raw := noticeListings(t, f.handler); strings.Contains(raw, "rapor") || strings.Contains(raw, "art_") {
				t.Fatalf("listing %s", raw)
			}
		})
	}
}

// lastCLISession is the session id a turn's events name.
func lastCLISession(events []turnregistry.Event) string {
	id := ""
	for _, ev := range events {
		if ev.CLISessionID != "" {
			id = ev.CLISessionID
		}
	}
	return id
}

// Another chat's artifact and one that never was read the same.
func TestNativeChatArtifactOfAnotherChat(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(sseTools(llmCall{"c_p", tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>a</p>"})}), sseText("bitti"))
	_, _, events := f.runTurn(t, map[string]any{"conversation_id": "c1"})
	id := artifactID(t, resultsByCall(events)["c_p"].Output, 1)
	f.llm.queue(sseTools(
		llmCall{"theirs", tools.ToolArtifact, artifactArgs(t, map[string]any{"action": "update", "artifact_id": id, "html": "<p>b</p>"})},
		llmCall{"none", tools.ToolArtifact, artifactArgs(t, map[string]any{"action": "update", "artifact_id": "art_0123456789abcdef", "html": "<p>b</p>"})},
	), sseText("bitti"))
	_, _, events = f.runTurn(t, map[string]any{"conversation_id": "c2"})
	theirs, none := resultsByCall(events)["theirs"], resultsByCall(events)["none"]
	if !theirs.IsError || theirs.Output != none.Output || !strings.Contains(theirs.Output, "bu sohbette böyle bir artifact yok") {
		t.Fatalf("%q / %q", theirs.Output, none.Output)
	}
	if n := storedAttachments(t, f.attachments); n != 1 {
		t.Fatalf("stored %d", n)
	}
}

// A file outside the working directory, and a page holding a private key: a
// once-only card in full_auto too, without the page.
func TestNativeChatArtifactAsks(t *testing.T) {
	base, work, _ := sendFileFolders(t)
	outside := writeSendFile(t, filepath.Join(base, "disari", "a.html"), "<p>"+artifactMark+"</p>")
	f := newNativeChatFixture(t, WithAllowedWorkdirRoots([]string{base}))
	withPlanStore(t, f)
	key := "<p>" + artifactMark + "</p>-----BEGIN PRIVATE " + "KEY-----"
	f.llm.queue(sseTools(llmCall{"c1", tools.ToolArtifact, artifactArgs(t, map[string]any{"path": outside})}),
		sseTools(llmCall{"c2", tools.ToolArtifact, artifactArgs(t, map[string]any{"html": key})}), sseText("bitti"))
	s := f.start(t, map[string]any{"approval_mode": "full_auto", "workdir": work})
	for _, want := range []string{outside + " (boyut bilinmiyor)", "sayfa özel anahtar içeriyor"} {
		card := s.next(t)
		for card.Type != "approval_request" {
			card = s.next(t)
		}
		if card.OnceOnly == nil || !*card.OnceOnly || card.Tool != tools.ToolArtifact || !strings.Contains(card.Summary, want) ||
			!strings.Contains(card.Summary, "Haftalık rapor") || strings.Contains(card.Summary+string(card.Input), artifactMark) {
			t.Fatalf("card %+v", card.StreamEvent)
		}
		f.decide(t, card.ApprovalID, "always")
	}
	events := s.rest(t)
	if r := resultsByCall(events)["c2"]; r.IsError || storedAttachments(t, f.attachments) != 2 {
		t.Fatalf("%+v, stored %d", r.StreamEvent, storedAttachments(t, f.attachments))
	}
}

// A goal turn nobody reads: a page goes, one that needs the person's word does
// not, and the turn goes on.
func TestGoalTurnPublishesArtifacts(t *testing.T) {
	f, p := newGoalLoopFixture(t, false)
	f.llm.queue(
		sseTools(llmCall{"c_goal", "CreateGoal", `{"objective":"Göçü bitir","success_criteria":["testler geçiyor"]}`}), sseText("hedef açıldı"),
		sseTools(llmCall{"g_key", tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "-----BEGIN PRIVATE " + "KEY-----"})}),
		sseTools(llmCall{"g_ok", tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>a</p>"})}),
		sseTools(llmCall{"g_done", "UpdateGoal", `{"status":"complete","evidence":["go test temiz"]}`}), sseText("bitti"),
	)
	s := f.start(t, map[string]any{"approval_mode": "full_auto"})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "once")
	s.rest(t)
	d := p.expect(t, goalStarted)
	events := f.follow(t, d.TurnID).rest(t)
	results := resultsByCall(events)
	if r := results["g_key"]; !r.IsError || !strings.Contains(r.Output, "soracak kimse yok") {
		t.Fatalf("a key on a goal turn %+v", r.StreamEvent)
	}
	if r := results["g_ok"]; r.IsError || len(eventsOfTypeTurn(events, "user_artifact")) != 1 || len(eventsOfTypeTurn(events, "approval_request")) != 0 {
		t.Fatalf("a page on a goal turn %+v (%s)", r.StreamEvent, turnEventTypes(events))
	}
	p.expect(t, goalSkipInactive)
}

// The tool list: right before SendFileToUser; with -artifact=false, or without
// an attachment store, in none.
func TestNativeChatArtifactToolList(t *testing.T) {
	names := func(off bool) []string {
		f := newNativeChatFixture(t)
		withPlanStore(t, f)
		f.deps.ArtifactOff = off
		f.llm.queue(sseText("bir"))
		f.runTurn(t, map[string]any{})
		return toolNamesOf(t, f.llm.rawTools(t, 0))
	}
	on, off := names(false), names(true)
	n := len(on)
	if got := strings.Join(on[n-9:n-6], ","); got != "Artifact,SendFileToUser,NotifyUser" {
		t.Fatalf("tools %v", on)
	}
	if strings.Join(off, ",") != strings.Join(append(append([]string{}, on[:n-9]...), on[n-8:]...), ",") {
		t.Fatalf("with the switch off:\n%v\n%v", off, on)
	}
}

// The bridge (Claude and Codex): offered right before SendFileToUser; a page
// of the largest size, quotes and line ends escaped, comes through one MCP
// call; the CLI's own tool_use carries it and the turn's stream and journal do
// not; the event is the calling turn's. The switch off, it is not offered.
func TestChatStream_BridgeArtifact(t *testing.T) {
	page := artifactPage(0)
	page += strings.Repeat("\"\n", (tools.ArtifactMaxBytes-len(page))/2)
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f, store := sendFileBridge(t, WithChatJournal(cj))
			writeSendFile(t, filepath.Join(f.workDir, "out", "a.html"), "<p>dosya</p>")
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{
				{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page})},
				{tools.ToolArtifact, artifactArgs(t, map[string]any{"path": "out/a.html"})},
				{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page + "xx"})},
			}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "full_auto", "conversation_id": "c1"})
			id := artifactID(t, resultOf(t, events, 1).Output, 1)
			if other := artifactID(t, resultOf(t, events, 2).Output, 1); other == id {
				t.Fatal("two artifacts, one id")
			}
			if r := resultOf(t, events, 3); !r.IsError || !strings.Contains(r.Output, "2 MB") {
				t.Fatalf("too large %+v", r)
			}
			shown := eventsOf(events, "user_artifact")
			if len(shown) != 2 || shown[0].ArtifactID != id || shown[0].Size != int64(len(page)) {
				t.Fatalf("user_artifact %+v (%v)", shown, streamTypes(events))
			}
			if a, err := store.Get(shown[0].AttachmentID); err != nil || a.Sent == nil || a.Sent.ConversationID != "c1" {
				t.Fatalf("attachment %+v (%v)", a, err)
			} else if data, err := os.ReadFile(a.Path); err != nil || string(data) != page {
				t.Fatalf("stored %d bytes of %d (%v)", len(data), len(page), err)
			}
			items, rows := journalArtifactItems(t, testRouter(t, &fakeExecutor{}), cj)
			if raw, _ := json.Marshal(events); strings.Contains(string(raw)+rows, artifactMark) {
				t.Fatal("the page is on the stream or in the journal")
			}
			if len(items) != 2 || items[0].ArtifactID != id || items[0].PublishID != shown[0].NoticeID {
				t.Fatalf("journal %+v", items)
			}
			names, lists := f.cli.offered()
			n := len(names[0])
			if got := strings.Join(names[0][n-7:n-4], ","); got != "Artifact,SendFileToUser,NotifyUser" || !strings.Contains(lists[0], `"name":"Artifact"`) {
				t.Fatalf("tools %v", names[0])
			}
			// The CLI's own Artifact, which publishes to the web, is off with
			// every other built-in (the chat's argv has the empty allow-list and
			// no deny-list); ours is the one allowed.
			if args := f.cli.runArgs()[0]; brand == "claude" && (!containsArgs(args, "--tools", "") || slices.Contains(args, tools.ToolArtifact) ||
				!slices.Contains(args, "mcp__amadeus__Artifact")) {
				t.Fatalf("argv %v", args)
			}

			// The chat's next turn updates it; its event is that turn's alone.
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolArtifact, artifactArgs(t, map[string]any{"action": "update", "artifact_id": id, "html": "<p>iki</p>"})}}})
			events = f.turn(t, map[string]any{"brand": brand, "cli_session_id": brand + "-session", "approval_mode": "ask"})
			artifactID(t, resultOf(t, events, 1).Output, 2)
			if shown := eventsOf(events, "user_artifact"); len(shown) != 1 || shown[0].ArtifactID != id || shown[0].Version != 2 {
				t.Fatalf("second turn %+v", shown)
			}

			f.deps.ArtifactOff = true
			f.cli.queue(goalBridgeTurn{})
			f.turn(t, map[string]any{"brand": brand, "cli_session_id": brand + "-session", "approval_mode": "ask"})
			names, _ = f.cli.offered()
			if strings.Join(names[2], ",") != strings.Join(append(append([]string{}, names[0][:n-7]...), names[0][n-6:]...), ",") {
				t.Fatalf("the switch:\n%v\n%v", names[2], names[0])
			}
		})
	}
}

func TestArtifactIsNotElsewhere(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	list := f.rpc(t, "chat-raw", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Body.String()
	if !strings.Contains(list, `"name":"Read"`) || strings.Contains(list, `"`+tools.ToolArtifact+`"`) {
		t.Fatalf("tools/list %s", list)
	}
	store := artifactStore(t)
	if chatArtifactHost(f.deps, nil, "s", "c1", &turnOutlet{}, true) != nil || chatArtifactHost(&HarnessDeps{ArtifactOff: true}, store, "s", "c1", &turnOutlet{}, true) != nil {
		t.Fatal("a host without a store, or with the switch off")
	}
	if chatArtifactHost(&HarnessDeps{}, store, "s", "c1", &turnOutlet{}, true) == nil {
		t.Fatal("no host")
	}
}

// The bridge's mask reads the tool by both names the CLIs give it.
func TestMaskBridgeArtifactUse(t *testing.T) {
	in := json.RawMessage(artifactArgs(t, map[string]any{"html": artifactPage(0)}))
	for _, name := range []string{tools.ToolArtifact, "mcp__amadeus__Artifact"} {
		got := maskBridgeNoticeUse(router.StreamEvent{Type: "tool_use", Tool: name, CallID: "x", Input: in})
		if strings.Contains(string(got.Input), artifactMark) || !strings.Contains(string(got.Input), `"bytes":`) || got.CallID != "x" {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func artifactStore(t *testing.T) *AttachmentStore {
	t.Helper()
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func importArtifact(t *testing.T, s *AttachmentStore, id, conversationID, sessionID string) Attachment {
	t.Helper()
	a, err := s.ImportArtifact(id, "Rapor", strings.NewReader("<p>a</p>"), conversationID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A closed turn: the copy is gone, its number is given to the next one; the
// gateway started again, the next version goes on from the stored ones.
func TestArtifactHostAcrossRestarts(t *testing.T) {
	store := artifactStore(t)
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var got []router.StreamEvent
	call := func(store *AttachmentStore, open bool, fields map[string]any) tools.Result {
		outlet := &turnOutlet{}
		closeOutlet := outlet.open(func(ev router.StreamEvent) { got = append(got, ev) })
		if !open {
			closeOutlet()
		}
		return tools.NewArtifact(wd, chatArtifactHost(&HarnessDeps{}, store, "s1", "c1", outlet, true)).
			Execute(t.Context(), json.RawMessage(artifactArgs(t, fields)))
	}
	id := artifactID(t, call(store, true, map[string]any{"html": "<p>1</p>"}).Output, 1)
	update := map[string]any{"action": "update", "artifact_id": id, "html": "<p>2</p>"}
	if res := call(store, false, update); !res.IsError || storedAttachments(t, store) != 1 || len(got) != 1 {
		t.Fatalf("on a closed turn %+v, stored %d, published %d", res, storedAttachments(t, store), len(got))
	}
	again, err := NewAttachmentStore(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if next := artifactID(t, call(again, true, update).Output, 2); next != id || got[1].Version != 2 {
		t.Fatalf("after a restart %+v", got[1])
	}
}

// Whose an artifact is: the chat's conversation where both sides name one,
// else the gateway session.
func TestArtifactBelongsToItsChat(t *testing.T) {
	store := artifactStore(t)
	// The chat's first turn had no conversation id yet; a later one did, and
	// one on another account's session has it alone in common.
	id := importArtifact(t, store, "", "", "s1").Sent.Artifact.ID
	for i, chat := range [][2]string{{"c1", "s1"}, {"c1", "s2"}} {
		if a := importArtifact(t, store, id, chat[0], chat[1]); a.Sent.Artifact.Version != i+2 || a.Sent.Artifact.ID != id {
			t.Fatalf("%v: %+v", chat, a.Sent.Artifact)
		}
	}
	for _, tc := range []struct{ id, conversation, session string }{
		{id, "c2", "s2"}, {id, "c2", "s9"}, {id, "", "s9"}, {"art_0123456789abcdef", "c1", "s1"}, {"../x", "c1", "s1"},
	} {
		_, err := store.ImportArtifact(tc.id, "Rapor", strings.NewReader("a"), tc.conversation, tc.session)
		if !errors.Is(err, tools.ErrArtifactUnknown) || !errors.Is(store.CheckArtifact(tc.id, tc.conversation, tc.session), tools.ErrArtifactUnknown) {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	if n := storedAttachments(t, store); n != 3 {
		t.Fatalf("stored %d", n)
	}
}

// plantArtifact puts a stored version in the store's directory by hand; a
// store opened after it knows it.
func plantArtifact(t *testing.T, s *AttachmentStore, artifactID string, version int, conversationID string) string {
	t.Helper()
	id, err := newAttachmentID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Dir(), id)
	meta, _ := json.Marshal(attachmentMetadata{Name: "a.html", Kind: attachmentText, MIME: "text/plain; charset=utf-8", Size: 1, CreatedAt: time.Now(), Attached: true,
		Owner: attachmentOwnerServer, Sent: &sentFileMetadata{ConversationID: conversationID, SessionID: "s-" + conversationID, LastAccess: time.Now(),
			Artifact: &artifactMetadata{ID: artifactID, Version: version}}})
	writeSendFile(t, filepath.Join(dir, ".metadata.json"), string(meta))
	writeSendFile(t, filepath.Join(dir, "a.html"), "a")
	return id
}

func TestArtifactStoreBounds(t *testing.T) {
	store := artifactStore(t)
	name := func(i int) string { return fmt.Sprintf("art_%016x", i) }
	for i := range tools.ArtifactChatMax - 1 {
		plantArtifact(t, store, name(i), 1, "c1")
	}
	plantArtifact(t, store, name(0), tools.ArtifactVersionsMax-1, "c1")
	store = reopenStore(t, store)
	last := importArtifact(t, store, name(0), "c1", "s").Sent.Artifact
	if last.Version != tools.ArtifactVersionsMax {
		t.Fatalf("version %d", last.Version)
	}
	importArtifact(t, store, "", "c1", "s")
	before := storedAttachments(t, store)
	for id, want := range map[string]error{name(0): tools.ErrArtifactVersions, "": tools.ErrArtifactChatFull} {
		_, err := store.ImportArtifact(id, "Rapor", strings.NewReader("a"), "c1", "s")
		if !errors.Is(err, want) || !errors.Is(store.CheckArtifact(id, "c1", "s"), want) {
			t.Fatalf("%q: %v, want %v", id, err, want)
		}
	}
	if n := storedAttachments(t, store); n != before {
		t.Fatalf("a refused version was stored: %d, was %d", n, before)
	}
	// Other artifacts of the full chat go on, and so do other chats.
	importArtifact(t, store, name(1), "c1", "s")
	importArtifact(t, store, "", "c2", "s2")
}

// An artifact's versions are kept by the last opening of any of them, and the
// oldest go first: the number after the newest is never given twice.
func TestArtifactVersionsAreKeptTogether(t *testing.T) {
	store, now, others := sentStore(t)
	first := importArtifact(t, store, "", "c1", "s1")
	id := first.Sent.Artifact.ID
	*now = now.Add(2 * time.Hour)
	second := importArtifact(t, store, id, "c1", "s1")
	idle := importArtifact(t, store, "", "c1", "s1")
	// Only the first version is opened, later than the second was made.
	*now = now.Add(60 * 24 * time.Hour)
	if err := store.touchSent(first.ID); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(sentFileRetention - time.Hour)
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(second.ID); err != nil {
		t.Fatalf("the newest version went before the one opened: %v", err)
	}
	if _, err := store.Get(idle.ID); err == nil {
		t.Fatal("an artifact nobody opened is still there")
	}
	// Over the bound the oldest version goes, not the one opened longest ago.
	store.sentMax = second.Size
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(first.ID); err == nil {
		t.Fatal("the oldest version stayed")
	}
	store.sentMax = 0
	if v := importArtifact(t, store, id, "c1", "s1").Sent.Artifact.Version; v != 3 {
		t.Fatalf("version %d", v)
	}
	*now = now.Add(sentFileRetention)
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckArtifact(id, "c1", "s1"); !errors.Is(err, tools.ErrArtifactUnknown) {
		t.Fatalf("after it expired: %v", err)
	}
	others()
}

// Plain files sent at the very moment of an artifact's versions do not mix up
// the versions' order: over the bound the newest version is still the last to go.
func TestArtifactVersionOrderAmongFilesOfTheSameMoment(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	file := func(id string) sentFile { return sentFile{id: id, at: at, sent: &sentFileMetadata{}} }
	version := func(n int) sentFile {
		return sentFile{id: fmt.Sprint("v", n), at: at, sent: &sentFileMetadata{Artifact: &artifactMetadata{ID: "art_1", Version: n}}}
	}
	for _, files := range [][]sentFile{
		{version(2), file("a"), version(1)},
		{version(3), file("a"), version(2), file("b"), version(1), file("c")},
	} {
		sortSentFiles(files)
		last := 0
		for _, f := range files {
			if a := f.sent.Artifact; a != nil {
				if a.Version < last {
					t.Fatalf("version %d after %d", a.Version, last)
				}
				last = a.Version
			}
		}
	}
}

// Deleting a chat releases its versions by attachment id, as any sent file;
// the number they had is kept (TestArtifactNumberIsNeverGivenTwice).
func TestArtifactIsReleasedWithItsChat(t *testing.T) {
	store := artifactStore(t)
	a := importArtifact(t, store, "", "c1", "s1")
	if err := store.Release([]string{a.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(a.ID); !errors.Is(err, errAttachmentNotFound) || storedAttachments(t, store) != 0 {
		t.Fatalf("%v, stored %d", err, storedAttachments(t, store))
	}
}

// A stored user_artifact (chat-core's item) is imported as the live writer
// journals it; one whose artifact cannot be named is skipped.
func TestChatJournalImportKeepsArtifacts(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	att := strings.Repeat("A", 32)
	item := func(n, input, attachment string) string {
		return `{"id":"turn:T1:` + n + `","kind":"user_artifact","text":null,"tool":null,"input":` + input +
			`,"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null,"attachments":[{"id":"` + attachment +
			`","name":"a.html","kind":"text","mime":"text/html","size":2048}]}`
	}
	input := func(id, title, version string) string {
		return `{"artifact_id":"` + id + `","publish_id":"uar_1","version":` + version + `,"title":"` + title + `","at":"2026-12-10T10:00:00Z"}`
	}
	const id = "art_0123456789abcdef"
	if code, out := postImport(t, h, importBody(wireUser, item("4", input(id, `Rapor\npassword=hunter2x`, "3"), att),
		item("5", input(id, "Rapor", "3"), "../x"), item("6", input("../x", "Rapor", "3"), att), item("7", input(id, "Rapor", "0"), att),
		item("8", input(id, " ", "1"), att), item("9", `"x"`, att))); code != http.StatusOK || out["imported"] != true || out["skipped"] != float64(5) {
		t.Fatalf("import = %d %v", code, out)
	}
	_, items := getItems(t, h, "")
	if len(items.Rows) != 3 {
		t.Fatalf("rows %d", len(items.Rows))
	}
	var d chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[2].Data, &d)
	if d.Type != journalTypeNotice || d.ArtifactID != id || d.Version != 3 || d.PublishID != "uar_1" || d.Title != "Rapor password=[gizlendi]" ||
		d.AttachmentID != att || d.Size != 2048 || d.At != "2026-12-10T10:00:00Z" || d.Text != "Artifact hazır: Rapor password=[gizlendi] (sürüm 3)" {
		t.Fatalf("item %+v", d)
	}
}
