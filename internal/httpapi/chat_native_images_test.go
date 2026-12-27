package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/requestlog"
)

// Images on a native main chat turn (H3.6b).

// imageModels is the fake provider's model list: one model that sees, the
// agents' own (vendor/m) that does not; any other is unknown.
const imageModels = `{"data":[{"id":"vendor/goren","input_modalities":["text","image"]},{"id":"vendor/m","input_modalities":["text"]}]}`

// imageChat is a native chat fixture with a media store, a request log on
// disk and the model list above.
type imageChat struct {
	*nativeChatFixture
	media   *mediastore.Store
	log     *requestlog.Store
	logDir  string
	journal *ChatJournal
}

func newImageChat(t *testing.T, models string) *imageChat {
	t.Helper()
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	f.llm.mu.Lock()
	f.llm.models = models
	f.llm.mu.Unlock()
	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Media = media
	logDir := t.TempDir()
	log, err := requestlog.Open(filepath.Join(logDir, "requests.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	f.deps.Engine.RequestLog = log
	return &imageChat{nativeChatFixture: f, media: media, log: log, logDir: logDir, journal: cj}
}

// noisyPNG is a w x h PNG of random pixels: its base64 has no runs a search
// could match by accident.
func noisyPNG(t *testing.T, seed int64, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	rand.New(rand.NewSource(seed)).Read(img.Pix)
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func smallJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 12))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pngHeaderOf is a PNG signature and an IHDR declaring w x h, nothing else:
// a decompression bomb's header.
func pngHeaderOf(w, h int) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8], ihdr[9] = 8, 6
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	_ = binary.Write(&b, binary.BigEndian, uint32(len(ihdr)))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.Bytes()
}

// needles are pieces of data's base64 that must not appear where only a
// reference belongs.
func needles(data []byte) []string {
	b64 := base64.StdEncoding.EncodeToString(data)
	return []string{b64[:32], b64[len(b64)/2 : len(b64)/2+32]}
}

func assertNoBytes(t *testing.T, where, text string, data []byte) {
	t.Helper()
	for _, n := range needles(data) {
		if strings.Contains(text, n) {
			t.Fatalf("%s carries the image bytes", where)
		}
	}
}

// dirText is every file under dir, concatenated.
func dirText(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			b.Write(data)
		}
		return nil
	})
	return b.String()
}

// userMessage is one user message as the provider got it: its text and its
// image data URIs (a string content is text only).
type providerUser struct {
	text   string
	images []string
}

func providerUsers(t *testing.T, req llmRequest) []providerUser {
	t.Helper()
	var out []providerUser
	for _, m := range req.Messages {
		if m.Role != "user" {
			continue
		}
		switch c := m.Content.(type) {
		case string:
			out = append(out, providerUser{text: c})
		case []any:
			var u providerUser
			for _, raw := range c {
				part, _ := raw.(map[string]any)
				switch part["type"] {
				case "text":
					u.text, _ = part["text"].(string)
				case "image_url":
					url, _ := part["image_url"].(map[string]any)
					s, _ := url["url"].(string)
					u.images = append(u.images, s)
				default:
					t.Fatalf("unexpected part %v", part)
				}
			}
			out = append(out, u)
		default:
			t.Fatalf("user content %T", m.Content)
		}
	}
	return out
}

