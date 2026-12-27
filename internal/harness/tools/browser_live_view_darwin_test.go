package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/browser"
)

const takePage = `<!doctype html><title>Giriş</title><body style="margin:0">
<style>input,button{position:absolute;left:0;width:200px;height:40px;box-sizing:border-box}</style>
<form action="/gir" method="post"><input name="ad" style="top:0"><input name="p" type="password" style="top:50px"><button style="top:100px">Gir</button></form>
<button style="top:150px" onclick="this.textContent=confirm('Emin misin?')?'evet':'hayır'">Sor</button>
<button style="top:200px" onclick="window.open('/yeni','_blank','noopener')">Pencere</button>
<button style="top:250px" onclick="setTimeout(()=>fetch('/log?yavas',{method:'POST'}),1)">Daha fazla göster</button>
<div style="height:4000px"></div><script>addEventListener('beforeunload',e=>{if(document.forms[0].ad.value==='a')e.preventDefault()})</script>`

// The person watches a chat's page and takes it over (H9.1c).
func TestBrowserLivePersonTakesOver(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	var mu sync.Mutex
	var log []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, takePage) })
	mux.HandleFunc("/yeni", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<title>Yeni</title>yeni sayfa") })
	mux.HandleFunc("/yavas", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		fmt.Fprint(w, "<title>Yavaş</title>geldi")
	})
	mux.HandleFunc("/gir", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		log = append(log, r.PostForm.Encode())
		mu.Unlock()
		fmt.Fprint(w, "<title>Hesabım</title>Hoş geldin "+r.PostForm.Get("ad"))
	})
	site := httptest.NewServer(mux)
	defer site.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	act := func(in ...browser.Input) {
		t.Helper()
		must(s.Act(ctx, "sohbet", s.Live(ctx, "sohbet", false).Turn, in))
	}
	until := func(what string, ok func(browser.Live) bool) browser.Live {
		t.Helper()
		var v browser.Live
		for range 60 {
			if v = s.Live(ctx, "sohbet", true); ok(v) {
				return v
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s: %+v", what, v.Dialog)
		return v
	}

	if v := s.Live(ctx, "sohbet", true); v.Open {
		t.Fatal("open before anything was")
	}
	if err := s.Take(ctx, "sohbet"); !errors.Is(err, browser.ErrNoPage) {
		t.Fatal(err)
	}
	r := newActRig(t, s)
	r.open(site.URL)
	v := until("watch", func(v browser.Live) bool { return v.Title == "Giriş" && len(v.Image) > 0 })
	w, h := 1280, 800
	if img, err := jpeg.DecodeConfig(bytes.NewReader(v.Image)); err != nil || img.Width != w || img.Height != h || v.Control || v.URL != site.URL+"/" {
		t.Fatal(err, img.Width, img.Height, v.Control, v.URL)
	}
	if err := s.Act(ctx, "sohbet", "", []browser.Input{{Type: "text", Text: "x"}}); !errors.Is(err, browser.ErrNotHuman) {
		t.Fatal("acted without taking over:", err)
	}

	// The window grows to the place it is watched in, and the bot's step works in it.
	must(s.Resize(ctx, "sohbet", 1300))
	v = until("tall", func(v browser.Live) bool { return v.Height == 1300 && len(v.Image) > 0 })
	if img, err := jpeg.DecodeConfig(bytes.NewReader(v.Image)); err != nil || img.Width != w || img.Height != 1300 {
		t.Fatal(err, img.Width, img.Height)
	}
	r.open(site.URL + "/yeni")
	r.open(site.URL)
	if v = s.Live(ctx, "sohbet", false); v.Height != 1300 {
		t.Fatal(v.Height)
	}
	must(s.Resize(ctx, "sohbet", 0))
	if v = s.Live(ctx, "sohbet", false); v.Height != h {
		t.Fatal(v.Height)
	}

	// Watching does not wait for a step of the bot; taking over does, and the
	// step it waited for is whole.
	done := make(chan Result, 1)
	go func() { done <- useBrowser(t, r.look, `{"action":"open","url":"`+site.URL+`/yavas"}`) }()
	until("busy", func(v browser.Live) bool { return v.Busy })
	must(s.Take(ctx, "sohbet"))
	select {
	case res := <-done:
		wantText(t, res, "geldi")
	case <-time.After(2 * time.Second):
		t.Fatal("the take-over came before the step's end")
	}
	for _, in := range []string{`{"action":"read"}`, `{"action":"open","url":"` + site.URL + `"}`, `{"action":"close"}`} {
		wantFail(t, useBrowser(t, r.look, in), ClassInvalidInput, "kontrolünü aldı")
	}
	wantFail(t, r.do(`{"action":"click","element":1}`), ClassInvalidInput, "kontrolünü aldı")

	// The person signs in: a click, text, Turkish letters, Tab, Backspace, Enter.
	act(browser.Input{Type: "open", URL: site.URL})
	until("own address", func(v browser.Live) bool { return v.Title == "Giriş" && v.Control })
	time.Sleep(300 * time.Millisecond)
	act(browser.Input{Type: "click", X: 50, Y: 20}, browser.Input{Type: "text", Text: "Işıl ğx"}, browser.Input{Type: "key", Key: "Backspace"},
		browser.Input{Type: "key", Key: "Tab"}, browser.Input{Type: "text", Text: "gizli-1"}, browser.Input{Type: "key", Key: "Enter"})
	until("signed in", func(v browser.Live) bool { return v.Title == "Hesabım" })
	mu.Lock()
	if len(log) != 1 || log[0] != "ad=I%C5%9F%C4%B1l+%C4%9F&p=gizli-1" {
		t.Fatal(log)
	}
	mu.Unlock()
	act(browser.Input{Type: "back"})
	until("back", func(v browser.Live) bool { return v.Title == "Giriş" })
	time.Sleep(300 * time.Millisecond)

	// A box is the person's to answer, and the picture's place is not waited for.
	act(browser.Input{Type: "click", X: 50, Y: 170})
	v = until("box", func(v browser.Live) bool { return v.Dialog != nil })
	if v.Dialog.Kind != "confirm" || v.Dialog.Message != "Emin misin?" {
		t.Fatal(v.Dialog)
	}
	act(browser.Input{Type: "click", X: 50, Y: 20})                        // nothing hears it
	act(browser.Input{Type: "dialog", Accept: true, Box: v.Dialog.ID + 1}) // not this one
	if s.Live(ctx, "sohbet", false).Dialog == nil {
		t.Fatal("another box's answer was taken")
	}
	act(browser.Input{Type: "dialog", Accept: true, Box: v.Dialog.ID})
	until("box gone", func(v browser.Live) bool { return v.Dialog == nil && len(v.Image) > 0 })
	before := s.Live(ctx, "sohbet", true).Image
	act(browser.Input{Type: "scroll", X: 50, Y: 50, DY: 900})
	until("scrolled", func(v browser.Live) bool { return len(v.Image) > 0 && !bytes.Equal(v.Image, before) })
	act(browser.Input{Type: "scroll", X: 50, Y: 50, DY: -900})
	time.Sleep(400 * time.Millisecond)

	// Given back with a box open: it is answered no, and the bot reads on.
	act(browser.Input{Type: "click", X: 50, Y: 170})
	until("second box", func(v browser.Live) bool { return v.Dialog != nil })
	old := s.Live(ctx, "sohbet", false).Turn
	must(s.Release(ctx, "sohbet"))
	if err := s.Release(ctx, "sohbet"); !errors.Is(err, browser.ErrNotHuman) {
		t.Fatal(err)
	}
	res := useBrowser(t, r.look, `{"action":"read"}`)
	wantText(t, res, "hayır")
	if strings.Contains(res.Output, "gizli-1") {
		t.Fatal(res.Output)
	}

	// What was done in the turn before does not land in this one.
	must(s.Take(ctx, "sohbet"))
	if err := s.Act(ctx, "sohbet", old, []browser.Input{{Type: "text", Text: "geç kalan"}}); !errors.Is(err, browser.ErrNotHuman) {
		t.Fatal(err)
	}
	// Leaving a page with something unsaved is the person's to answer.
	act(browser.Input{Type: "click", X: 50, Y: 20}, browser.Input{Type: "key", Key: "SelectAll"}, browser.Input{Type: "text", Text: "a"}, browser.Input{Type: "open", URL: site.URL + "/yeni"})
	v = until("leave", func(v browser.Live) bool { return v.Dialog != nil })
	if v.Dialog.Kind != "beforeunload" {
		t.Fatal(v.Dialog)
	}
	act(browser.Input{Type: "dialog", Box: v.Dialog.ID})
	time.Sleep(300 * time.Millisecond)
	if v = s.Live(ctx, "sohbet", true); v.Title != "Giriş" || v.Dialog != nil {
		t.Fatal(v.Title, v.Dialog)
	}
	// A window that does not talk to the page is shown in this one (the page asks before it is
	// left); then the person closes it.
	act(browser.Input{Type: "click", X: 50, Y: 220})
	for range 20 {
		v := s.Live(ctx, "sohbet", true)
		if v.Title == "Yeni" {
			break
		}
		if v.Dialog != nil {
			act(browser.Input{Type: "dialog", Accept: true, Box: v.Dialog.ID})
		}
		time.Sleep(100 * time.Millisecond)
		act(browser.Input{Type: "scroll", X: 1, Y: 1})
	}
	until("window", func(v browser.Live) bool { return v.Title == "Yeni" })
	must(s.End(ctx, "sohbet"))
	if s.Live(ctx, "sohbet", false).Open {
		t.Fatal("still open")
	}
	r.open(site.URL) // the bot may start over
}
