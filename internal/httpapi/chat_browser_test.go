package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/browser"
)

type fakeChatBrowser struct {
	did  []string
	err  error
	live browser.Live
}

func (f *fakeChatBrowser) Live(_ context.Context, chat string, picture bool) browser.Live {
	out := f.live
	if !picture {
		out.Image = nil
	}
	return out
}
func (f *fakeChatBrowser) Watch(_ context.Context, chat, after string) browser.Live {
	f.did = append(f.did, "watch "+after)
	out := f.live
	out.Mark = "2.a"
	return out
}
func (f *fakeChatBrowser) Take(_ context.Context, chat string) error {
	f.did = append(f.did, "take "+chat)
	return f.err
}
func (f *fakeChatBrowser) Release(_ context.Context, chat string) error {
	f.did = append(f.did, "release "+chat)
	return f.err
}
func (f *fakeChatBrowser) End(_ context.Context, chat string) error {
	f.did = append(f.did, "end "+chat)
	return f.err
}
func (f *fakeChatBrowser) Resize(_ context.Context, chat string, height int) error {
	f.did = append(f.did, fmt.Sprint("size ", height))
	return f.err
}
func (f *fakeChatBrowser) Act(_ context.Context, chat, turn string, in []browser.Input) error {
	f.did = append(f.did, "act "+turn+" "+in[0].Type+" "+in[0].Text)
	return f.err
}

func (f *fakeChatBrowser) Remember(_ context.Context, chat string) (string, error) {
	f.did = append(f.did, "remember "+chat)
	return "a.com", f.err
}

func TestChatBrowserRoute(t *testing.T) {
	const chat = "chat-0123456789abcdef0123456789abcdef"
	if !validChatPlanSession(chat) {
		t.Fatal("the test's session id is not a chat's")
	}
	b := &fakeChatBrowser{live: browser.Live{Open: true, Control: true, URL: "https://a.com/x", Title: "A", Image: []byte("jpg")}}
	ask := func(method, target, body string, device bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if device {
			req.Header.Set(deviceIDHeader, "0123456789abcdef0123456789abcdef")
		}
		rec := httptest.NewRecorder()
		serveChatBrowser(rec, req, nil, b)
		return rec
	}
	if r := ask("GET", "/v1/chat/browser?session_id="+chat, "", false); r.Code != 200 || strings.Contains(r.Body.String(), "image") || !strings.Contains(r.Body.String(), `"control":true`) {
		t.Fatal(r.Code, r.Body)
	}
	if r := ask("GET", "/v1/chat/browser?frame=1&session_id="+chat, "", false); !strings.Contains(r.Body.String(), `"image":"anBn"`) || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(r.Code, r.Body)
	}
	if r := ask("GET", "/v1/chat/browser?frame=1&after=1.a&session_id="+chat, "", false); !strings.Contains(r.Body.String(), `"mark":"2.a"`) || fmt.Sprint(b.did) != "[watch 1.a]" {
		t.Fatal(r.Code, r.Body, b.did)
	}
	b.did = nil
	for _, c := range []struct{ method, target, body string }{
		{"GET", "/v1/chat/browser?session_id=room-1", ""}, {"GET", "/v1/chat/browser", ""},
		{"POST", "/v1/chat/browser", `{"session_id":"` + chat + `","action":"approve"}`},
		{"POST", "/v1/chat/browser", `{"session_id":"x","action":"take"}`},
		{"POST", "/v1/chat/browser", `{"session_id":"` + chat + `","action":"take","x":1}`},
	} {
		if r := ask(c.method, c.target, c.body, false); r.Code != http.StatusBadRequest {
			t.Errorf("%v: %d %s", c, r.Code, r.Body)
		}
	}
	// A paired device neither looks nor acts.
	for _, method := range []string{"GET", "POST"} {
		if r := ask(method, "/v1/chat/browser?session_id="+chat, `{"session_id":"`+chat+`","action":"take"}`, true); r.Code == 200 {
			t.Fatal(method, r.Code)
		}
	}
	if len(b.did) != 0 {
		t.Fatal(b.did)
	}
	// A sub-agent's page is reached by its own session (H9.1f).
	if r := ask("GET", "/v1/chat/browser?session_id=rm-1.~brand-claude", "", false); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	for _, action := range []string{`"take"`, `"release"`, `"close"`, `"remember"`, `"size","height":1200`, `"input","turn":"t1","inputs":[{"type":"text","text":"gizli-parola"}]`} {
		r := ask("POST", "/v1/chat/browser", `{"session_id":"`+chat+`","action":`+action+`}`, false)
		if r.Code != 200 || strings.Contains(r.Body.String(), "gizli-parola") {
			t.Fatal(action, r.Code, r.Body)
		}
	}
	if got := strings.Join(b.did, ","); got != "take "+chat+",release "+chat+",end "+chat+",remember "+chat+",size 1200,act t1 text gizli-parola" {
		t.Fatal(got)
	}
	for err, code := range map[error]int{browser.ErrNoPage: 404, browser.ErrNotHuman: 409, browser.ErrNothing: 409, browser.ErrLoginsLocked: 409, browser.ErrInput: 400, context.DeadlineExceeded: 504} {
		b.err = err
		if r := ask("POST", "/v1/chat/browser", `{"session_id":"`+chat+`","action":"take"}`, false); r.Code != code {
			t.Errorf("%v: %d", err, r.Code)
		}
	}
}
