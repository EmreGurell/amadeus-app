package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amadeus/internal/browser"
)

// Live (see liveBrowser): "sign in with ..." in a window that tells the page
// and closes itself (H9.1d-3).
func TestBrowserLiveSignInWindow(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	who := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method == "POST" {
			_ = r.ParseForm()
			fmt.Fprintf(w, `<title>Tamam</title><script>opener.postMessage(%q,'*');close()</script>`, "kim:"+r.PostForm.Get("ad"))
			return
		}
		fmt.Fprint(w, `<title>Kimlik</title><body style="margin:0"><style>input,button{position:absolute;left:0;width:200px;height:40px}</style>
<form method="post"><input name="ad" style="top:0"></form><button style="top:100px" onclick="this.textContent=confirm('Kimlik verilsin mi?')">Sor</button>`)
	}))
	t.Cleanup(who.Close)
	other := "http://localhost" + who.URL[strings.LastIndex(who.URL, ":"):] // another site than the page's
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<title>Site</title><body style="margin:0"><style>input,button{position:absolute;left:0;width:200px;height:40px}</style>
<button style="top:0" onclick="window.open('%[1]s','gir','width=500,height=600')">Kimlikle gir</button>
<button style="top:50px" onclick="const w=window.open('','gir2','width=500,height=600');setTimeout(()=>{w.location='%[1]s'},300)">Sonra yüklenen</button>
<input id="ad" style="top:100px"><p id="kim" style="margin-top:200px">kimse</p>
<script>addEventListener('message',e=>{kim.textContent=e.data;document.title='Site '+e.data})</script>`, other)
	}))
	t.Cleanup(site.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	act := func(in ...browser.Input) {
		t.Helper()
		if err := s.Act(ctx, "sohbet", s.Live(ctx, "sohbet", false).Turn, in); err != nil {
			t.Fatal(err)
		}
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
		t.Fatalf("%s: title=%q url=%q window=%v box=%v", what, v.Title, v.URL, v.Window, v.Dialog)
		return v
	}
	click := func(y float64) browser.Input { return browser.Input{Type: "click", X: 50, Y: y} }
	r := newActRig(t, s)
	r.open(site.URL)

	// The bot gets no window.
	res := r.do(`{"action":"click","element":1}`)
	_ = res
	time.Sleep(500 * time.Millisecond)
	if v := s.Live(ctx, "sohbet", true); v.Window || !strings.HasPrefix(v.Title, "Site") {
		t.Fatal("a window for the bot:", v.Title)
	}

	if err := s.Take(ctx, "sohbet"); err != nil {
		t.Fatal(err)
	}
	for i, y := range []float64{20, 70} {
		name := fmt.Sprint("ada", i)
		page := s.Live(ctx, "sohbet", false).Turn
		act(click(y))
		v := until("window", func(v browser.Live) bool { return v.Window && v.Title == "Kimlik" && len(v.Image) > 0 })
		if v.URL != other+"/" || v.Turn == page || v.Site != "" {
			t.Fatalf("%q %v %q", v.URL, v.Turn == page, v.Site)
		}
		// What was meant for the page does not land in the window.
		if err := s.Act(ctx, "sohbet", page, []browser.Input{click(20), {Type: "text", Text: "yanlış"}}); err != nil {
			t.Fatal(err)
		}
		// A box of the window is the person's too.
		act(click(120))
		v = until("box", func(v browser.Live) bool { return v.Dialog != nil })
		act(browser.Input{Type: "dialog", Accept: true, Box: v.Dialog.ID})
		until("box gone", func(v browser.Live) bool { return v.Dialog == nil && len(v.Image) > 0 })
		// It closes itself; what comes after in the same batch is not the page's.
		turn := s.Live(ctx, "sohbet", false).Turn
		act(click(20), browser.Input{Type: "text", Text: name}, browser.Input{Type: "key", Key: "Enter"})
		until("signed in", func(v browser.Live) bool { return !v.Window && v.Title == "Site kim:"+name })
		if err := s.Act(ctx, "sohbet", turn, []browser.Input{click(120), {Type: "text", Text: "geç"}}); err != nil {
			t.Fatal(err)
		}
	}
	// Closed by the person, and by giving back.
	act(click(20))
	until("third", func(v browser.Live) bool { return v.Window && v.Title == "Kimlik" })
	act(browser.Input{Type: "close"})
	until("closed", func(v browser.Live) bool { return !v.Window && strings.HasPrefix(v.Title, "Site") })
	act(click(20))
	until("fourth", func(v browser.Live) bool { return v.Window && v.Title == "Kimlik" })
	if err := s.Release(ctx, "sohbet"); err != nil {
		t.Fatal(err)
	}
	out := useBrowser(t, r.look, `{"action":"read"}`)
	wantText(t, out, "kim:emre1")
	if strings.Contains(out.Output, "geç") || strings.Contains(out.Output, "yanlış") || s.Live(ctx, "sohbet", false).Window {
		t.Fatal(out.Output)
	}
}
