package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/browser"
)

type fakeLogins struct {
	offer browser.Offer
	link  string
	did   []string
}

func (f *fakeLogins) Bind(chat, agent string) { f.did = append(f.did, "bind "+agent) }
func (f *fakeLogins) Link(context.Context, string, int) (string, string, error) {
	return "https://posta.com/ayar", f.link, nil
}
func (f *fakeLogins) Offer(string, string) browser.Offer { return f.offer }
func (f *fakeLogins) Decline(_, site string)             { f.did = append(f.did, "decline "+site) }
func (f *fakeLogins) SignIn(_ context.Context, _, site string, asked bool) error {
	if asked {
		site += " asked"
	}
	f.did = append(f.did, "sign "+site)
	return nil
}
func (f *fakeLogins) Hold(string) func() { return func() {} }

func TestBrowserAsksBeforeALogin(t *testing.T) {
	yours := browser.Offer{Site: "posta.com", Ask: true}
	free := browser.Offer{Site: "posta.com"}
	in := browser.Offer{In: true}
	const read, out = `{"action":"open","url":"https://posta.com/gelen"}`, `{"action":"open","url":"https://posta.com/logout"}`
	for _, c := range []struct {
		name  string
		offer browser.Offer
		link  string
		input string
		say   string // yes, no, or nobody to ask
		cards int
		did   string
		open  bool
	}{
		{"no login", browser.Offer{}, "", out, "yes", 0, "", true},
		{"yes", yours, "", read, "yes", 1, "sign posta.com asked", true},
		{"no: without it", yours, "", read, "no", 1, "decline posta.com", true},
		{"nobody: without it", yours, "", read, "nobody", 0, "decline posta.com", true},
		{"not to be asked", free, "", read, "nobody", 0, "sign posta.com", true},
		{"in already", in, "", read, "no", 0, "", true},
		{"an address that does something", in, "", out, "no", 1, "", false},
		{"and nobody to ask", in, "", out, "nobody", 0, "", false},
		{"asking off does not free it", free, "", out, "no", 1, "sign posta.com", false},
		{"a link that says so", in, "Hesabı sil", `{"action":"open","link":3}`, "no", 1, "", false},
		{"a plain link", in, "Ayarlar", `{"action":"open","link":3}`, "no", 0, "", true},
	} {
		page, logins, cards := &fakeBrowser{}, &fakeLogins{offer: c.offer, link: c.link}, 0
		h := BrowserLoginHost{Backend: logins, Agent: "hera", Confirm: func(context.Context, Call, string) (bool, string) {
			cards++
			return c.say == "yes", "ret"
		}}
		if c.say == "nobody" {
			h.Confirm = nil
		}
		r := NewBrowser(page, "s").WithLogins(h).Execute(context.Background(), json.RawMessage(c.input))
		did := strings.TrimPrefix(strings.TrimPrefix(strings.Join(logins.did, ","), "bind hera"), ",")
		if cards != c.cards || did != c.did || (len(page.calls) == 1) != c.open || r.IsError == c.open {
			t.Errorf("%s: cards=%d did=%q opened=%v: %s", c.name, cards, did, page.calls, r.Output)
		}
	}
}