func dataURI(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// (1, 2) An image and a text file in one message: the provider gets the text
// (the embedded file numbered by its place, as a bridge turn numbers it) and
// the image as an image_url part; the conversation, the request log and the
// journal keep a reference only, the journal the visible text and the ids;
// both files are marked sent; the next turn still sends the image.
func TestNativeChatImageReachesTheModelInTheUserMessage(t *testing.T) {
	f := newImageChat(t, imageModels)
	pic := noisyPNG(t, 3, 40, 30)
	img := f.uploadAttachment(t, "ekran.png", "image/png", string(pic), "")
	txt := f.uploadAttachment(t, "not.txt", "text/plain", "metin eki içeriği", "")
	f.llm.queue(sseText("gördüm"), sseText("hâlâ görüyorum"))

	s := f.start(t, map[string]any{"attachments": []string{img.ID, txt.ID}, "model": "vendor/goren", "conversation_id": "c1"})
	session := s.expect(t, "session")[0]
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}
	wantText, _, err := appendBridgeTextAttachments("selam", []Attachment{img, txt})
	if err != nil || !strings.Contains(wantText, "Ek 2: not.txt\nmetin eki içeriği") {
		t.Fatalf("bridge form %q %v", wantText, err)
	}
	first := providerUsers(t, f.llm.request(t, 0))
	if len(first) != 1 || first[0].text != wantText || len(first[0].images) != 1 || first[0].images[0] != dataURI("image/png", pic) {
		t.Fatalf("provider user message %+v", first)
	}

	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[0].Content != wantText || len(saved[0].Media) != 1 {
		t.Fatalf("saved %+v", saved)
	}
	ref := saved[0].Media[0]
	if ref.MIME != "image/png" || ref.Width != 40 || ref.Height != 30 || ref.Bytes != len(pic) || ref.Name != "ekran.png" {
		t.Fatalf("reference %+v", ref)
	}
	if data, err := f.media.ReadMedia(ref.SHA256); err != nil || !bytes.Equal(data, pic) {
		t.Fatalf("media store: %v", err)
	}
	store, _ := f.sessions.nativeConversations()
	assertNoBytes(t, "conversation file", dirText(t, store.Dir()), pic)
	assertNoBytes(t, "request log", dirText(t, f.logDir), pic)
	if !f.attachmentSent(t, img.ID) || !f.attachmentSent(t, txt.ID) {
		t.Fatal("the turn's files are not marked sent")
	}
	logged, err := f.log.Reconstruct(t.Context(), session.SessionID, 1)
	if err != nil || len(logged.Messages) == 0 || len(logged.Messages[0].Media) != 1 || logged.Messages[0].Media[0].SHA256 != ref.SHA256 {
		t.Fatalf("request log reference: %v %+v", err, logged.Messages)
	}

	flushJournal(t, f.journal)
	items := f.do(t, http.MethodGet, "/v1/chat/conversations/c1/items", "")
	journal := items.Body.String()
	if items.Code != http.StatusOK || !strings.Contains(journal, `"selam"`) || !strings.Contains(journal, img.ID) || !strings.Contains(journal, txt.ID) {
		t.Fatalf("journal: %d %s", items.Code, journal)
	}
	if strings.Contains(journal, "metin eki içeriği") {
		t.Fatalf("journal carries the embedded text: %s", journal)
	}
	assertNoBytes(t, "journal", journal, pic)

	next := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "sonra?", "model": "vendor/goren"})
	next.expect(t, "session")
	next.rest(t)
	second := providerUsers(t, f.llm.request(t, 1))
	if len(second) != 2 || len(second[0].images) != 1 || second[0].images[0] != dataURI("image/png", pic) || second[1].text != "sonra?" {
		t.Fatalf("second request %+v", second)
	}
}

// (3) A model that does not see, and one whose support is unknown: 400
// before anything runs, worded, nothing left behind on a new chat or a
// resumed one, the image not marked sent. (10) A PDF is still refused.
func TestNativeChatImageRefusedForAModelThatDoesNotSee(t *testing.T) {
	f := newImageChat(t, imageModels)
	cli, sessionID := f.firstTurn(t)
	recordBefore := recordFile(t, f.nativeChatFixture, cli)
	pic := noisyPNG(t, 4, 20, 20)
	img := f.uploadAttachment(t, "resim.png", "image/png", string(pic), "")
	pdf := f.uploadAttachment(t, "belge.pdf", "application/pdf", "%PDF-1.4\n%%EOF\n", "")

	before := f.trace(t)
	for name, tc := range map[string]struct {
		extra map[string]any
		want  string
	}{
		"does not see": {map[string]any{"attachments": []string{img.ID}}, "Bu model görsel kabul etmiyor"},
		"unknown":      {map[string]any{"attachments": []string{img.ID}, "model": "vendor/bilinmez"}, "Bu modelin görsel desteği bilinmiyor"},
		"pdf":          {map[string]any{"attachments": []string{pdf.ID}, "model": "vendor/goren"}, "poppler gerekli"},
	} {
		for _, resumed := range []bool{false, true} {
			extra := map[string]any{"prompt": "bak"}
			for k, v := range tc.extra {
				extra[k] = v
			}
			if resumed {
				extra["cli_session_id"] = cli
			} else {
				extra["workdir"] = nil
			}
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("%s (resumed %v): %d %s", name, resumed, rec.Code, rec.Body.String())
			}
			assertNoBytes(t, name+" answer", rec.Body.String(), pic)
		}
	}
	if got := f.trace(t); got != before {
		t.Fatalf("refused turns left a trace: %+v, before %+v", got, before)
	}
	if got := recordFile(t, f.nativeChatFixture, cli); got != recordBefore {
		t.Fatalf("record %s, before %s", got, recordBefore)
	}
	if saved := f.conversation(t, sessionID); len(saved) != 2 {
		t.Fatalf("conversation %+v", saved)
	}
	if f.attachmentSent(t, img.ID) || f.attachmentSent(t, pdf.ID) {
		t.Fatal("a refused turn marked a file sent")
	}
	if !f.deps.startSession(sessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(sessionID)
}

