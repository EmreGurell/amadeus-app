package httpapi

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/browser"
)

type fakeRules struct {
	did []string
	err error
}

func (f *fakeRules) Rules() (browser.Rules, error) {
	return browser.Rules{Blocked: []string{"a.com"}, Off: []string{}}, f.err
}
func (f *fakeRules) BlockSite(site string, on bool) error {
	f.did = append(f.did, fmt.Sprint("site ", site, " ", on))
	return f.err
}
func (f *fakeRules) AllowAgent(agent string, on bool) error {
	f.did = append(f.did, fmt.Sprint("agent ", agent, " ", on))
	return f.err
}

func TestBrowserRulesRoute(t *testing.T) {
	f := &fakeRules{}
	ask := func(method, body string, device bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/v1/browser/rules", strings.NewReader(body))
		if device {
			req.Header.Set(deviceIDHeader, "0123456789abcdef0123456789abcdef")
		}
		rec := httptest.NewRecorder()
		serveBrowserRules(rec, req, f)
		return rec
	}
	if r := ask("GET", "", false); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"blocked":["a.com"],"off_agents":[]}` {
		t.Fatal(r.Code, r.Body)
	}
	for _, body := range []string{`{}`, `{"site":"a.com"}`, `{"agent":"x"}`, `{"site":"a.com","allowed":true}`, `{"site":"a.com","blocked":true,"agent":"x","allowed":true}`, `{"blocked":true}`, `{"site":"a.com","blocked":true,"x":1}`} {
		if r := ask("PUT", body, false); r.Code != 400 {
			t.Errorf("%s: %d", body, r.Code)
		}
	}
	for _, method := range []string{"GET", "PUT"} {
		if r := ask(method, `{"site":"a.com","blocked":false}`, true); r.Code != 403 {
			t.Error("a phone:", method, r.Code)
		}
	}
	if len(f.did) != 0 {
		t.Fatal(f.did)
	}
	ask("PUT", `{"site":"a.com","blocked":true}`, false)
	ask("PUT", `{"agent":"hera","allowed":false}`, false)
	if got := strings.Join(f.did, ","); got != "site a.com true,agent hera false" {
		t.Fatal(got)
	}
	for err, code := range map[error]int{browser.ErrBadSite: 400, browser.ErrRulesFull: 409, browser.ErrRules: 409} {
		f.err = err
		if r := ask("PUT", `{"site":"a.com","blocked":true}`, false); r.Code != code {
			t.Errorf("%v: %d", err, r.Code)
		}
	}
}
