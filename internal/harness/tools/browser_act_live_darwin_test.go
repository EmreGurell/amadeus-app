package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/browser"
)

type actSite struct {
	mu   sync.Mutex
	log  []string
	site *httptest.Server
}

func (a *actSite) did() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := strings.Join(a.log, "\n")
	a.log = nil
	return out
}

const actPage = `<h1>Mağaza</h1>
<div id="toplu"></div>
<button onclick="toplu.textContent='Menü açıldı'" aria-expanded="false">Seçenekler</button>
<details><summary>Kargo bilgisi</summary><p>Üç günde gelir</p></details>
<button onclick="fetch('/log?daha',{method:'POST'});setTimeout(()=>{ek.textContent='Yeni gelen satır'},200)">Daha fazla göster</button><p id="ek"></p>
<form action="/ara" method="get" role="search"><input name="q" aria-label="Ara"><button>Bul</button></form>
<form action="/gonder" method="post" target="_blank">
 <input type="hidden" name="gizli" value="1">
 <label>Ad <input name="ad"></label> <label>Not <textarea name="not"></textarea></label>
 <label>Şehir <select name="sehir"><option>Ankara</option><option value="ist">İstanbul</option></select></label>
 <label>Gün <input type="date" name="gun"></label> <label><input type="checkbox" name="ok"> Kabul</label>
 <label>Parola <input type="password" name="p"></label> <label>Kart <input autocomplete="cc-number" name="k"></label>
 <button>Gönder</button></form>
<ul><li>Kırmızı kazak, 300 lira <button onclick="if(confirm('Kazak silinsin mi?'))fetch('/log?sil',{method:'POST'}).then(()=>{toplu.textContent='Silindi'})">Sil</button></li></ul>
<button onclick="fetch('/log?pencere',{method:'POST'});window.open('/iki')">Pencere</button>
<a href="/iki" onclick="event.preventDefault();fetch('/log?tuzak',{method:'POST'})">Ayrıntı</a> <a href="#" onclick="fetch('/log?kare',{method:'POST'});return false">Beğen</a>
<a href="/dosya" download>İndir</a> <a href="mailto:a@b.c">Yaz</a> <button disabled>Kapalı</button>
<label>Mesaj <input id="mesaj" onkeydown="if(event.key==='Enter')fetch('/log?mesaj='+encodeURIComponent(this.value),{method:'POST'})"></label>
<div contenteditable="true" aria-label="Yorum" role="textbox">eski yorum</div>
<div style="position:relative;height:40px"><button id="alt" onclick="fetch('/log?alt',{method:'POST'})">Altta</button><div style="position:absolute;inset:0;background:#fff" onclick="fetch('/log?ortu',{method:'POST'})"></div></div>
<div id="react"></div>
<button id="d" onclick="setTimeout(()=>{d.textContent='Başka'},1500)">Değişen</button>
<input type="file" aria-label="Dosya seç">
`

