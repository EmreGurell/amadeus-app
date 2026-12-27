package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/computer"
)

type fakeComputerRules struct {
	did []string
	err error
}

func (f *fakeComputerRules) Rules() (computer.Rules, error) {
	return computer.Rules{Apps: []computer.AppRule{{Bundle: "a", Name: "Notlar", Level: computer.View}}, Agents: []string{}}, f.err
}
func (f *fakeComputerRules) SetApp(_ context.Context, b string, l computer.Level) error {
	f.did = append(f.did, fmt.Sprintf("app %s %q", b, l))
	return f.err
}
func (f *fakeComputerRules) AllowAgent(a string, on bool) error {
	f.did = append(f.did, fmt.Sprint("agent ", a, " ", on))
	return f.err
}
func (f *fakeComputerRules) Installed(context.Context) ([]computer.App, error) {
	return []computer.App{{Bundle: "a", Name: "Notlar", Path: "/gizli"}}, nil
}

func TestComputerRulesRoute(t *testing.T) {
	f := &fakeComputerRules{}
	ask := func(method, path, body string, device bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if device {
			req.Header.Set(deviceIDHeader, "0123456789abcdef0123456789abcdef")
		}
		rec := httptest.NewRecorder()
		if strings.HasSuffix(path, "apps") {
			serveComputerApps(rec, req, f)
		} else {
			serveComputerRules(rec, req, f, func(context.Context) error { return errors.New("eksik") })
		}
		return rec
	}
	const rules, apps = "/v1/computer/rules", "/v1/computer/apps"
	if r := ask("GET", rules, "", false); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"apps":[{"bundle":"a","name":"Notlar","level":"view"}],"agents":[],"problem":"eksik"}` {
		t.Fatal(r.Code, r.Body)
	}
	if r := ask("GET", apps, "", false); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"apps":[{"bundle":"a","name":"Notlar"}]}` {
		t.Fatal(r.Code, r.Body)
	}
	for _, body := range []string{`{}`, `{"app":"a"}`, `{"agent":"x"}`, `{"app":"a","level":"all"}`, `{"app":"a","level":""}`, `{"app":"a","level":"view","agent":"x","allowed":true}`, `{"app":"a","allowed":true}`, `{"agent":" x","allowed":true}`} {
		if r := ask("PUT", rules, body, false); r.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, r.Code)
		}
	}
	for _, r := range []*httptest.ResponseRecorder{ask("GET", rules, "", true), ask("PUT", rules, `{"app":"a","level":"control"}`, true), ask("GET", apps, "", true)} {
		if r.Code != 403 {
			t.Error("a phone:", r.Code)
		}
	}
	if len(f.did) != 0 {
		t.Fatal(f.did)
	}
	ask("PUT", rules, `{"app":"a","level":"control"}`, false)
	ask("PUT", rules, `{"app":"a","level":"ask"}`, false)
	ask("PUT", rules, `{"agent":"hera","allowed":true}`, false)
	if got := strings.Join(f.did, ","); got != `app a "control",app a "",agent hera true` {
		t.Fatal(got)
	}
	for err, code := range map[error]int{computer.ErrNoApp: 404, computer.ErrClosedApp: 409, computer.ErrRulesFull: 409, computer.ErrRules: 409} {
		f.err = err
		if r := ask("PUT", rules, `{"app":"a","level":"view"}`, false); r.Code != code {
			t.Errorf("%v: %d", err, r.Code)
		}
	}
}
