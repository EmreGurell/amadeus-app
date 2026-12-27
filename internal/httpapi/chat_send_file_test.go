package httpapi

import (
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H7.3c-1: SendFileToUser in the gateway's main chat - native (a person's turn
// and a goal turn nobody reads) and the Claude / Codex bridge - its user_file
// event, the stored attachment, the journal's item and its import, and the
// -send-file switch.

func writeSendFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// sendFileFolders is an allowed root holding a chat's folder and, beside it, a
// file outside that folder.
func sendFileFolders(t *testing.T) (base, work, outside string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work = filepath.Join(base, "is")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	return base, work, writeSendFile(t, filepath.Join(base, "disari", "a.txt"), "dışarıda")
}

func sendFileArgs(t *testing.T, caption string, paths ...string) string {
	t.Helper()
	in := map[string]any{"paths": paths}
	if caption != "" {
		in["caption"] = caption
	}
	return toolInput(t, in)
}

// journalFileItems are the user_file items the journal kept, in order.
func journalFileItems(t *testing.T, r *router.Router, cj *ChatJournal) []chatjournal.ItemData {
	t.Helper()
	flushJournal(t, cj)
	_, items := getItems(t, testChatJournalHandler(t, r, cj), "")
	var out []chatjournal.ItemData
	seen := map[string]bool{}
	latest := lastItem(items.Rows)
	for _, row := range items.Rows {
		if row.Kind != chatjournal.KindItem || seen[row.ItemID] {
			continue
		}
		seen[row.ItemID] = true
		if d := latest[row.ItemID]; d.FileID != "" {
			out = append(out, d)
		}
	}
	return out
}

// storedAttachments counts the attachment store's directories.
func storedAttachments(t *testing.T, s *AttachmentStore) int {
	t.Helper()
	entries, err := os.ReadDir(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() && validAttachmentID(e.Name()) {
			n++
		}
	}
	return n
}

// A person's native turn in every mode: the files are on the stream as one
// user_file event, stored as attachments bound to the chat (the 24 hour
// cleanup leaves them) that the download endpoint serves, and in the journal
// as a notice line that carries them; no card.
func TestNativeChatSendFile(t *testing.T) {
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
			writeSendFile(t, filepath.Join(f.workDir, "out", "rapor.md"), "# Rapor\n")
			img, err := os.Create(filepath.Join(f.workDir, "grafik.png"))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(img, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
				t.Fatal(err)
			}
			img.Close()
			f.llm.queue(sseTools(llmCall{"c_f", tools.ToolSendFileToUser,
				sendFileArgs(t, "Haftalık\nrapor password=hunter2x", "out/rapor.md", "grafik.png")}), sseText("devam"))
			body := map[string]any{"conversation_id": "c1"}
			for k, v := range tc.body {
				body[k] = v
			}
			_, _, events := f.runTurn(t, body)
			if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
				t.Fatalf("card %+v", asks[0].StreamEvent)
			}
			r := resultsByCall(events)["c_f"]
			if r.IsError || !strings.Contains(r.Output, `"delivered":true`) || !strings.Contains(r.Output, `{"name":"rapor.md","size":8}`) {
				t.Fatalf("result %+v", r.StreamEvent)
			}
			// The call as it is shown: the caption masked, the paths as they are.
			use := string(eventsOfTypeTurn(events, "tool_use")[0].Input)
			if strings.Contains(use, "hunter2x") || !strings.Contains(use, "out/rapor.md") {
				t.Fatalf("tool_use input %s", use)
			}
			sent := eventsOfTypeTurn(events, "user_file")
			if len(sent) != 1 {
				t.Fatalf("user_file events %d in %s", len(sent), turnEventTypes(events))
			}
			ev := sent[0]
			if !strings.HasPrefix(ev.NoticeID, "fil_") || ev.Caption != "Haftalık rapor password=[gizlendi]" || ev.At == nil || len(ev.Files) != 2 {
				t.Fatalf("event %+v", ev.StreamEvent)
			}
			md, pic := ev.Files[0], ev.Files[1]
			if md.Name != "rapor.md" || md.MIME != "text/plain; charset=utf-8" || md.Size != 8 || pic.Name != "grafik.png" || pic.MIME != "image/png" {
				t.Fatalf("files %+v", ev.Files)
			}
			raw, _ := json.Marshal(ev)
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil || wire["id"] != ev.NoticeID || wire["caption"] == nil ||
				wire["files"].([]any)[0].(map[string]any)["attachment_id"] != md.AttachmentID {
				t.Fatalf("wire %s (%v)", raw, err)
			}

			// Bound to the chat: the cleanup two days on leaves them.
			if err := f.attachments.CleanupExpired(time.Now().Add(48 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			a, err := f.attachments.Get(md.AttachmentID)
			if err != nil || !a.Attached || a.Owner != attachmentOwnerServer || a.Sent == nil || a.Sent.ConversationID != "c1" || a.Sent.SessionID == "" {
				t.Fatalf("attachment %+v (%v)", a, err)
			}
			got := f.do(t, http.MethodGet, "/v1/attachments/"+md.AttachmentID, "")
			if got.Code != http.StatusOK || got.Body.String() != "# Rapor\n" {
				t.Fatalf("download %d %q", got.Code, got.Body.String())
			}

			items := journalFileItems(t, f.router, cj)
			if len(items) != 1 {
				t.Fatalf("journal items %+v", items)
			}
			d := items[0]
			if d.Type != journalTypeNotice || d.Status != chatjournal.StatusCompleted || d.FileID != ev.NoticeID || d.NoticeID != "" || d.Caption != ev.Caption ||
				d.At != ev.At.UTC().Format(time.RFC3339Nano) || len(d.Files) != 2 || d.Files[0] != (chatjournal.ItemFile{AttachmentID: md.AttachmentID, Name: md.Name, MIME: md.MIME, Size: md.Size}) ||
				!strings.HasPrefix(d.Text, "Dosya gönderildi: rapor.md (8 bayt), grafik.png (") || !strings.HasSuffix(d.Text, " - "+ev.Caption) {
				t.Fatalf("journal item %+v", d)
			}
			// The turn listing says nothing of it.
			if _, raw := noticeListings(t, f.handler); strings.Contains(raw, "rapor") || strings.Contains(raw, "fil_") {
				t.Fatalf("listing %s", raw)
			}
		})
	}
}

