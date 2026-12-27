package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/harness/tools"
)

// Text attachments on a native main chat turn (H3.6a).

func (f *nativeChatFixture) uploadAttachment(t *testing.T, name, mime, content, owner string) Attachment {
	t.Helper()
	a, err := f.attachments.upload(name, mime, strings.NewReader(content), int64(len(content)), owner)
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	return a
}

func (f *nativeChatFixture) attachmentSent(t *testing.T, id string) bool {
	t.Helper()
	a, err := f.attachments.Get(id)
	if err != nil {
		t.Fatalf("attachment %s: %v", id, err)
	}
	return a.Attached
}

// doAs is f.do on behalf of a paired device (empty: the owner).
func (f *nativeChatFixture) doAs(t *testing.T, device, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if device != "" {
		r.Header.Set(deviceIDHeader, device)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

// lastUserText is the text of the last user message a provider request
// carries.
func lastUserText(req llmRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			return req.Messages[i].text()
		}
	}
	return ""
}

func userTexts(req llmRequest) []string {
	var out []string
	for _, m := range req.Messages {
		if m.Role == "user" {
			out = append(out, m.text())
		}
	}
	return out
}

// (1) The text reaches the model inside the user's message, in the bridge's
// own form; the journal keeps the visible text and the ids; the files are
// marked sent; the next turn's history carries the embedded text.
func TestNativeChatTextAttachmentReachesTheModelOnly(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	a := f.uploadAttachment(t, "notlar.txt", "text/plain", "birinci gizli içerik 777", "")
	b := f.uploadAttachment(t, "plan.md", "text/markdown", "# ikinci içerik 888", "")
	f.llm.queue(sseText("okudum"), sseText("devam ediyorum"))

	s := f.start(t, map[string]any{"attachments": []string{a.ID, b.ID}, "conversation_id": "c1"})
	session := s.expect(t, "session")[0]
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}

	// The same bytes a bridge turn puts in its prompt for these files.
	want, roots, err := appendBridgeTextAttachments("selam", []Attachment{a, b})
	if err != nil || len(roots) != 0 {
		t.Fatalf("bridge form: %v %v", err, roots)
	}
	if !strings.HasPrefix(want, "selam\n\nEkli metin dosyaları:\n\nEk 1: notlar.txt\nbirinci gizli içerik 777\n\n---\n\nEk 2: plan.md\n") {
		t.Fatalf("bridge form %q", want)
	}
	if got := lastUserText(f.llm.request(t, 0)); got != want {
		t.Fatalf("provider user message %q, want %q", got, want)
	}
	if saved := f.conversation(t, session.SessionID); len(saved) != 2 || saved[0].Content != want {
		t.Fatalf("saved %+v", saved)
	}
	if !f.attachmentSent(t, a.ID) || !f.attachmentSent(t, b.ID) {
		t.Fatal("attachments of a turn that ran are not marked sent")
	}

	flushJournal(t, cj)
	items := f.do(t, http.MethodGet, "/v1/chat/conversations/c1/items", "")
	if items.Code != http.StatusOK {
		t.Fatalf("journal: %d %s", items.Code, items.Body.String())
	}
	journal := items.Body.String()
	if !strings.Contains(journal, `"selam"`) || !strings.Contains(journal, a.ID) || !strings.Contains(journal, b.ID) {
		t.Fatalf("journal lacks the visible text or the ids: %s", journal)
	}
	if strings.Contains(journal, "gizli içerik") || strings.Contains(journal, "Ekli metin dosyaları") {
		t.Fatalf("journal carries the embedded text: %s", journal)
	}

	next := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "sonra?"})
	next.expect(t, "session")
	next.rest(t)
	if got := userTexts(f.llm.request(t, 1)); len(got) != 2 || got[0] != want || got[1] != "sonra?" {
		t.Fatalf("second request user messages %q", got)
	}
}

// One file of exactly the limit fits.
func TestNativeChatTextAttachmentAtTheLimit(t *testing.T) {
	f := newNativeChatFixture(t)
	a := f.uploadAttachment(t, "tam.txt", "text/plain", strings.Repeat("q", int(maxNativeTextAttachmentBytes)), "")
	f.llm.queue(sseText("tamam"))
	s := f.start(t, map[string]any{"attachments": []string{a.ID}})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}
	if got := strings.Count(lastUserText(f.llm.request(t, 0)), "q"); got != int(maxNativeTextAttachmentBytes) {
		t.Fatalf("embedded %d bytes", got)
	}
}

// nativeChatTrace is what a refused turn must leave as it found: the chat
// records, the conversations, the scratch folders, the provider's requests.
type nativeChatTrace struct {
	records, conversations, workspace, requests int
}

