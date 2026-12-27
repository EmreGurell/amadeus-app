package httpapi

import (
	"encoding/base64"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/receipt"
)

// A provider that refuses a request with an image may quote the image back
// in its error (H3.6b review M2). None of it reaches anything the gateway
// shows or keeps: the stream, its replay, the receipt, the request log, the
// conversation file or the gateway log.

// captureGatewayLog sends the gateway log to a buffer (lockedBuffer) for the
// rest of the test.
func captureGatewayLog(t *testing.T) *lockedBuffer {
	t.Helper()
	out := &lockedBuffer{}
	log.SetOutput(out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return out
}

// carriesPiece reports any 24 characters of payload in text, line breaks and
// their escapes (also doubly escaped, as in a log of JSON) aside.
func carriesPiece(text, payload string) bool {
	const n = 24
	pieces := map[string]bool{}
	for i := 0; i+n <= len(payload); i++ {
		pieces[payload[i:i+n]] = true
	}
	plain := strings.NewReplacer(`\r`, "", `\n`, "", `\`, "", "\r", "", "\n", "").Replace(text)
	for i := 0; i+n <= len(plain); i++ {
		if pieces[plain[i:i+n]] {
			return true
		}
	}
	return false
}

func TestNativeChatProviderErrorEchoingTheImageKeepsItOut(t *testing.T) {
	sseError := func(body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", body)
		}
	}
	cases := map[string]struct {
		reply func(uri string) func(http.ResponseWriter)
		// then is queued after the reply: the retry of a transient one.
		then bool
	}{
		"400": {reply: func(uri string) func(http.ResponseWriter) {
			return llmStatus(http.StatusBadRequest, `{"error":{"message":"invalid image: `+uri+`"}}`)
		}},
		// A long body, cut at the adapter's read limit inside the image.
		"400 cut": {reply: func(uri string) func(http.ResponseWriter) {
			return llmStatus(http.StatusBadRequest, `{"error":{"message":"invalid image: `+uri+uri+uri+`"}}`)
		}},
		"429": {reply: func(uri string) func(http.ResponseWriter) {
			return llmStatus(http.StatusTooManyRequests, `{"error":{"message":"slow down, got `+uri+`"}}`)
		}, then: true},
		"in stream": {reply: func(uri string) func(http.ResponseWriter) {
			return sseError(`{"error":{"message":"bad content ` + uri + `","type":"invalid_request_error"}}`)
		}},
	}
	// The same, quoted back wrapped at 76 columns, with the data URI's head
	// and without it. In a body the break is the bytes themselves or their
	// JSON escape; in a stream, whose message is decoded, "\n" in the JSON is
	// a real break and "\\n" stays an escape.
	for name, sep := range map[string]struct{ body, stream string }{
		"real lf":      {"\n", `\n`},
		"real crlf":    {"\r\n", `\r\n`},
		"escaped lf":   {`\n`, `\\n`},
		"escaped crlf": {`\r\n`, `\\r\\n`},
	} {
		for head, strip := range map[string]bool{"uri": false, "bare": true} {
			quote := func(uri, sep string) string {
				if strip {
					_, uri, _ = strings.Cut(uri, ",")
				}
				var out strings.Builder
				for ; len(uri) > 76; uri = uri[76:] {
					out.WriteString(uri[:76] + sep)
				}
				return out.String() + uri
			}
			c := cases["400"]
			c.reply = func(uri string) func(http.ResponseWriter) {
				return llmStatus(http.StatusBadRequest, `{"error":{"message":"invalid image: `+quote(uri, sep.body)+`"}}`)
			}
			cases["400 "+head+" "+name] = c
			c.reply = func(uri string) func(http.ResponseWriter) {
				return sseError(`{"error":{"message":"bad content ` + quote(uri, sep.stream) + `","type":"invalid_request_error"}}`)
			}
			cases["in stream "+head+" "+name] = c
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gatewayLog := captureGatewayLog(t)
			f := newImageChat(t, imageModels)
			receiptDir := t.TempDir()
			f.deps.Engine.Receipts = receipt.NewWriter(receiptDir)
			// Large enough that its base64 passes every read limit (the
			// "cut" case), noisy so no run matches by chance.
			pic := noisyPNG(t, 40, 200, 200)
			a := f.uploadAttachment(t, "yansima.png", "image/png", string(pic), "")
			uri := dataURI("image/png", pic)
			f.llm.queue(tc.reply(uri))
			if tc.then {
				f.llm.queue(sseText("şimdi oldu"))
			}

			s := f.start(t, map[string]any{"attachments": []string{a.ID}, "model": "vendor/goren"})
			session := s.expect(t, "session")[0]
			rest := s.rest(t)
			if tc.then {
				if len(eventsOfTypeTurn(rest, "done")) != 1 {
					t.Fatalf("after the retry: %s", turnEventTypes(rest))
				}
				if !strings.Contains(gatewayLog.String(), "geçici sağlayıcı hatası") {
					t.Fatal("the retry was not logged; the test does not see the retry log")
				}
			} else if turnEventTypes(rest) != "error" {
				t.Fatalf("after session: %s", turnEventTypes(rest))
			}
			var stream strings.Builder
			for _, ev := range rest {
				stream.WriteString(ev.Message)
				stream.WriteString("\n")
			}
			if !tc.then && !strings.Contains(stream.String(), "görsel verisi çıkarıldı") {
				t.Fatalf("the error event does not say what was dropped: %s", stream.String())
			}
			replay := f.do(t, http.MethodGet, "/v1/chat/turns/"+s.turnID+"/events", "")
			store, _ := f.sessions.nativeConversations()
			for where, text := range map[string]string{
				"stream":            stream.String(),
				"replay":            replay.Body.String(),
				"receipt":           dirText(t, receiptDir),
				"request log":       dirText(t, f.logDir),
				"conversation file": dirText(t, store.Dir()),
				"gateway log":       gatewayLog.String(),
			} {
				assertNoBytes(t, where, text, pic)
				if carriesPiece(text, base64.StdEncoding.EncodeToString(pic)) || strings.Contains(text, uri[:64]) {
					t.Errorf("%s carries the image's base64", where)
				}
			}
			if saved := f.conversation(t, session.SessionID); len(saved) == 0 || len(saved[0].Media) != 1 {
				t.Fatalf("the conversation lost its image reference: %+v", saved)
			}
			if entries, _ := os.ReadDir(filepath.Join(receiptDir)); len(entries) == 0 {
				t.Fatal("no receipt written; the test does not see the receipt")
			}
		})
	}
}

// A tiny image's base64 is a few dozen characters, quoted here without the
// data URI's head, as a provider that is sent raw base64 would quote it (H3.6b
// review 4). openaicompat passes the whole body into the error.
func TestNativeChatProviderErrorEchoingATinyImageKeepsItOut(t *testing.T) {
	const b64 = "R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7"
	pic, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	gatewayLog := captureGatewayLog(t)
	f := newImageChat(t, imageModels)
	receiptDir := t.TempDir()
	f.deps.Engine.Receipts = receipt.NewWriter(receiptDir)
	a := f.uploadAttachment(t, "nokta.gif", "image/gif", string(pic), "")
	f.llm.queue(llmStatus(http.StatusBadRequest,
		`{"error":{"message":"invalid image"},"request":{"image":{"data":"`+b64+`"}}}`))

	s := f.start(t, map[string]any{"attachments": []string{a.ID}, "model": "vendor/goren"})
	s.expect(t, "session")
	rest := s.rest(t)
	if turnEventTypes(rest) != "error" {
		t.Fatalf("after session: %s", turnEventTypes(rest))
	}
	// What is echoed is what was sent.
	if users := providerUsers(t, f.llm.request(t, 0)); len(users) != 1 || len(users[0].images) != 1 || users[0].images[0] != "data:image/gif;base64,"+b64 {
		t.Fatalf("the provider got %+v", users)
	}
	var stream strings.Builder
	for _, ev := range rest {
		stream.WriteString(ev.Message)
		stream.WriteString("\n")
	}
	if !strings.Contains(stream.String(), "görsel verisi çıkarıldı") {
		t.Fatalf("the error event does not say what was dropped: %s", stream.String())
	}
	replay := f.do(t, http.MethodGet, "/v1/chat/turns/"+s.turnID+"/events", "")
	store, _ := f.sessions.nativeConversations()
	receipts := dirText(t, receiptDir)
	if receipts == "" {
		t.Fatal("no receipt written; the test does not see the receipt")
	}
	for where, text := range map[string]string{
		"stream":            stream.String(),
		"replay":            replay.Body.String(),
		"receipt":           receipts,
		"request log":       dirText(t, f.logDir),
		"conversation file": dirText(t, store.Dir()),
		"gateway log":       gatewayLog.String(),
	} {
		for i := 0; i+16 <= len(b64); i++ {
			if strings.Contains(text, b64[i:i+16]) {
				t.Errorf("%s carries the image's base64", where)
				break
			}
		}
	}
}
