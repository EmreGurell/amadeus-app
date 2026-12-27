package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/browser"
)

// Live (see liveBrowser): the person signs in once, and the bot they let use it
// is signed in in another chat, after another start of the browser.
func TestBrowserLiveLogins(t *testing.T) {
	first, home := liveBrowser(t, none, 0)
	first.Close()
	dir := filepath.Join(home, ".amadeus", "browser")
	key := func(bool) ([]byte, error) { return []byte(strings.Repeat("k", 32)), nil }
	open := func() *browser.Service {
		s := browser.New(browser.Config{Dir: dir, Cage: BrowserCagePolicy, BlockedIP: none, LoginKey: key})
		t.Cleanup(s.Close)
		return s
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(dir, browser.LoginFiles[0])) })
	turns := 0
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/gir":
			http.SetCookie(w, &http.Cookie{Name: "oturum", Value: "ada", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
			http.SetCookie(w, &http.Cookie{Name: "tur", Value: "0", Path: "/"})
			fmt.Fprint(w, `<!doctype html><h1>Girdin</h1><script>localStorage.setItem('jeton','abc')</script>`)
			return
		case "/logout":
			turns = -100
		}
		who := "yabancı"
		if c, err := r.Cookie("oturum"); err == nil {
			who = c.Value
			// Every visit gives a new one, as sites that turn their keys do.
			turns++
			http.SetCookie(w, &http.Cookie{Name: "tur", Value: fmt.Sprint(turns), Path: "/"})
		}
		old := "yok"
		if c, err := r.Cookie("tur"); err == nil {
			old = c.Value
		}
		fmt.Fprintf(w, `<!doctype html><title>Hesap</title><h1>Merhaba %s, tur %s</h1><p id="j"></p><a href="/hesap">Hesabım</a> <a href="/logout">Güle güle</a><script>j.textContent='jeton '+localStorage.getItem('jeton')</script>`, who, old)
	}))
	t.Cleanup(site.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	s := open()
	var cards []string
	say := true
	bot := func(s *browser.Service, chat, agent string) *Browser {
		return NewBrowser(s, chat).WithLogins(BrowserLoginHost{Backend: s, Agent: agent, Confirm: func(_ context.Context, _ Call, card string) (bool, string) {
			cards = append(cards, card)
			return say, "ret"
		}})
	}
	visit := func(b *Browser, path string) Result {
		t.Helper()
		cards = nil
		return b.Execute(ctx, json.RawMessage(`{"action":"open","url":"`+site.URL+path+`"}`))
	}
	hera := bot(s, "bir", "hera")
	wantText(t, visit(hera, "/hesap"), "Merhaba yabancı", "jeton null")
	if _, err := s.Remember(ctx, "bir"); err != nil && err != browser.ErrNothing {
		t.Fatal(err)
	}
	_ = s.ForgetLogin("")
	wantText(t, visit(hera, "/hesap"), "Merhaba yabancı") // the page is a new one
	// The person takes over and signs in; the button keeps it.
	if err := s.Take(ctx, "bir"); err != nil {
		t.Fatal(err)
	}
	if err := s.Act(ctx, "bir", s.Live(ctx, "bir", false).Turn, []browser.Input{{Type: "open", URL: site.URL + "/gir"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if got, err := s.Remember(ctx, "bir"); err != nil || got != "127.0.0.1" {
		t.Fatal(got, err)
	}
	if v := s.Live(ctx, "bir", true); !v.Saved || !v.SignedIn || v.Site != "127.0.0.1" {
		t.Fatalf("%+v", v)
	}
	if err := s.Release(ctx, "bir"); err != nil {
		t.Fatal(err)
	}
	wantText(t, visit(hera, "/hesap"), "Merhaba ada", "jeton abc")
	if len(cards) != 0 {
		t.Fatal(cards)
	}
	s.Close()

	// Another start, another chat.
	s = open()
	wantText(t, visit(bot(s, "iki", "zeus"), "/hesap"), "Merhaba yabancı", "jeton null")
	if len(cards) != 0 {
		t.Fatal("asked for a bot that may not:", cards)
	}
	hera = bot(s, "uc", "hera")
	say = false
	wantText(t, visit(hera, "/hesap"), "Merhaba yabancı")
	if len(cards) != 1 || !strings.Contains(cards[0], "senin kayıtlı girişinle") {
		t.Fatal(cards)
	}
	wantText(t, visit(hera, "/hesap"), "Merhaba yabancı")
	if len(cards) != 0 {
		t.Fatal("asked again after a no")
	}
	say = true
	hera = bot(s, "dort", "hera")
	r := visit(hera, "/hesap")
	wantText(t, r, "Merhaba ada", "tur 1", "jeton abc")
	if len(cards) != 1 {
		t.Fatal(cards)
	}
	wantText(t, visit(hera, "/hesap"), "Merhaba ada, tur 2")
	if len(cards) != 0 {
		t.Fatal(cards)
	}
	// Reading is free there, doing is not: by address and by link.
	say = false
	wantFail(t, visit(hera, "/logout"), ClassDenied, "onaylamadı")
	wantText(t, visit(hera, "/hesap"), "Merhaba ada")
	act := NewBrowserAct(BrowserActHost{Backend: s, Chat: "dort", Bind: func() { s.Bind("dort", "hera") }, Confirm: func(_ context.Context, _ Call, card string) (bool, string) {
		cards = append(cards, card)
		return false, "ret"
	}})
	wantFail(t, act.Execute(ctx, json.RawMessage(`{"action":"click","element":2}`)), ClassDenied, "onaylamadı")
	if len(cards) != 1 || !strings.Contains(cards[0], "hesabında") {
		t.Fatal(cards)
	}
	if turns < 0 {
		t.Fatal("logged out")
	}
	// What the site turned goes on in the next chat; not asked when switched off.
	last := turns
	say = true
	wantText(t, hera.Execute(ctx, json.RawMessage(`{"action":"close"}`)))
	time.Sleep(time.Second)
	no := false
	if err := s.SetLogin("127.0.0.1", &no, "", false); err != nil {
		t.Fatal(err)
	}
	wantText(t, visit(bot(s, "bes", "hera"), "/hesap"), fmt.Sprintf("Merhaba ada, tur %d", last))
	if len(cards) != 0 {
		t.Fatal(cards)
	}
	// Going back is not free where it does something.
	if err := s.Take(ctx, "bes"); err != nil {
		t.Fatal(err)
	}
	was := turns
	for _, path := range []string{"/logout", "/hesap"} {
		if err := s.Act(ctx, "bes", s.Live(ctx, "bes", false).Turn, []browser.Input{{Type: "open", URL: site.URL + path}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err := s.Release(ctx, "bes"); err != nil {
		t.Fatal(err)
	}
	if turns = was; true {
		wantFail(t, bot(s, "bes", "hera").Execute(ctx, json.RawMessage(`{"action":"back"}`)), ClassInvalidInput, "open")
	}
	if turns != was {
		t.Fatal("went back to it")
	}
	// Asking switched on: the page that did not have to is closed.
	yes := true
	if err := s.SetLogin("127.0.0.1", &yes, "", false); err != nil {
		t.Fatal(err)
	}
	wantText(t, visit(bot(s, "bes", "hera"), "/hesap"), "Merhaba ada")
	if len(cards) != 1 {
		t.Fatal(cards)
	}
	// Forgotten: the page goes, the next one is a stranger's.
	if err := s.ForgetLogin("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if s.Live(ctx, "bes", false).Open {
		t.Fatal("still open")
	}
	wantText(t, visit(bot(s, "bes", "hera"), "/hesap"), "Merhaba yabancı")
}