func (f *nativeChatFixture) trace(t *testing.T) nativeChatTrace {
	t.Helper()
	store, err := f.sessions.nativeConversations()
	if err != nil {
		t.Fatal(err)
	}
	conversations, _ := os.ReadDir(store.Dir())
	workspace, _ := os.ReadDir(f.sessions.workspace)
	return nativeChatTrace{records: len(chatRecordFiles(t, f.sessions)), conversations: len(conversations),
		workspace: len(workspace), requests: f.llm.count()}
}

// (2, 3) Over the limit (one file, or the message's text together), an image
// or a PDF: 400 before anything runs, worded without the path or the
// content, and nothing left behind on a new chat or on a resumed one (no
// record, conversation or folder; the resumed record unmarked, its
// conversation unchanged), the files not marked sent. The resumed chat goes
// on afterwards.
func TestNativeChatAttachmentRefusalsLeaveNoTrace(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, sessionID := f.firstTurn(t)
	recordBefore := recordFile(t, f, cli)

	const secret = "gizli-icerik-5151"
	big := f.uploadAttachment(t, "buyuk.txt", "text/plain", secret+strings.Repeat("b", int(maxNativeTextAttachmentBytes)), "")
	half := strings.Repeat("h", int(maxNativeTextAttachmentBytes/2)+1)
	h1 := f.uploadAttachment(t, "yari-1.txt", "text/plain", secret+half, "")
	h2 := f.uploadAttachment(t, "yari-2.txt", "text/plain", secret+half, "")
	small := f.uploadAttachment(t, "kucuk.txt", "text/plain", secret, "")
	img := f.uploadAttachment(t, "resim.png", "image/png", "\x89PNG\r\n\x1a\nfixture", "")
	pdf := f.uploadAttachment(t, "belge.pdf", "application/pdf", "%PDF-1.4\n%%EOF\n", "")

	cases := map[string]struct {
		ids  []string
		want string
	}{
		// Past the embedded bound a text is now read with Read (H3.6e,
		// chat_native_read_test.go); refused only for an agent without file
		// tools.
		"one file, no file tools": {[]string{big.ID}, "dosya erişimi kapalı"},
		"together, no file tools": {[]string{h1.ID, h2.ID}, "dosya erişimi kapalı"},
		// The fixture's model is not known to see: the image is refused
		// before it is read (a broken one for a model that sees:
		// chat_native_images_test.go).
		"image":     {[]string{small.ID, img.ID}, "Bu modelin görsel desteği bilinmiyor"},
		"pdf":       {[]string{pdf.ID, small.ID}, "poppler gerekli"},
		"unknown":   {[]string{strings.Repeat("x", 32)}, "bilinmeyen veya silinmiş ek"},
		"same file": {[]string{small.ID, small.ID}, "aynı ek birden fazla kez"},
	}
	before := f.trace(t)
	setAccess := func(access agents.FilesystemAccess) {
		agent, _ := f.deps.Engine.Agents.Resolve("kirke")
		agent.FilesystemAccess = access
		if err := f.deps.Engine.Agents.Update("kirke", agent); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range cases {
		if strings.HasSuffix(name, "no file tools") {
			setAccess(agents.FilesystemAccessNone)
		} else {
			setAccess(agents.FilesystemAccessAuto)
		}
		for _, resumed := range []bool{false, true} {
			extra := map[string]any{"attachments": tc.ids, "prompt": "bak"}
			if resumed {
				extra["cli_session_id"] = cli
			} else {
				extra["workdir"] = nil
			}
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
			body := rec.Body.String()
			if rec.Code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
				t.Errorf("%s (resumed %v): %d %s", name, resumed, rec.Code, body)
			}
			if strings.Contains(body, secret) || strings.Contains(body, f.attachments.Dir()) || strings.Contains(body, string(filepath.Separator)+"attachments") {
				t.Errorf("%s (resumed %v): the answer carries content or a path: %s", name, resumed, body)
			}
		}
	}
	setAccess(agents.FilesystemAccessAuto)
	if got := f.trace(t); got != before {
		t.Fatalf("refused turns left a trace: %+v, before %+v", got, before)
	}
	if got := recordFile(t, f, cli); got != recordBefore {
		t.Fatalf("record %s, before %s", got, recordBefore)
	}
	if saved := f.conversation(t, sessionID); len(saved) != 2 {
		t.Fatalf("conversation %+v", saved)
	}
	for _, a := range []Attachment{big, h1, h2, small, img, pdf} {
		if f.attachmentSent(t, a.ID) {
			t.Fatalf("%s marked sent by a refused turn", a.Name)
		}
	}
	if !f.deps.startSession(sessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(sessionID)
	f.llm.queue(sseText("tamam"))
	s := f.start(t, map[string]any{"cli_session_id": cli, "attachments": []string{small.ID}})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("resume %s", turnEventTypes(rest))
	}
}