// Outside the working directory: a once-only card every time, full_auto
// included, with the full path and size; denied, nothing is stored.
func TestNativeChatSendFileOutsideAsks(t *testing.T) {
	base, work, outside := sendFileFolders(t)
	for _, decision := range []string{"always", "deny"} {
		t.Run(decision, func(t *testing.T) {
			f := newNativeChatFixture(t, WithAllowedWorkdirRoots([]string{base}))
			withPlanStore(t, f)
			f.llm.queue(
				sseTools(llmCall{"c1", tools.ToolSendFileToUser, sendFileArgs(t, "token=SAHTE0000SAHTE0000", outside)}),
				sseTools(llmCall{"c2", tools.ToolSendFileToUser, sendFileArgs(t, "", outside)}), sseText("bitti"))
			s := f.start(t, map[string]any{"approval_mode": "full_auto", "workdir": work})
			until := func(typ string) turnregistry.Event {
				ev := s.next(t)
				for ev.Type != typ {
					ev = s.next(t)
				}
				return ev
			}
			for i := 0; i < 2; i++ {
				card := until("approval_request")
				if card.OnceOnly == nil || !*card.OnceOnly || !strings.Contains(card.Summary, outside+" (boyut bilinmiyor)") || card.Tool != tools.ToolSendFileToUser ||
					strings.Contains(card.Summary+string(card.Input), "SAHTE0000") {
					t.Fatalf("card %+v", card.StreamEvent)
				}
				f.decide(t, card.ApprovalID, decision)
				if i == 0 {
					until("tool_result")
				}
			}
			events := s.rest(t)
			want := 2
			if decision == "deny" {
				want = 0
				if r := resultsByCall(events)["c2"]; !r.IsError || !strings.Contains(r.Output, "reddetti") {
					t.Fatalf("denied %+v", r.StreamEvent)
				}
			}
			if n := storedAttachments(t, f.attachments); n != want {
				t.Fatalf("stored %d, want %d", n, want)
			}
		})
	}
}