// (4) An image that cannot be prepared: 400 before anything runs, worded
// without its bytes. The type is read from the content: a declared type that
// disagrees is refused at upload, SVG bytes in an image's place are refused
// here, and a file whose bytes are another supported type goes as that type.
func TestNativeChatBadImages(t *testing.T) {
	f := newImageChat(t, imageModels)
	mismatched := noisyPNG(t, 5, 8, 8)
	if _, err := f.attachments.upload("yanlis.png", "image/jpeg", bytes.NewReader(mismatched), int64(len(mismatched)), ""); err == nil {
		t.Fatal("a declared type that disagrees with the content was stored")
	}
	corrupt := f.uploadAttachment(t, "bozuk.png", "image/png", "\x89PNG\r\n\x1a\nfixture-gizli", "")
	bomb := f.uploadAttachment(t, "bomba.png", "image/png", string(pngHeaderOf(20000, 20000)), "")
	svg := f.uploadAttachment(t, "cizim.png", "image/png", string(noisyPNG(t, 6, 8, 8)), "")
	swapped := f.uploadAttachment(t, "foto.png", "image/png", string(noisyPNG(t, 7, 8, 8)), "")
	// Bytes changed in the store after the upload checked them.
	if err := os.WriteFile(svg.Path, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>gizli</script></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	photo := smallJPEG(t)
	if err := os.WriteFile(swapped.Path, photo, 0o600); err != nil {
		t.Fatal(err)
	}

	before := f.trace(t)
	for name, tc := range map[string]struct {
		ids  []string
		want string
	}{
		"corrupt":     {[]string{corrupt.ID}, "Görsel eki kullanılamıyor: bozuk ya da çözülemeyen PNG görseli"},
		"pixel limit": {[]string{bomb.ID}, "en çok 25 megapiksel"},
		"svg":         {[]string{svg.ID}, "desteklenen bir görsel değil"},
		"second":      {[]string{swapped.ID, corrupt.ID}, "Görsel eki 2 kullanılamıyor"},
	} {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": tc.ids, "model": "vendor/goren"}))
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if strings.Contains(body, "gizli") || strings.Contains(body, f.attachments.Dir()) || strings.Contains(body, "sips") {
			t.Errorf("%s: the answer carries content, a path or a command: %s", name, body)
		}
	}
	if got := f.trace(t); got != before {
		t.Fatalf("refused turns left a trace: %+v, before %+v", got, before)
	}

	f.llm.queue(sseText("fotoğraf"))
	s := f.start(t, map[string]any{"attachments": []string{swapped.ID}, "model": "vendor/goren"})
	s.expect(t, "session")
	s.rest(t)
	if got := providerUsers(t, f.llm.request(t, 0)); len(got) != 1 || len(got[0].images) != 1 || got[0].images[0] != dataURI("image/jpeg", photo) {
		t.Fatalf("swapped bytes sent as %+v", got)
	}
}

// (5) A paired device: another device's image and a missing one answer
// alike, and no provider request is made; its own image works.
func TestNativeChatDeviceImages(t *testing.T) {
	f := newImageChat(t, imageModels)
	mine := f.uploadAttachment(t, "benim.png", "image/png", string(noisyPNG(t, 8, 10, 10)), "dev-a")
	other := f.uploadAttachment(t, "onun.png", "image/png", string(noisyPNG(t, 9, 10, 10)), "dev-b")
	var answers []string
	for _, id := range []string{other.ID, strings.Repeat("m", 32)} {
		rec := f.doAs(t, "dev-a", http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{id}, "model": "vendor/goren"}))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body.String())
		}
		answers = append(answers, rec.Body.String())
	}
	if answers[0] != answers[1] || strings.Contains(answers[0], other.ID) || f.llm.count() != 0 || f.attachmentSent(t, other.ID) {
		t.Fatalf("answers %q, requests %d", answers, f.llm.count())
	}
	f.llm.queue(sseText("tamam"))
	rec := f.doAs(t, "dev-a", http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{mine.ID}, "model": "vendor/goren"}))
	if rec.Code != http.StatusOK || len(eventsOfTypeTurn(decodeTurnEvents(t, rec.Body.String()), "done")) != 1 {
		t.Fatalf("own image: %d %s", rec.Code, rec.Body.String())
	}
	if got := providerUsers(t, f.llm.request(t, 0)); len(got) != 1 || len(got[0].images) != 1 {
		t.Fatalf("own image request %+v", got)
	}
}