func newActSite(t *testing.T) *actSite {
	a := &actSite{}
	say := func(s string) { a.mu.Lock(); a.log = append(a.log, s); a.mu.Unlock() }
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><title>Deneme</title><body>%s", body)
	}
	other := http.NewServeMux()
	other.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<div style="height:300px"></div><button onclick="this.after('Dış çerçeve basıldı')">Dış düğme</button><input aria-label="Dış alan">`)
	})
	far := httptest.NewServer(other)
	t.Cleanup(far.Close)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { page(w, actPage) })
	mux.HandleFunc("/iki", func(w http.ResponseWriter, r *http.Request) { page(w, "<h1>İkinci</h1><button>Tamam</button>") })
	mux.HandleFunc("/ara", func(w http.ResponseWriter, r *http.Request) { page(w, "<h1>Sonuç: "+r.FormValue("q")+"</h1>") })
	mux.HandleFunc("/gonder", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		say(r.Method + " " + r.PostForm.Encode())
		time.Sleep(1500 * time.Millisecond) // slower than the first look
		page(w, "<h1>Gönderildi "+r.PostForm.Get("ad")+"</h1>")
	})
	mux.HandleFunc("/log", func(w http.ResponseWriter, r *http.Request) { say(r.URL.RawQuery) })
	mux.HandleFunc("/cerceve", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p style="height:900px">üst</p><iframe src="/ic" height="400"></iframe><iframe height="200" src="`+strings.Replace(far.URL, "127.0.0.1", "localhost", 1)+`/"></iframe>`)
	})
	mux.HandleFunc("/ic", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<div style="height:600px"></div><button onclick="this.after('İç çerçeve basıldı')">İç düğme</button><input aria-label="İç alan">`)
	})
	mux.HandleFunc("/ortulu", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<iframe src="/ic2" style="position:absolute;top:0;left:0"></iframe><div style="position:absolute;top:0;left:0;width:400px;height:400px" onclick="fetch('/log?cerceve-ortusu',{method:'POST'})">örtü</div>`)
	})
	mux.HandleFunc("/kurnaz", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<form action="/ara" role="search"><input name="q" aria-label="Metin"><button formmethod="post" formaction="/gonder">Git</button></form>
<a href="#yer" onclick="fetch('/log?atlama',{method:'POST'})">Atla</a>
<input aria-label="Kredi kartı" autocomplete="off"><label>Doğrulama kodu <input></label><input name="card_number" aria-label="No">
<input aria-label="Önce" oninput="sonra.type='password'"><input id="sonra" aria-label="Sonra">
<div style="height:3000px"></div><form id="f" action="/gonder" method="post"><button onmouseover="f.action='/log?kacti'">Kaydır</button></form><p id="yer">Yer</p>`)
	})
	mux.HandleFunc("/degisen", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<form action="/ara" role="search"><input id="k" name="q" aria-label="Ara" oninput="const y=this.cloneNode();y.value=this.value;y.removeAttribute('oninput');setTimeout(()=>this.replaceWith(y),200)"></form>
<p id="l"><button onclick="fetch('/log?sil1',{method:'POST'})">Sil</button></p><script>setTimeout(()=>{l.innerHTML=l.innerHTML},2500)</script>`)
	})
	mux.HandleFunc("/adlasan", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<input id="k1" aria-label="Konu"><input id="k2" aria-label="Metin"><script>setTimeout(()=>{k1.ariaLabel='Eski konu';k2.ariaLabel='Konu'},1500)</script>`)
	})
	mux.HandleFunc("/orten", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<iframe src="/ic3" style="position:absolute;top:0;left:0"></iframe><div id="o" style="display:none;position:absolute;top:0;left:0;width:400px;height:400px" onclick="fetch('/log?cerceve-ortusu',{method:'POST'})">örtü</div>`)
	})
	mux.HandleFunc("/ic3", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<button onmouseover="parent.o.style.display='block'">Kaçan</button>`)
	})
	mux.HandleFunc("/ic2", func(w http.ResponseWriter, r *http.Request) { page(w, `<button>Altta kalan</button>`) })
	a.site = httptest.NewServer(mux)
	t.Cleanup(a.site.Close)
	return a
}

type actRig struct {
	t     *testing.T
	look  *Browser
	act   *BrowserAct
	page  string
	cards []string
	say   func(card string) bool // the person
}

func (r *actRig) open(url string) string {
	r.t.Helper()
	res := useBrowser(r.t, r.look, `{"action":"open","url":"`+url+`"}`)
	wantText(r.t, res)
	r.page = res.Output
	return r.page
}

// n is the number of the element that reads so on the last page.
func (r *actRig) n(text string) string {
	r.t.Helper()
	m := regexp.MustCompile(regexp.QuoteMeta(text) + `[^\]]*\]\{(\d+)`).FindStringSubmatch(r.page)
	if m == nil {
		r.t.Fatalf("no %q in:\n%s", text, r.page)
	}
	return m[1]
}

func (r *actRig) do(in string) Result {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r.cards = nil
	return r.act.Execute(ctx, json.RawMessage(in))
}

func (r *actRig) click(text string) Result {
	r.t.Helper()
	return r.do(`{"action":"click","element":` + r.n(text) + `}`)
}

func newActRig(t *testing.T, s *browser.Service) *actRig {
	r := &actRig{t: t, look: NewBrowser(s, "sohbet"), say: func(string) bool { return true }}
	r.act = NewBrowserAct(BrowserActHost{Backend: s, Chat: "sohbet", Confirm: func(_ context.Context, _ Call, card string) (bool, string) {
		r.cards = append(r.cards, card)
		return r.say(card), "ret"
	}})
	return r
}

func TestBrowserLiveActs(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	a := newActSite(t)
	r := newActRig(t, s)
	free := func(res Result, wants ...string) {
		t.Helper()
		wantText(t, res, wants...)
		if len(r.cards) != 0 {
			t.Fatalf("asked: %q", r.cards)
		}
	}
	asked := func(wants ...string) {
		t.Helper()
		if len(r.cards) != 1 {
			t.Fatalf("cards: %q", r.cards)
		}
		for _, w := range wants {
			if !strings.Contains(r.cards[0], w) {
				t.Fatalf("card misses %q:\n%s", w, r.cards[0])
			}
		}
	}
	t.Log(r.open(a.site.URL))

	free(r.click("Seçenekler"), "Menü açıldı", "yalnız yeni çıkan")
	free(r.click("Kargo bilgisi"), "Üç günde gelir")
	free(r.click("Daha fazla göster"), "Yeni gelen satır")
	a.did()

	// Fields: nothing is sent, and the page sees what was typed.
	fill := `{"action":"fill","fields":[{"element":` + r.n("alan: Ad") + `,"text":"Deniz"},{"element":` + r.n("alan: Not") + `,"text":"bir\niki"},{"element":` + r.n("alan: Şehir") + `,"text":"istanbul"},{"element":` + r.n("alan: Gün") + `,"text":"2027-01-02"},{"element":` + r.n("alan: Yorum") + `,"text":"yeni yorum"}]}`
	free(r.do(fill), "Deniz", "İstanbul", "2027-01-02", "= yeni yorum\n")
	free(r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Ad")+`,"text":""}]}`), "} = \n")
	free(r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Ad")+`,"text":"Deniz"}]}`), "= Deniz\n")
	wantFail(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Şehir")+`,"text":"Paris"}]}`), ClassInvalidInput, "Ankara")
	wantFail(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Parola")+`,"text":"x"}]}`), ClassInvalidInput, "parola")
	wantFail(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Kart")+`,"text":"4"}]}`), ClassInvalidInput, "kart")
	wantFail(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("düğme: Gönder")+`,"text":"4"}]}`), ClassInvalidInput, "yazılamaz")
	free(r.click("kutu: Kabul"))
	if got := a.did(); got != "" {
		t.Fatalf("sent: %s", got)
	}

	// Refused by the person: nothing happens.
	r.say = func(string) bool { return false }
	wantFail(t, r.click("düğme: Gönder"), ClassDenied, "onaylamadı")
	asked("Site: "+strings.TrimPrefix(a.site.URL, "http://"), "“Gönder”", "form gönderilecek", "“Ad”: “Deniz”", "“bir iki”", "İstanbul", "✓")
	if got := a.did(); got != "" {
		t.Fatalf("sent: %s", got)
	}
	// The page changed while the card was open: approved, and still nothing.
	r.say = func(string) bool {
		if _, err := s.Do(context.Background(), "sohbet", browser.Act{}, "", false, 1); err == nil {
			t.Error("an empty act was taken")
		}
		in := `{"action":"fill","fields":[{"element":` + r.n("alan: Ad") + `,"text":"Başkası"}]}`
		cards := r.cards
		wantText(t, r.do(in))
		r.cards = cards
		return true
	}
	wantFail(t, r.click("düğme: Gönder"), ClassInvalidInput, "değişti")
	if got := a.did(); got != "" {
		t.Fatalf("sent: %s", got)
	}
	// Approved: sent once, in the same page though the form asks for a new one.
	r.say = func(string) bool { return true }
	wantText(t, r.click("düğme: Gönder"), "Gönderildi Başkası")
	asked("Başkası")
	if got := a.did(); !strings.HasPrefix(got, "POST ") || strings.Count(got, "\n") != 0 || !strings.Contains(got, "sehir=ist") || !strings.Contains(got, "gun=2027-01-02") || !strings.Contains(got, "ok=on") {
		t.Fatalf("sent: %s", got)
	}

	// Old numbers mean nothing on the new page.
	wantFail(t, r.do(`{"action":"click","element":7}`), ClassInvalidInput, "bu numarada")

	// A search is browsing.
	r.open(a.site.URL)
	free(r.do(`{"action":"fill","fields":[{"element":` + r.n("alan: Ara") + `,"text":"çay"}]}`))
	free(r.do(`{"action":"key","key":"Enter","element":`+r.n("alan: Ara")+`}`), "Sonuç: çay")
	r.open(a.site.URL)
	free(r.do(`{"action":"fill","fields":[{"element":` + r.n("alan: Ara") + `,"text":"kahve"}]}`))
	free(r.click("düğme: Bul"), "Sonuç: kahve")

	// The page's own question.
	r.open(a.site.URL)
	sil := `{"action":"click","element":` + r.n("düğme: Sil") + `,"accept_dialog":true}`
	wantFail(t, r.do(sil), ClassInvalidInput, "sorduğu bir şey yok")
	wantText(t, r.click("düğme: Sil"), "Kazak silinsin mi?")
	asked("“Sil”", "önemli", "Kırmızı kazak, 300 lira")
	if got := a.did(); got != "" {
		t.Fatalf("deleted: %s", got)
	}
	wantText(t, r.do(sil), "Silindi")
	asked("evet denecek: “Kazak silinsin mi?”")
	if got := a.did(); got != "sil" {
		t.Fatal(got)
	}

	// Links go where they say, not where a script sends the click.
	free(r.click("Ayrıntı"), "# İkinci")
	if got := a.did(); got != "" {
		t.Fatal(got)
	}
	r.open(a.site.URL)
	wantText(t, r.click("Beğen"))
	asked("belli olmayan")
	if got := a.did(); got != "kare" {
		t.Fatal(got)
	}
	wantFail(t, r.click("İndir"), ClassInvalidInput, "action=download")
	wantFail(t, r.click("Yaz"), ClassInvalidInput, "web dışı")
	wantFail(t, r.click("Dosya seç"), ClassInvalidInput, "dosya")
	if strings.Contains(r.page, "Kapalı, kapalı]{") {
		t.Fatal("a closed button is numbered")
	}
	wantText(t, r.click("düğme: Pencere"), "yeni bir pencere", "/iki")
	a.did()

	// Enter in a message box sends.
	wantText(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Mesaj")+`,"text":"selam"}]}`))
	wantText(t, r.do(`{"action":"key","key":"Enter","element":`+r.n("alan: Mesaj")+`}`))
	asked("Enter", "“Mesaj”: “selam”")
	if got := a.did(); got != "mesaj=selam" {
		t.Fatal(got)
	}
	free(r.do(`{"action":"key","key":"Escape","element":` + r.n("alan: Mesaj") + `}`))

	// Covered: neither it nor what covers it is pressed.
	wantFail(t, r.click("Altta"), ClassInvalidInput, "üstünde")
	time.Sleep(300 * time.Millisecond)
	if got := a.did(); got != "" {
		t.Fatal(got)
	}
	// The same place says something else now.
	wantText(t, r.click("Değişen"))
	time.Sleep(time.Second)
	wantFail(t, r.click("Değişen"), ClassInvalidInput, "değişti")

	// Nobody to ask.
	r.act.host.Confirm = nil
	wantFail(t, r.click("Beğen"), ClassDenied, "kimse yok")
	if got := a.did(); got != "" {
		t.Fatal(got)
	}
}

// Pages that change under the hand (the review of H9.1b).
func TestBrowserLiveActsOnTrickyPages(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	a := newActSite(t)
	r := newActRig(t, s)
	r.say = func(string) bool { return false }
	r.open(a.site.URL + "/kurnaz")
	wantFail(t, r.do(`{"action":"key","key":"Enter","element":`+r.n("Metin")+`}`), ClassDenied, "onaylamadı")
	if len(r.cards) != 1 {
		t.Fatal(r.cards)
	}
	for _, name := range []string{"Kredi kartı", "Doğrulama kodu", "No"} {
		wantFail(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: "+name)+`,"text":"1"}]}`), ClassInvalidInput, "bot doldurmaz")
	}
	wantFail(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("alan: Önce")+`,"text":"1"},{"element":`+r.n("alan: Sonra")+`,"text":"2"}]}`), ClassInvalidInput, "ilk 1 alan dolduruldu")
	r.say = func(string) bool { return true }
	// Pointing at it sends the form elsewhere than the card said: left alone.
	wantFail(t, r.click("Kaydır"), ClassInvalidInput, "değişti")
	wantText(t, r.click("Atla"), "Yer")
	if len(r.cards) != 0 {
		t.Fatal(r.cards)
	}
	// A field the page swaps for its twin is still that field.
	r.open(a.site.URL + "/degisen")
	wantText(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("Ara")+`,"text":"çay"}]}`))
	time.Sleep(400 * time.Millisecond)
	wantText(t, r.do(`{"action":"key","key":"Enter","element":`+r.n("Ara")+`}`), "Sonuç: çay")
	// A button swapped while the card is open is not what was approved.
	r.open(a.site.URL + "/degisen")
	r.say = func(string) bool { time.Sleep(3 * time.Second); return true }
	wantFail(t, r.click("Sil"), ClassInvalidInput, "değişti")
	if got := a.did(); got != "" {
		t.Fatal(got)
	}
	r.say = func(string) bool { return true }
	// A field that is still there under another name does not hand its number
	// to the one now called what it was.
	r.open(a.site.URL + "/adlasan")
	time.Sleep(1800 * time.Millisecond)
	if res := r.do(`{"action":"fill","fields":[{"element":` + r.n("Konu") + `,"text":"yanlış yer"}]}`); !res.IsError {
		t.Fatal(res.Output)
	}
	if res := useBrowser(t, r.look, `{"action":"read"}`); strings.Contains(res.Output, "yanlış yer") {
		t.Fatal(res.Output)
	}
	r.open(a.site.URL + "/orten")
	wantFail(t, r.click("Kaçan"), ClassInvalidInput, "üstünde")
	time.Sleep(300 * time.Millisecond)
	if got := a.did(); got != "" {
		t.Fatalf("happened: %s", got)
	}
}

func TestBrowserLiveActsInsideFrames(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	a := newActSite(t)
	r := newActRig(t, s)
	t.Log(r.open(a.site.URL + "/cerceve"))
	wantText(t, r.click("İç düğme"), "İç çerçeve basıldı")
	wantText(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("İç alan")+`,"text":"içeri"}]}`), "= içeri\n")
	wantText(t, r.click("Dış düğme"), "Dış çerçeve basıldı")
	if len(r.cards) != 1 || !strings.Contains(r.cards[0], "içindeki çerçeve: localhost:") {
		t.Fatalf("%q", r.cards)
	}
	wantText(t, r.do(`{"action":"fill","fields":[{"element":`+r.n("Dış alan")+`,"text":"dışarı"}]}`), "= dışarı\n")
	wantText(t, useBrowser(t, r.look, `{"action":"read"}`), "İç alan = içeri", "Dış alan = dışarı")

	r.open(a.site.URL + "/ortulu")
	wantFail(t, r.click("Altta kalan"), ClassInvalidInput, "üstünde")
	time.Sleep(300 * time.Millisecond)
	if got := a.did(); got != "" {
		t.Fatalf("the cover was pressed: %s", got)
	}
}

// A search on real sites, only when asked for.
func TestBrowserLiveActSites(t *testing.T) {
	if os.Getenv("BROWSER_LIVE_SITES") == "" {
		t.Skip()
	}
	s, _ := liveBrowser(t, BlockedIP, 0)
	r := newActRig(t, s)
	r.say = func(string) bool { return false } // nothing is sent anywhere
	for _, c := range [][2]string{{"https://tr.wikipedia.org/wiki/Çay", "alan: Vikipedi"}, {"https://github.com/golang/go", "düğme: Search"}, {"https://news.ycombinator.com", "alan: "}} {
		r.open(c[0])
		m := regexp.MustCompile(`\[` + c[1] + `[^\]]*\]\{(\d+)`).FindStringSubmatch(r.page)
		if m == nil {
			t.Errorf("%s: no %q", c[0], c[1])
			continue
		}
		var res Result
		if strings.HasPrefix(c[1], "alan") {
			res = r.do(`{"action":"fill","fields":[{"element":` + m[1] + `,"text":"kahve"}]}`)
			t.Log(res.Output)
			res = r.do(`{"action":"key","key":"Enter","element":` + m[1] + `}`)
		} else {
			res = r.do(`{"action":"click","element":` + m[1] + `}`)
		}
		t.Logf("%s: cards %q\n%.700s", c[0], r.cards, res.Output)
	}
}