// What Read never gives, and a type the store does not take: refused without
// a card in full_auto, nothing stored, no event.
func TestNativeChatSendFileRefusals(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	writeSendFile(t, filepath.Join(f.workDir, ".env"), "A=1")
	writeSendFile(t, filepath.Join(f.workDir, ".ssh", "config"), "x")
	writeSendFile(t, filepath.Join(f.workDir, "a.exe"), "MZ")
	writeSendFile(t, filepath.Join(f.workDir, "sahte.png"), "png değil")
	writeSendFile(t, filepath.Join(f.workDir, "iyi.txt"), "iyi")
	f.llm.queue(sseTools(
		llmCall{"env", tools.ToolSendFileToUser, sendFileArgs(t, "", "iyi.txt", ".env")},
		llmCall{"ssh", tools.ToolSendFileToUser, sendFileArgs(t, "", ".ssh/config")},
		llmCall{"exe", tools.ToolSendFileToUser, sendFileArgs(t, "", "a.exe")},
		llmCall{"png", tools.ToolSendFileToUser, sendFileArgs(t, "", "sahte.png")},
		// The store itself, by its path.
		llmCall{"store", tools.ToolSendFileToUser, sendFileArgs(t, "", f.attachments.Dir())},
	), sseText("bitti"))
	_, _, events := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
	for id, want := range map[string]string{"env": ".env", "ssh": "gizli dosya", "exe": "bu tür gönderilemez", "png": "bu tür gönderilemez", "store": ""} {
		if r := resultsByCall(events)[id]; !r.IsError || !strings.Contains(r.Output, want) {
			t.Errorf("%s: %+v", id, r.StreamEvent)
		}
	}
	if len(eventsOfTypeTurn(events, "user_file")) != 0 || len(eventsOfTypeTurn(events, "approval_request")) != 0 || storedAttachments(t, f.attachments) != 0 {
		t.Fatalf("events %s, stored %d", turnEventTypes(events), storedAttachments(t, f.attachments))
	}
}

// The tool list: right before NotifyUser; with -send-file=false, or without an
// attachment store, in none.
func TestNativeChatSendFileToolList(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(sseText("bir"))
	f.runTurn(t, map[string]any{})
	names := toolNamesOf(t, f.llm.rawTools(t, 0))
	n := len(names)
	if got := strings.Join(names[n-8:n-6], ","); got != "SendFileToUser,NotifyUser" {
		t.Fatalf("tools %v", names)
	}
	off := newNativeChatFixture(t)
	withPlanStore(t, off)
	off.deps.SendFileOff = true
	off.llm.queue(sseText("bir"))
	off.runTurn(t, map[string]any{})
	offNames := toolNamesOf(t, off.llm.rawTools(t, 0))
	if strings.Join(offNames, ",") != strings.Join(append(append([]string{}, names[:n-8]...), names[n-7:]...), ",") {
		t.Fatalf("with the switch off:\n%v\n%v", offNames, names)
	}
}

