package tools

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amadeus/internal/browser"
)

// Watching is a stream: a change is seen at once, and nothing is sent while
// nothing changes.
func TestBrowserLiveWatch(t *testing.T) {
	s, _ := liveBrowser(t, none, 0)
	cards := strings.Repeat("<div style='display:inline-block;width:280px;height:180px;margin:6px;box-shadow:0 4px 12px #0004;background:linear-gradient(#39f,#fff)'>Kart</div>", 400)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/hareket":
			fmt.Fprint(w, "<!doctype html><title>Hareket</title><style>@keyframes d{to{transform:translateX(900px)}}</style><div style='width:200px;height:200px;background:red;animation:d 1s infinite alternate'></div>"+cards)
		case "/mesgul": // a script that lets nothing else run
			fmt.Fprint(w, "<!doctype html><title>Meşgul</title><script>setInterval(()=>{const e=Date.now()+1500;while(Date.now()<e);},1600)</script>"+cards)
		case "/pencere":
			fmt.Fprint(w, "<!doctype html><title>Pencere</title><body style='margin:0;background:#0f0'>pencere")
		default:
			fmt.Fprint(w, "<!doctype html><title>Durgun</title><body style='margin:0'><button style='position:absolute;width:200px;height:40px' onclick=\"window.open('/pencere')\">Aç</button>"+cards)
		}
	}))
	defer site.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	const chat = "sohbet"
	mark := ""
	watch := func() browser.Live {
		t.Helper()
		if ctx.Err() != nil {
			t.Fatal("out of time")
		}
		v := s.Watch(ctx, chat, mark)
		mark = v.Mark
		return v
	}
	// quiet looks until nothing new comes, and gives the last picture's look.
	quiet := func() (v browser.Live) {
		t.Helper()
		for range 100 {
			began := time.Now()
			next := watch()
			if len(next.Image) > 0 {
				v = next
			} else if time.Since(began) > time.Second {
				return v
			}
		}
		t.Fatal("it never gets quiet")
		return v
	}
	open := func(path string) {
		t.Helper()
		if _, err := s.Open(ctx, chat, path, 100); err != nil {
			t.Fatal(err)
		}
	}
	if v := watch(); v.Open || v.Mark != "" {
		t.Fatalf("%+v", v)
	}
	open(site.URL)
	v := watch()
	if v.Title != "Durgun" || len(v.Image) == 0 {
		t.Fatalf("first look: %q, %d bytes", v.Title, len(v.Image))
	}
	quiet()

	// Another site: another process of the browser draws it.
	open(strings.Replace(site.URL, "127.0.0.1", "localhost", 1))
	if v = quiet(); !strings.Contains(v.URL, "localhost") || len(v.Image) == 0 {
		t.Fatal("no picture after another site:", v.URL)
	}
	if err := s.Resize(ctx, chat, 1500); err != nil {
		t.Fatal(err)
	}
	v = quiet()
	if img, err := jpeg.DecodeConfig(bytes.NewReader(v.Image)); err != nil || img.Width != 1280 || img.Height != 1500 || v.Height != 1500 {
		t.Fatal(err, img.Width, img.Height, v.Height)
	}

	// The wheel, as the person turns it.
	if err := s.Take(ctx, chat); err != nil {
		t.Fatal(err)
	}
	v = quiet()
	turn := s.Live(ctx, chat, false).Turn
	var slowest, all time.Duration
	for range 20 {
		began := time.Now()
		if err := s.Act(ctx, chat, turn, []browser.Input{{Type: "scroll", X: 600, Y: 400, DY: 60}}); err != nil {
			t.Fatal(err)
		}
		for v = watch(); len(v.Image) == 0; v = watch() {
		}
		took := time.Since(began)
		slowest, all = max(slowest, took), all+took
	}
	t.Logf("a turn of the wheel to its picture: %v, at most %v", all/20, slowest)
	if all/20 > 150*time.Millisecond {
		t.Error("too slow")
	}
	quiet()

	// A window in front, then the page again.
	if err := s.Act(ctx, chat, turn, []browser.Input{{Type: "scroll", X: 600, Y: 400, DY: -3000}}); err != nil {
		t.Fatal(err)
	}
	quiet()
	if err := s.Act(ctx, chat, turn, []browser.Input{{Type: "click", X: 50, Y: 20}}); err != nil {
		t.Fatal(err)
	}
	for v = watch(); !v.Window || len(v.Image) == 0; v = watch() {
	}
	for ; v.Title != "Pencere"; v = watch() {
		if v.Window && v.Title != "" {
			t.Fatal("the window under another's title:", v.Title)
		}
	}
	if err := s.Release(ctx, chat); err != nil {
		t.Fatal(err)
	}
	for v = watch(); v.Window || len(v.Image) == 0; v = watch() {
	}

	// The bot's own pictures, and its page, do not mind being watched.
	open(site.URL + "/hareket")
	watch()
	if _, shot, err := s.Screenshot(ctx, chat); err != nil || len(shot) == 0 {
		t.Fatal(err)
	}
	frames, end := 0, time.Now().Add(2*time.Second)
	for time.Now().Before(end) {
		if v = watch(); len(v.Image) > 0 {
			frames++
		}
	}
	t.Logf("pictures a second of a page that moves: %d", frames/2)
	if frames < 30 {
		t.Error("not smooth")
	}

	// Nobody looks: it stops, and starts again with the next look.
	time.Sleep(4 * time.Second)
	if v = watch(); len(v.Image) == 0 {
		t.Fatal("no picture after a pause")
	}
	// A page that is busy holds no look up.
	_, _ = s.Open(ctx, chat, site.URL+"/mesgul", 100)
	for range 5 {
		began := time.Now()
		if watch(); time.Since(began) > 2500*time.Millisecond {
			t.Error("a busy page held the look up for", time.Since(began))
		}
	}
}
