package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/computer"
)

type fakeChatComputer struct {
	did []string
	err error
}

func (f *fakeChatComputer) Live(string) computer.Live {
	return computer.Live{Open: true, Control: true, App: "Notlar", Window: "Liste", Doing: computer.Press, Name: "Kaydet"}
}
func (f *fakeChatComputer) Take(_ context.Context, c string) error    { return f.add("take", c) }
func (f *fakeChatComputer) Release(_ context.Context, c string) error { return f.add("release", c) }
func (f *fakeChatComputer) End(_ context.Context, c string) error     { return f.add("end", c) }
func (f *fakeChatComputer) Show(_ context.Context, c string) error    { return f.add("show", c) }
func (f *fakeChatComputer) add(what, chat string) error {
	f.did = append(f.did, what+" "+chat)
	return f.err
}

func TestChatComputerRoute(t *testing.T) {
	const chat = "chat-0123456789abcdef0123456789abcdef"
	f := &fakeChatComputer{}
	ask := func(method, query, body string, device bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/v1/chat/computer"+query, strings.NewReader(body))
		if device {
			req.Header.Set(deviceIDHeader, "0123456789abcdef0123456789abcdef")
		}
		rec := httptest.NewRecorder()
		serveChatComputer(rec, req, nil, f)
		return rec
	}
	if r := ask("GET", "?session_id="+chat, "", false); r.Code != 200 || !strings.Contains(r.Body.String(), `"control":true`) || !strings.Contains(r.Body.String(), `"name":"Kaydet"`) || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(r.Code, r.Body)
	}
	for _, c := range [][3]string{{"GET", "", ""}, {"GET", "?session_id=room-1", ""}, {"POST", "", `{"session_id":"x","action":"take"}`},
		{"POST", "", `{"session_id":"` + chat + `","action":"approve"}`}, {"POST", "", `{"session_id":"` + chat + `","action":"take","x":1}`}} {
		if r := ask(c[0], c[1], c[2], false); r.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", c, r.Code)
		}
	}
	// A sub-agent is reached by its own session (H9.1j).
	if r := ask("GET", "?session_id=rm-1.~brand-claude", "", false); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	// A paired device neither looks nor acts.
	for _, method := range []string{"GET", "POST"} {
		if r := ask(method, "?session_id="+chat, `{"session_id":"`+chat+`","action":"take"}`, true); r.Code == 200 {
			t.Fatal(method, r.Code)
		}
	}
	if len(f.did) != 0 {
		t.Fatal(f.did)
	}
	for _, action := range []string{"take", "release", "end", "show"} {
		if r := ask("POST", "", `{"session_id":"`+chat+`","action":"`+action+`"}`, false); r.Code != 200 || f.did[len(f.did)-1] != action+" "+chat {
			t.Fatal(action, r.Code, f.did)
		}
	}
	for err, code := range map[error]int{computer.ErrNothingYet: 404, computer.ErrNotRunning: 409, computer.ErrHeld: 409, context.DeadlineExceeded: 504} {
		f.err = err
		if r := ask("POST", "", `{"session_id":"`+chat+`","action":"take"}`, false); r.Code != code {
			t.Errorf("%v: %d", err, r.Code)
		}
	}
}