// (6) A turn that fails, and one stopped before it ran: the saved user
// message carries the image reference, the image is marked sent, and the
// next turn sends it.
func TestNativeChatImageOnAFailedOrStoppedTurn(t *testing.T) {
	check := func(t *testing.T, f *imageChat, sessionID, cli string, pic []byte, note string) {
		t.Helper()
		saved := f.conversation(t, sessionID)
		if len(saved) != 2 || saved[0].Content != "selam" || len(saved[0].Media) != 1 || saved[1].Content != note {
			t.Fatalf("saved %+v", saved)
		}
		next := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "tekrar", "model": "vendor/goren"})
		next.expect(t, "session")
		if rest := next.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
			t.Fatalf("resume %s", turnEventTypes(rest))
		}
		req := f.llm.request(t, f.llm.count()-1)
		if got := providerUsers(t, req); len(got) != 2 || len(got[0].images) != 1 || got[0].images[0] != dataURI("image/png", pic) || got[1].text != "tekrar" {
			t.Fatalf("resumed request %+v", got)
		}
		assertValidHistory(t, req)
	}
	t.Run("provider error", func(t *testing.T) {
		f := newImageChat(t, imageModels)
		pic := noisyPNG(t, 10, 12, 12)
		a := f.uploadAttachment(t, "hata.png", "image/png", string(pic), "")
		f.llm.queue(llmStatus(http.StatusBadRequest, `{"error":{"message":"olmadı"}}`), sseText("şimdi oldu"))
		s := f.start(t, map[string]any{"attachments": []string{a.ID}, "model": "vendor/goren"})
		session := s.expect(t, "session")[0]
		if rest := s.rest(t); turnEventTypes(rest) != "error" {
			t.Fatalf("after session: %s", turnEventTypes(rest))
		}
		if !f.attachmentSent(t, a.ID) {
			t.Fatal("the image of a turn that ran is not marked sent")
		}
		check(t, f, session.SessionID, session.CLISessionID, pic, harness.InterruptedByErrorNote)
	})
	t.Run("stopped before it ran", func(t *testing.T) {
		f := newImageChat(t, imageModels)
		pic := noisyPNG(t, 11, 12, 12)
		a := f.uploadAttachment(t, "dur.png", "image/png", string(pic), "")
		var stops atomic.Int32
		f.sessions.beforeNativeRun = func(turnID string) {
			if stops.Add(1) == 1 {
				f.cancelTurn(t, turnID)
			}
		}
		f.llm.queue(sseText("şimdi oldu"))
		s := f.start(t, map[string]any{"attachments": []string{a.ID}, "model": "vendor/goren"})
		session := s.expect(t, "session")[0]
		s.rest(t)
		if f.llm.count() != 0 {
			t.Fatalf("a stopped turn reached the provider: %d", f.llm.count())
		}
		if !f.attachmentSent(t, a.ID) {
			t.Fatal("the image of a turn that started is not marked sent")
		}
		check(t, f, session.SessionID, session.CLISessionID, pic, harness.InterruptedByUserNote)
	})
}

// (7) The chat goes on with a model that does not see: the earlier image is
// a placeholder line in its user message, the turn runs.
func TestNativeChatImageAfterTheModelChanged(t *testing.T) {
	f := newImageChat(t, imageModels)
	pic := noisyPNG(t, 12, 40, 30)
	a := f.uploadAttachment(t, "ekran.png", "image/png", string(pic), "")
	f.llm.queue(sseText("gördüm"), sseText("devam"))
	s := f.start(t, map[string]any{"attachments": []string{a.ID}, "model": "vendor/goren"})
	session := s.expect(t, "session")[0]
	s.rest(t)

	next := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ya şimdi?", "model": "vendor/m"})
	next.expect(t, "session")
	if rest := next.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn after the change %s", turnEventTypes(rest))
	}
	got := providerUsers(t, f.llm.request(t, 1))
	if len(got) != 2 || len(got[0].images) != 0 ||
		got[0].text != "selam\n[görsel bu modele verilmedi, model görsel girdiyi desteklemiyor: ekran.png 40x30]" {
		t.Fatalf("request after the change %+v", got)
	}
	assertNoBytes(t, "request after the change", strings.Join([]string{got[0].text, got[1].text}, ""), pic)
}