// (4) A paired device attaches only what it uploaded: another device's file
// and a missing one answer alike; its own works.
func TestNativeChatDeviceAttachments(t *testing.T) {
	f := newNativeChatFixture(t)
	mine := f.uploadAttachment(t, "benim.txt", "text/plain", "benim içeriğim", "dev-a")
	other := f.uploadAttachment(t, "onun.txt", "text/plain", "onun içeriği", "dev-b")
	owners := f.uploadAttachment(t, "sahip.txt", "text/plain", "sahibin içeriği", "")
	missing := strings.Repeat("m", 32)

	var answers []string
	for _, id := range []string{other.ID, owners.ID, missing} {
		rec := f.doAs(t, "dev-a", http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{id}}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body.String())
		}
		answers = append(answers, rec.Body.String())
	}
	if answers[0] != answers[1] || answers[1] != answers[2] || strings.Contains(answers[0], other.ID) {
		t.Fatalf("answers differ or name the id: %q", answers)
	}
	if f.attachmentSent(t, other.ID) || f.attachmentSent(t, owners.ID) || f.llm.count() != 0 {
		t.Fatal("a refused device turn marked a file or reached the provider")
	}

	f.llm.queue(sseText("tamam"))
	rec := f.doAs(t, "dev-a", http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{mine.ID}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("own file: %d %s", rec.Code, rec.Body.String())
	}
	if events := decodeTurnEvents(t, rec.Body.String()); len(eventsOfTypeTurn(events, "done")) != 1 {
		t.Fatalf("own file turn %s", turnEventTypes(events))
	}
	if got := lastUserText(f.llm.request(t, 0)); !strings.Contains(got, "Ek 1: benim.txt\nbenim içeriğim") {
		t.Fatalf("provider user message %q", got)
	}
	if !f.attachmentSent(t, mine.ID) {
		t.Fatal("the device's own file is not marked sent")
	}
}

// (5) A turn that fails, and one stopped before it ran: the saved user
// message carries the embedded text, the files are marked sent (the chat
// keeps them), and the next turn goes on from that history.
func TestNativeChatAttachmentOnAFailedOrStoppedTurn(t *testing.T) {
	t.Run("provider error", func(t *testing.T) {
		f := newNativeChatFixture(t)
		a := f.uploadAttachment(t, "hata.txt", "text/plain", "hatalı turun içeriği", "")
		f.llm.queue(llmStatus(http.StatusBadRequest, `{"error":{"message":"olmadı"}}`), sseText("şimdi oldu"))
		s := f.start(t, map[string]any{"attachments": []string{a.ID}})
		session := s.expect(t, "session")[0]
		if rest := s.rest(t); turnEventTypes(rest) != "error" {
			t.Fatalf("after session: %s", turnEventTypes(rest))
		}
		assertEmbeddedThenResumes(t, f, session.SessionID, session.CLISessionID, a, harness.InterruptedByErrorNote)
	})
	t.Run("stopped before it ran", func(t *testing.T) {
		f := newNativeChatFixture(t)
		a := f.uploadAttachment(t, "dur.txt", "text/plain", "durdurulan turun içeriği", "")
		var stops atomic.Int32
		f.sessions.beforeNativeRun = func(turnID string) {
			if stops.Add(1) != 1 {
				return
			}
			if rec := f.do(t, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", ""); rec.Code != http.StatusNoContent {
				t.Errorf("cancel: %d %s", rec.Code, rec.Body.String())
			}
		}
		f.llm.queue(sseText("şimdi oldu"))
		s := f.start(t, map[string]any{"attachments": []string{a.ID}})
		session := s.expect(t, "session")[0]
		s.rest(t)
		if f.llm.count() != 0 {
			t.Fatalf("a stopped turn reached the provider: %d", f.llm.count())
		}
		assertEmbeddedThenResumes(t, f, session.SessionID, session.CLISessionID, a, harness.InterruptedByUserNote)
	})
}

func assertEmbeddedThenResumes(t *testing.T, f *nativeChatFixture, sessionID, cli string, a Attachment, note string) {
	t.Helper()
	want, _, err := appendBridgeTextAttachments("selam", []Attachment{a})
	if err != nil {
		t.Fatal(err)
	}
	saved := f.conversation(t, sessionID)
	if len(saved) != 2 || saved[0].Content != want || saved[1].Content != note {
		t.Fatalf("saved %+v", saved)
	}
	if !f.attachmentSent(t, a.ID) {
		t.Fatal("the attachment of a turn that started is not marked sent")
	}
	next := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "tekrar"})
	next.expect(t, "session")
	if rest := next.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("resume %s", turnEventTypes(rest))
	}
	req := f.llm.request(t, f.llm.count()-1)
	if got := userTexts(req); len(got) != 2 || got[0] != want || got[1] != "tekrar" {
		t.Fatalf("resumed request user messages %q", got)
	}
	assertValidHistory(t, req)
}

