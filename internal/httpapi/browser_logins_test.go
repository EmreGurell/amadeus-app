package httpapi

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/browser"
)

type fakeLogins struct {
	did []string
	err error
}

func (f *fakeLogins) Logins() ([]browser.Login, error) {
	return []browser.Login{{Site: "a.com", Ask: true, Agents: []string{"hera"}}}, f.err
}
func (f *fakeLogins) SetLogin(site string, ask *bool, agent string, allowed bool) error {
	line := "set " + site
	if ask != nil {
		line += fmt.Sprint(" ", *ask)
	}
	if agent != "" {
		line += fmt.Sprint(" ", agent, " ", allowed)
	}
	f.did = append(f.did, line)
	return f.err
}
func (f *fakeLogins) ForgetLogin(site string) error {
	f.did = append(f.did, "forget "+site)
	return f.err
}

func TestBrowserLoginsRoute(t *testing.T) {
	f := &fakeLogins{}
	ask := func(method, target, body string, device bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/v1/browser/logins"+target, strings.NewReader(body))
		if device {
			req.Header.Set(deviceIDHeader, "0123456789abcdef0123456789abcdef")
		}
		rec := httptest.NewRecorder()
		serveBrowserLogins(rec, req, f)
		return rec
	}
	if r := ask("GET", "", "", false); r.Code != 200 || !strings.Contains(r.Body.String(), `"site":"a.com","ask":true,"agents":["hera"]`) {
		t.Fatal(r.Code, r.Body)
	}
	for _, c := range [][3]string{{"PUT", "", `{}`}, {"PUT", "", `{"site":"a.com"}`}, {"PUT", "", `{"site":"a.com","agent":"hera"}`}, {"PUT", "", `{"site":"a.com","allowed":true}`}, {"PUT", "", `{"site":"a.com","ask":true,"items":{}}`},
		{"DELETE", "", ""}, {"DELETE", "?site=a.com&all=1", ""}, {"POST", "", ""}} {
		if r := ask(c[0], c[1], c[2], false); r.Code/100 != 4 {
			t.Errorf("%v: %d", c, r.Code)
		}
	}
	for _, c := range [][3]string{{"GET"}, {"PUT", "", `{"site":"a.com","ask":false}`}, {"DELETE", "?all=1", ""}} {
		if r := ask(c[0], c[1], c[2], true); r.Code != 403 {
			t.Errorf("a phone: %v: %d", c, r.Code)
		}
	}
	if len(f.did) != 0 {
		t.Fatal(f.did)
	}
	ask("PUT", "", `{"site":"a.com","ask":false}`, false)
	ask("PUT", "", `{"site":"a.com","agent":"hera","allowed":false}`, false)
	ask("DELETE", "?site=a.com", "", false)
	ask("DELETE", "?all=1", "", false)
	if got := strings.Join(f.did, ","); got != "set a.com false,set a.com hera false,forget a.com,forget " {
		t.Fatal(got)
	}
	for err, code := range map[error]int{browser.ErrNoLogin: 404, browser.ErrLoginsLocked: 409} {
		f.err = err
		if r := ask("PUT", "", `{"site":"a.com","ask":false}`, false); r.Code != code {
			t.Errorf("%v: %d", err, r.Code)
		}
	}
}
