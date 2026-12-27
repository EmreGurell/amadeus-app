package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Live (see liveBrowser): a closed site is reached by no way, and the page on
// it goes when it is closed.
func TestBrowserLiveRules(t *testing.T) {
	s, home := liveBrowser(t, none, 0)
	t.Cleanup(func() { _ = os.Remove(filepath.Join(home, ".amadeus", "browser", "rules.json")) })
	var hits atomic.Int32
	shut := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><h1>yasak yer</h1>")
	}))
	shut.Start()
	t.Cleanup(shut.Close)
	port := shut.URL[strings.LastIndex(shut.URL, ":"):]
	there := "http://127.0.0.1" + port // the open site is localhost: another host
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/git" {
			http.Redirect(w, r, there, http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><h1>serbest yer</h1><p id="r">bekliyor</p><iframe src="%s"></iframe><img src="%s/i"><a href="%s">git</a>
<script>fetch("%s/f").then(()=>r.textContent='ulaştı',()=>r.textContent='ulaşamadı')</script>`, there, there, there, there)
	}))
	t.Cleanup(open.Close)
	here := "http://localhost" + open.URL[strings.LastIndex(open.URL, ":"):]
	b := NewBrowser(s, "x").WithLogins(BrowserLoginHost{Backend: s, Agent: "hera"})
	visit := func(u string) Result { return useBrowser(t, b, `{"action":"open","url":"`+u+`"}`) }
	wantText(t, visit(there), "yasak yer")
	if err := s.BlockSite("127.0.0.1", true); err != nil {
		t.Fatal(err)
	}
	if s.Live(context.Background(), "x", false).Open {
		t.Fatal("the page on it stayed")
	}
	time.Sleep(200 * time.Millisecond)
	hits.Store(0)
	wantFail(t, visit(there), ClassDenied, "kapattı")
	wantText(t, visit(here), "serbest yer", "ulaşamadı")
	wantFail(t, useBrowser(t, b, `{"action":"open","link":1}`), ClassDenied, "kapattı")
	wantFail(t, visit(here+"/git"), ClassDenied, "kapattı")
	if n := hits.Load(); n != 0 {
		t.Fatal("reached", n)
	}
	if err := s.AllowAgent("hera", false); err != nil {
		t.Fatal(err)
	}
	wantFail(t, visit(here), ClassDenied, "bu bota")
	_ = s.AllowAgent("hera", true)
	if err := s.BlockSite("127.0.0.1", false); err != nil {
		t.Fatal(err)
	}
	wantText(t, visit(there), "yasak yer")
}