// (7) The attachment store is out of the native turn's file tools even when
// the chat's folder holds it (the local launcher's $PROJECT_DIR/attachments):
// the model cannot read a file or its metadata, nor list the store.
func TestNativeChatCannotReadTheAttachmentStore(t *testing.T) {
	f := newNativeChatFixture(t)
	if f.deps.Engine.AttachmentsRoot != f.attachments.Dir() {
		t.Fatalf("engine protects %q, store is %q", f.deps.Engine.AttachmentsRoot, f.attachments.Dir())
	}
	a := f.uploadAttachment(t, "baskasi.txt", "text/plain", "başka sohbetin içeriği 9191", "")
	if err := os.WriteFile(filepath.Join(f.attachmentsParent, "proje.txt"), []byte("proje dosyası"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("attachments", a.ID, a.Name)
	f.llm.queue(
		sseTools(
			llmCall{"call_1", "Read", toolInput(t, map[string]any{"path": rel})},
			llmCall{"call_2", "Read", toolInput(t, map[string]any{"path": filepath.Join(f.attachments.Dir(), a.ID, ".metadata.json")})},
			llmCall{"call_3", "Glob", toolInput(t, map[string]any{"pattern": "**/*"})},
			llmCall{"call_4", "Grep", toolInput(t, map[string]any{"pattern": "içeriği"})},
			llmCall{"call_5", "Read", toolInput(t, map[string]any{"path": "proje.txt"})},
		),
		sseText("tamam"))
	s := f.start(t, map[string]any{"workdir": f.attachmentsParent})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}
	results := map[string]string{}
	for _, m := range f.llm.request(t, 1).Messages {
		if m.Role == "tool" {
			results[m.ToolCallID] = m.text()
		}
	}
	for _, id := range []string{"call_1", "call_2"} {
		if !strings.Contains(results[id], "harness durum dizini") {
			t.Errorf("%s = %q, want refused", id, results[id])
		}
	}
	for id, out := range results {
		// A refusal quotes the path the model gave; a listing must not name
		// the store's files at all.
		listed := id != "call_1" && id != "call_2" && strings.Contains(out, a.ID)
		if strings.Contains(out, "9191") || listed || strings.Contains(out, "owner") {
			t.Errorf("%s reached the store: %q", id, out)
		}
	}
	if !strings.Contains(results["call_5"], "proje dosyası") || !strings.Contains(results["call_3"], "proje.txt") {
		t.Fatalf("the rest of the folder is not readable: %q / %q", results["call_5"], results["call_3"])
	}
}

func toolInput(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// (7, bridge) The gateway protects its attachment store (NewHandler wires
// it), and a bridge chat turn still reads what it is handed: the read-only
// root appendBridgeTextAttachments gives a text too large to embed reaches
// the bridge's Read through chatBridgeEngineRequest, while another chat's
// attachment, its metadata and the store root do not.
func TestBridgeChatTurnReadsOnlyItsOwnAttachment(t *testing.T) {
	f := newNativeChatFixture(t)
	large := f.uploadAttachment(t, "buyuk.txt", "text/plain", "kendi-3131"+strings.Repeat("l", int(maxEmbeddedTextFileBytes)), "")
	other := f.uploadAttachment(t, "baska.txt", "text/plain", "baska-4141", "")
	prompt, roots, err := appendBridgeTextAttachments("bak", []Attachment{large})
	realDir, _ := filepath.EvalSymlinks(filepath.Dir(large.Path))
	if err != nil || len(roots) != 1 || roots[0] != realDir || !strings.Contains(prompt, "isteme gömülemedi; Read ile oku: "+large.Path) {
		t.Fatalf("bridge input: %v %v", err, roots)
	}
	turn := &chatTurn{body: chatStreamRequest{}}
	req := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "chat-bridge", WorkDir: f.workDir}}, "brand:claude", "", roots, nil, 0)
	b, err := f.deps.Engine.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) tools.Result {
		input, _ := json.Marshal(map[string]any{"path": path})
		return b.Registry.Dispatch(context.Background(), tools.Call{ID: "toolu_1", Name: tools.ToolRead, Input: input})
	}
	if res := read(large.Path); res.IsError || !strings.Contains(res.Output, "kendi-3131") {
		t.Fatalf("Read of the turn's own attachment failed (error %v)", res.IsError)
	}
	for _, p := range []string{other.Path, filepath.Join(filepath.Dir(other.Path), ".metadata.json"), f.attachments.Dir()} {
		if res := read(p); !res.IsError || !strings.Contains(res.Output, "harness durum dizini") || strings.Contains(res.Output, "4141") {
			t.Errorf("Read %s = %q, want refused", p, res.Output)
		}
	}
}