// A goal turn nobody reads: a file in the working directory goes; one that
// needs the person's word is refused, and the turn goes on.
func TestGoalTurnSendsFiles(t *testing.T) {
	base, work, outside := sendFileFolders(t)
	f, p := newGoalLoopFixture(t, false, WithAllowedWorkdirRoots([]string{base}))
	writeSendFile(t, filepath.Join(work, "rapor.md"), "# Rapor\n")
	f.llm.queue(
		sseTools(llmCall{"c_goal", "CreateGoal", `{"objective":"Göçü bitir","success_criteria":["testler geçiyor"]}`}), sseText("hedef açıldı"),
		sseTools(llmCall{"g_out", tools.ToolSendFileToUser, sendFileArgs(t, "", outside)}),
		sseTools(llmCall{"g_in", tools.ToolSendFileToUser, sendFileArgs(t, "", "rapor.md")}),
		sseTools(llmCall{"g_done", "UpdateGoal", `{"status":"complete","evidence":["go test temiz"]}`}), sseText("bitti"),
	)
	s := f.start(t, map[string]any{"approval_mode": "full_auto", "workdir": work})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "once")
	s.rest(t)
	d := p.expect(t, goalStarted)
	events := f.follow(t, d.TurnID).rest(t)
	results := resultsByCall(events)
	if r := results["g_out"]; !r.IsError || !strings.Contains(r.Output, "soracak kimse yok") {
		t.Fatalf("outside on a goal turn %+v", r.StreamEvent)
	}
	if r := results["g_in"]; r.IsError || len(eventsOfTypeTurn(events, "user_file")) != 1 {
		t.Fatalf("inside on a goal turn %+v (%s)", r.StreamEvent, turnEventTypes(events))
	}
	if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
		t.Fatalf("card in a goal turn %+v", asks[0].StreamEvent)
	}
	p.expect(t, goalSkipInactive)
}

func sendFileBridge(t *testing.T, opts ...HandlerOption) (*goalBridgeFixture, *AttachmentStore) {
	t.Helper()
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	return newGoalBridgeFixture(t, append([]HandlerOption{WithAttachmentStore(store)}, opts...)...), store
}

// The bridge (Claude and Codex): the tool is offered right before NotifyUser;
// a relative path is the chat's working directory's; the files reach the
// turn's own stream and journal; a file outside opens the card through the
// MCP call. The switch off, it is not offered.
func TestChatStream_BridgeSendFile(t *testing.T) {
	base, work, outside := sendFileFolders(t)
	writeSendFile(t, filepath.Join(work, "out", "rapor.md"), "# Rapor\n")
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f, store := sendFileBridge(t, WithChatJournal(cj), WithAllowedWorkdirRoots([]string{base}))
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{
				{tools.ToolSendFileToUser, sendFileArgs(t, "token=SAHTE0000SAHTE0000", "out/rapor.md")},
				{tools.ToolSendFileToUser, sendFileArgs(t, "", outside)},
				{tools.ToolSendFileToUser, sendFileArgs(t, "", ".env")},
			}})
			s := f.start(t, map[string]any{"brand": brand, "approval_mode": "full_auto", "conversation_id": "c1", "workdir": work})
			card := s.until(t, "approval_request")
			if card.OnceOnly == nil || !*card.OnceOnly || !strings.Contains(card.Summary, outside) {
				t.Fatalf("card %+v", card)
			}
			f.decide(t, card.ApprovalID, "once")
			events := s.rest(t)
			for n := 1; n <= 2; n++ {
				if r := resultOf(t, events, n); r.IsError || !strings.Contains(r.Output, `"delivered":true`) {
					t.Fatalf("call %d: %+v", n, r)
				}
			}
			if r := resultOf(t, events, 3); !r.IsError {
				t.Fatalf(".env %+v", r)
			}
			sent := eventsOf(events, "user_file")
			if len(sent) != 2 || len(sent[0].Files) != 1 || sent[0].Files[0].Name != "rapor.md" || sent[1].Files[0].Name != "a.txt" {
				t.Fatalf("user_file %+v (%v)", sent, streamTypes(events))
			}
			if use := string(eventsOf(events, "tool_use")[0].Input); strings.Contains(use, "SAHTE0000") || !strings.Contains(use, "out/rapor.md") {
				t.Fatalf("tool_use %s", use)
			}
			if a, err := store.Get(sent[0].Files[0].AttachmentID); err != nil || !a.Attached || a.Sent == nil || a.Sent.ConversationID != "c1" {
				t.Fatalf("attachment %+v (%v)", a, err)
			}
			if items := journalFileItems(t, testRouter(t, &fakeExecutor{}), cj); len(items) != 2 || items[0].FileID != sent[0].NoticeID {
				t.Fatalf("journal %+v", items)
			}
			names, lists := f.cli.offered()
			n := len(names[0])
			if got := strings.Join(names[0][n-6:n-4], ","); got != "SendFileToUser,NotifyUser" {
				t.Fatalf("tools %v", names[0])
			}
			if !strings.Contains(lists[0], `"name":"SendFileToUser"`) {
				t.Fatal("not listed")
			}

			f.deps.SendFileOff = true
			f.cli.queue(goalBridgeTurn{})
			f.turn(t, map[string]any{"brand": brand, "cli_session_id": brand + "-session", "approval_mode": "ask"})
			names, _ = f.cli.offered()
			if strings.Join(names[1], ",") != strings.Join(append(append([]string{}, names[0][:n-6]...), names[0][n-5:]...), ",") {
				t.Fatalf("the switch:\n%v\n%v", names[1], names[0])
			}
		})
	}
}