// K5 acceptance 4: an openai-compat account whose endpoint is an Ollama
// server (Ollama's /v1/models states no modalities) knows image input from
// /api/show: a model with "vision" gets the image in its request, one without
// it is refused as not seeing, one whose /api/show fails as unknown.
func TestNativeChatImageOnAnOllamaEndpoint(t *testing.T) {
	f := newImageChat(t, `{"object":"list","data":[{"id":"qwen3-vl","object":"model","owned_by":"library"},{"id":"qwen3","object":"model","owned_by":"library"}]}`)
	f.llm.mu.Lock()
	f.llm.ollamaCaps = map[string][]string{"qwen3-vl": {"completion", "vision", "tools"}, "qwen3": {"completion", "tools"}}
	f.llm.mu.Unlock()
	pic := noisyPNG(t, 21, 24, 18)
	img := f.uploadAttachment(t, "ekran.png", "image/png", string(pic), "")
	f.llm.queue(sseText("gördüm"))
	s := f.start(t, map[string]any{"attachments": []string{img.ID}, "model": "qwen3-vl", "conversation_id": "ol1"})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}
	users := providerUsers(t, f.llm.request(t, 0))
	if len(users) != 1 || len(users[0].images) != 1 || users[0].images[0] != dataURI("image/png", pic) {
		t.Fatalf("provider user message %+v", users)
	}

	other := f.uploadAttachment(t, "ikinci.png", "image/png", string(noisyPNG(t, 22, 20, 20)), "")
	for model, want := range map[string]string{"qwen3": "Bu model görsel kabul etmiyor", "bozuk": "Bu modelin görsel desteği bilinmiyor"} {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"prompt": "bak", "attachments": []string{other.ID}, "model": model, "workdir": nil}))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", model, rec.Code, rec.Body.String())
		}
	}
	if n := f.llm.count(); n != 1 {
		t.Fatalf("provider got %d chat requests", n)
	}
}

// (8) The capabilities of a native agent follow the model the client names
// (else the agent's), from the provider's cached list: a model that sees,
// one that does not, one the list does not name, and a list that cannot be
// read; never an error. The list is fetched once.
func TestNativeChatImageCapabilities(t *testing.T) {
	get := func(t *testing.T, f *imageChat, query string) chatAttachmentCapabilities {
		t.Helper()
		rec := f.do(t, http.MethodGet, "/v1/chat/attachment-capabilities?agent_id=kirke"+query, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body.String())
		}
		var got chatAttachmentCapabilities
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	f := newImageChat(t, imageModels)
	for query, want := range map[string]chatAttachmentCapabilities{
		"&model=vendor/goren":    {Brand: "openai-compat", Model: "vendor/goren", Image: true, Text: true, Reason: nativeChatAttachmentReason("", false, true)},
		"":                       {Brand: "openai-compat", Model: "vendor/m", Text: true, Reason: nativeChatAttachmentReason(nativeImageNoNote, false, true)},
		"&model=vendor/m":        {Brand: "openai-compat", Model: "vendor/m", Text: true, Reason: nativeChatAttachmentReason(nativeImageNoNote, false, true)},
		"&model=vendor/bilinmez": {Brand: "openai-compat", Model: "vendor/bilinmez", Text: true, Reason: nativeChatAttachmentReason(nativeImageUnknownNote, false, true)},
	} {
		if got := get(t, f, query); got != want {
			t.Errorf("%q: %+v, want %+v", query, got, want)
		}
	}
	f.llm.mu.Lock()
	lists := f.llm.modelLists
	f.llm.mu.Unlock()
	if lists != 1 {
		t.Fatalf("the model list was fetched %d times", lists)
	}

	unreachable := newImageChat(t, "")
	if got := get(t, unreachable, "&model=vendor/goren"); got.Image || !got.Text || got.Reason != nativeChatAttachmentReason(nativeImageListUnreadableNote, false, true) {
		t.Fatalf("unreadable list: %+v", got)
	}
	if rec := f.do(t, http.MethodGet, "/v1/chat/attachment-capabilities?agent_id=kirke&brand=claude", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched brand: %d %s", rec.Code, rec.Body.String())
	}
}