// Claude's bridge in plan mode: the plan lock lets the tool through.
func TestChatStream_BridgeSendFileUnderPlanMode(t *testing.T) {
	f, _ := sendFileBridge(t)
	writeSendFile(t, filepath.Join(f.workDir, "a.txt"), "a")
	f.chat(t, "claude", nil)
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolSendFileToUser, sendFileArgs(t, "", "a.txt")}}})
	events := f.turn(t, map[string]any{"brand": "claude", "cli_session_id": "claude-session", "approval_mode": "full_auto", "plan_mode": true})
	if r := resultOf(t, events, 1); r.IsError || len(eventsOf(events, "user_file")) != 1 {
		t.Fatalf("in plan mode %+v", r)
	}
}

func TestSendFileIsNotElsewhere(t *testing.T) {
	// The raw /v1/mcp endpoint (no main chat).
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	list := f.rpc(t, "chat-raw", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Body.String()
	if !strings.Contains(list, `"name":"Read"`) || strings.Contains(list, tools.ToolSendFileToUser) {
		t.Fatalf("tools/list %s", list)
	}
	// No attachment store, or the switch off: no host, so no tool.
	if chatFileHost(f.deps, nil, "s", "c1", &turnOutlet{}, true) != nil {
		t.Fatal("a host without a store")
	}
}

// A call whose turn is gone, or whose second file cannot be stored, leaves no
// attachment behind.
func TestSendFileLeavesNoOrphans(t *testing.T) {
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeSendFile(t, filepath.Join(root, "a.txt"), "a")
	wd, err := tools.NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	outlet := &turnOutlet{}
	host := chatFileHost(&HarnessDeps{}, store, "s", "c1", outlet, true)
	outlet.open(func(router.StreamEvent) { t.Error("published on a closed turn") })()
	res := tools.NewSendFileToUser(wd, host).Execute(t.Context(), json.RawMessage(`{"paths":["a.txt"]}`))
	if !res.IsError || storedAttachments(t, store) != 0 {
		t.Fatalf("%+v, stored %d", res, storedAttachments(t, store))
	}
}

// Fix round 2, finding 4, on the real store: a turn cancelled while its files
// are being stored, or a copy that panics, leaves nothing in the store's
// directory and publishes no event.
func TestSendFileCancelledLeavesNothing(t *testing.T) {
	for _, when := range []string{"first copy", "last copy", "panic in the body"} {
		t.Run(when, func(t *testing.T) {
			store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			writeSendFile(t, filepath.Join(root, "a.txt"), "a")
			writeSendFile(t, filepath.Join(root, "b.txt"), "b")
			wd, err := tools.NewWorkdir(root)
			if err != nil {
				t.Fatal(err)
			}
			outlet := &turnOutlet{}
			defer outlet.open(func(ev router.StreamEvent) { t.Errorf("published %+v", ev) })()
			host := chatFileHost(&HarnessDeps{}, store, "s", "c1", outlet, true)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			copies, put := 0, host.Store
			host.Store = func(name string, body io.Reader) (tools.SentFile, error) {
				copies++
				if when == "panic in the body" && copies == 2 {
					body = panicReader{}
				}
				sent, err := put(name, body)
				if when == "first copy" && copies == 1 || when == "last copy" && copies == 2 {
					cancel()
				}
				return sent, err
			}
			registry := tools.NewRegistry()
			registry.Register(tools.NewSendFileToUser(wd, host))
			res := registry.Dispatch(ctx, tools.Call{ID: "c", Name: tools.ToolSendFileToUser, Input: json.RawMessage(`{"paths":["a.txt","b.txt"]}`)})
			entries, err := os.ReadDir(store.Dir())
			if err != nil {
				t.Fatal(err)
			}
			if !res.IsError || len(entries) != 0 {
				t.Fatalf("%+v, %d entries left", res, len(entries))
			}
		})
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("uydurma") }

// The store's copy of any accepted type, under the uploads' rules.
func TestImportFile(t *testing.T) {
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.ImportFile("rapor.md", strings.NewReader("# a"), "c1", "s1")
	if err != nil || a.Name != "rapor.md" || a.Kind != attachmentText || !a.Attached || a.Owner != attachmentOwnerServer || a.Size != 3 {
		t.Fatalf("%+v (%v)", a, err)
	}
	if got, err := store.Get(a.ID); err != nil || got.Sent == nil || got.Sent.ConversationID != "c1" || got.Sent.SessionID != "s1" {
		t.Fatalf("binding %+v (%v)", got.Sent, err)
	}
	for name, body := range map[string]string{"a.exe": "MZ", "a.png": "png değil", "a.txt": "a\x00b"} {
		if _, err := store.ImportFile(name, strings.NewReader(body), "c1", "s1"); err == nil {
			t.Errorf("%s stored", name)
		}
	}
	if n := storedAttachments(t, store); n != 1 {
		t.Fatalf("stored %d", n)
	}
}

// sentStore is a store on a clock of the test's, holding an upload of the
// owner's that was sent and a generated image beside the files of the test:
// others checks that both are still there.
func sentStore(t *testing.T) (store *AttachmentStore, at *time.Time, others func()) {
	t.Helper()
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	store.now = func() time.Time { return now }
	upload, err := store.Upload("yuklenen.txt", "text/plain", strings.NewReader("kullanıcının"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttached([]string{upload.ID}); err != nil {
		t.Fatal(err)
	}
	generated, err := store.storeAttached(func(id string) string { return "generated-" + id[:8] + ".png" }, "image/png",
		strings.NewReader("\x89PNG\r\n\x1a\nuydurma"), image.Config{Width: 1, Height: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store, &now, func() {
		t.Helper()
		for _, id := range []string{upload.ID, generated.ID} {
			if a, err := store.Get(id); err != nil || a.Sent != nil {
				t.Fatalf("%+v (%v)", a, err)
			}
		}
	}
}

func importSent(t *testing.T, s *AttachmentStore, name, body string) string {
	t.Helper()
	a, err := s.ImportFile(name, strings.NewReader(body), "c1", "s1")
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// A sent file goes 90 days after it was last opened (GET or HEAD); an upload
// and a generated image stay as they did.
func TestSentFilesExpireAfterTheirLastUse(t *testing.T) {
	store, now, others := sentStore(t)
	handler := testAttachmentHandler(t, store)
	status := func(method, id string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/v1/attachments/"+id, nil))
		return rec.Code
	}
	idle, read, seen := importSent(t, store, "a.txt", "a"), importSent(t, store, "b.txt", "b"), importSent(t, store, "c.txt", "c")
	start := *now
	*now = start.Add(60 * 24 * time.Hour)
	if a, b := status(http.MethodGet, read), status(http.MethodHead, seen); a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("status %d, %d", a, b)
	}
	*now = start.Add(sentFileRetention - time.Second)
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if n := storedAttachments(t, store); n != 5 {
		t.Fatalf("a second early: %d left", n)
	}
	*now = start.Add(sentFileRetention)
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if code := status(http.MethodGet, idle); code != http.StatusNotFound {
		t.Fatalf("expired file: %d", code)
	}
	if _, err := store.Get(read); err != nil {
		t.Fatalf("read 30 days ago: %v", err)
	}
	if _, err := store.Get(seen); err != nil {
		t.Fatalf("looked at 30 days ago: %v", err)
	}
	// The binding outlives the opening.
	if a, _ := store.Get(read); a.Sent == nil || a.Sent.ConversationID != "c1" || !a.Attached || a.Owner != attachmentOwnerServer || a.Size != 1 {
		t.Fatalf("after it was opened %+v", a)
	}
	*now = start.Add(60*24*time.Hour + sentFileRetention)
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if n := storedAttachments(t, store); n != 2 {
		t.Fatalf("%d left", n)
	}
	others()
}

// The sent files together are bounded: a new one takes the place of those
// opened longest ago, which then answer 404; uploads and generated images
// neither count nor go.
func TestSentFilesTotalIsBounded(t *testing.T) {
	if sentFilesMaxBytes != 2<<30 || sentFileRetention != 90*24*time.Hour {
		t.Fatalf("bounds %d, %s", sentFilesMaxBytes, sentFileRetention)
	}
	store, now, others := sentStore(t)
	store.sentMax = 10
	handler := testAttachmentHandler(t, store)
	get := func(id string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/attachments/"+id, nil))
		return rec.Code
	}
	ids := map[string]string{}
	for _, name := range []string{"a", "b", "c"} {
		ids[name] = importSent(t, store, name+".txt", "xxx")
		*now = now.Add(2 * time.Hour)
	}
	if code := get(ids["a"]); code != http.StatusOK {
		t.Fatal(code)
	}
	*now = now.Add(2 * time.Hour)
	ids["d"] = importSent(t, store, "d.txt", "xxx")
	for name, want := range map[string]int{"a": 200, "b": 404, "c": 200, "d": 200} {
		if code := get(ids[name]); code != want {
			t.Errorf("%s: %d, want %d", name, code, want)
		}
	}
	// One as large as the bound leaves only itself.
	big := importSent(t, store, "e.txt", "xxxxxxxxxx")
	if code := get(big); code != http.StatusOK || storedAttachments(t, store) != 3 {
		t.Fatalf("%d, %d left", code, storedAttachments(t, store))
	}
	// The cleanup keeps to it as well (a bound lowered since).
	store.sentMax = 9
	if err := store.CleanupExpired(*now); err != nil {
		t.Fatal(err)
	}
	if code := get(big); code != http.StatusNotFound {
		t.Fatal(code)
	}
	others()
}

// Deleting a chat: the gateway has no route for it, the desktop releases the
// chat's files by id (POST /v1/attachments/release). A sent file goes that way
// at once and answers 404 from then on.
func TestSentFileIsReleasedWithItsChat(t *testing.T) {
	store, _, others := sentStore(t)
	handler := testAttachmentHandler(t, store)
	id, other := importSent(t, store, "a.txt", "a"), importSent(t, store, "b.txt", "b")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/attachments/release", strings.NewReader(`{"ids":["`+id+`"]}`)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("release %d %s", rec.Code, rec.Body)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/v1/attachments/"+id, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %d", method, rec.Code)
		}
	}
	if _, err := store.Get(other); err != nil {
		t.Fatal(err)
	}
	others()
}

// A refused call - the person said no, a wrong type, the store refusing -
// leaves nothing in the store's directory, its snapshots included; while the
// card is open the snapshot has no name there.
func TestSendFileLeavesNoSnapshots(t *testing.T) {
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// Read before its card: a private key's header is known only then.
	writeSendFile(t, filepath.Join(root, "l.txt"), "-----BEGIN PRIVATE "+"KEY-----\nuydurma\n")
	writeSendFile(t, filepath.Join(root, "a.exe"), "MZ")
	wd, err := tools.NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	left := func() int {
		entries, err := os.ReadDir(store.Dir())
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	host := chatFileHost(&HarnessDeps{}, store, "s", "c1", &turnOutlet{}, true)
	cards := 0
	host.Confirm = func(context.Context, tools.Call, string) (bool, string) {
		cards++
		if n := left(); n != 0 {
			t.Errorf("%d entries while the card is open", n)
		}
		return false, ""
	}
	for _, path := range []string{"l.txt", "a.exe"} {
		if res := tools.NewSendFileToUser(wd, host).Execute(t.Context(), json.RawMessage(`{"paths":["`+path+`"]}`)); !res.IsError || left() != 0 {
			t.Fatalf("%s: %+v, %d left", path, res, left())
		}
	}
	if cards != 1 {
		t.Fatalf("cards %d", cards)
	}
}

// The registry keeps a user_file's files apart from a generated image's: an
// undelivered event does not take the attachment away.
func TestUserFileIsNotATrackedImage(t *testing.T) {
	ev := userFileEvent(tools.FileDelivery{ID: "fil_1", At: time.Now(), Files: []tools.SentFile{{AttachmentID: "x", Name: "a.txt", MIME: "text/plain", Size: 1}}})
	if ev.Type != turnregistry.EventUserFile || ev.Attachment != nil || ev.NoticeID != "fil_1" || len(ev.Files) != 1 {
		t.Fatalf("event %+v", ev)
	}
}

// A stored user_file (chat-core's item) is imported as the live writer
// journals it, through the same cleaning; one with no usable file is skipped.
func TestChatJournalImportKeepsUserFiles(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	id := strings.Repeat("A", 32)
	item := func(n, attachments string) string {
		return `{"id":"turn:T1:` + n + `","kind":"user_file","text":null,"tool":null,"input":{"file_id":"fil_1","caption":"not\npassword=hunter2x","at":"2026-12-10T10:00:00Z"},` +
			`"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null,"attachments":` + attachments + `}`
	}
	good := item("4", `[{"id":"`+id+`","name":"a/b.txt","kind":"text","mime":"text/plain","size":2048},{"id":"../x","name":"k.txt","kind":"text","mime":"text/plain","size":1}]`)
	if code, out := postImport(t, h, importBody(wireUser, good, item("5", `[]`))); code != http.StatusOK || out["imported"] != true || out["skipped"] != float64(1) {
		t.Fatalf("import = %d %v", code, out)
	}
	_, items := getItems(t, h, "")
	if len(items.Rows) != 3 {
		t.Fatalf("rows %d", len(items.Rows))
	}
	var d chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[2].Data, &d)
	if d.Type != journalTypeNotice || d.FileID != "fil_1" || d.Caption != "not password=[gizlendi]" || d.At != "2026-12-10T10:00:00Z" || len(d.Files) != 1 ||
		d.Files[0] != (chatjournal.ItemFile{AttachmentID: id, Name: "a_b.txt", MIME: "text/plain", Size: 2048}) ||
		d.Text != "Dosya gönderildi: a_b.txt (2 KB) - not password=[gizlendi]" {
		t.Fatalf("item %+v", d)
	}
}
