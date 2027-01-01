package browser

import (
	"amadeus/internal/guardproxy"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func proxyClient(t *testing.T, p *guardproxy.Proxy) *http.Client {
	u, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", p.Port()))
	tr := &http.Transport{Proxy: http.ProxyURL(u)}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

func TestProxyChecksTheAddressItConnectsTo(t *testing.T) {
	hits := 0
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Proxy-Connection") != "" || r.Header.Get("X-Hop") != "" {
			t.Error("a hop header went through")
		}
		fmt.Fprint(w, "tamam")
	}))
	defer site.Close()
	loopback := func(ip net.IP) bool { return ip.IsLoopback() }
	began := time.Now()
	p, err := startTestProxy(loopback, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c := proxyClient(t, p)
	port := site.Listener.Addr().(*net.TCPAddr).Port
	// localhost is a name: it is refused for the address behind it.
	res, err := c.Get(fmt.Sprintf("http://localhost:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden || !p.WasBlocked("LOCALHOST", began) || p.WasBlocked("localhost", time.Now().Add(time.Second)) {
		t.Fatalf("status %d", res.StatusCode)
	}
	if _, err := c.Get(fmt.Sprintf("https://127.0.0.1:%d/", port)); err == nil || !p.WasBlocked("127.0.0.1", began) {
		t.Fatalf("a tunnel inward was opened: %v", err)
	}
	if hits != 0 {
		t.Fatal("the server was reached")
	}

	open, err := startTestProxy(func(net.IP) bool { return false }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	req, _ := http.NewRequest("GET", site.URL, nil)
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "1")
	res, err = proxyClient(t, open).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "tamam" {
		t.Fatalf("%q", body)
	}
	// No check configured: nothing is reached.
	shut, err := startTestProxy(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer shut.Close()
	if res, err = proxyClient(t, shut).Get(site.URL); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("%v %v", res, err)
	}
	res.Body.Close()
}

func TestProxyCloseEndsOpenTunnels(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go io.Copy(c, c)
		}
	}()
	p, err := startTestProxy(func(net.IP) bool { return false }, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.Port())))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	// The first bytes may come in the same packet as the request.
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: x\r\n\r\nmerhaba", ln.Addr())
	r := bufio.NewReader(c)
	if line, _ := r.ReadString('\n'); !strings.Contains(line, "200") {
		t.Fatal(line)
	}
	_, _ = r.ReadString('\n')
	buf := make([]byte, 7)
	if _, err := io.ReadFull(r, buf); err != nil || string(buf) != "merhaba" {
		t.Fatalf("%q %v", buf, err)
	}
	p.Close()
	if _, err := r.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the tunnel outlived the proxy: %v", err)
	}
}

func TestConnAnswersErrorsAndEnd(t *testing.T) {
	fromR, fromW := io.Pipe()
	toR, toW := io.Pipe()
	events := make(chan string, 1)
	c := newConn(fromR, toW, func(m cdpMessage) { events <- m.Method })
	go func() {
		r := bufio.NewReader(toR)
		for i := 0; ; i++ {
			raw, err := readMessage(r, 1<<20)
			if err != nil {
				return
			}
			var m struct{ ID int }
			_ = json.Unmarshal(raw, &m)
			switch i {
			case 0:
				fmt.Fprintf(fromW, "{\"method\":\"Olay\"}\x00{\"id\":%d,\"result\":{\"a\":%q}}\x00", m.ID, strings.Repeat("x", 600<<10))
			case 1:
				fmt.Fprintf(fromW, "{\"id\":%d,\"error\":{\"code\":-1,\"message\":\"olmadı\"}}\x00", m.ID)
			case 2:
				fromW.Close()
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out struct{ A string }
	if err := c.call(ctx, "", "Bir", nil, &out); err != nil || len(out.A) != 600<<10 || <-events != "Olay" {
		t.Fatal(err, len(out.A))
	}
	var ce *cdpError
	if err := c.call(ctx, "", "İki", nil, nil); !errors.As(err, &ce) || ce.Message != "olmadı" {
		t.Fatal(err)
	}
	if err := c.call(ctx, "", "Üç", nil, nil); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
	if err := c.call(ctx, "", "Dört", nil, nil); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
	if _, err := readMessage(bufio.NewReader(strings.NewReader("abcdef\x00")), 3); !errors.Is(err, errTooLarge) {
		t.Fatal(err)
	}
}

func TestCheckURL(t *testing.T) {
	for _, u := range []string{"http://a.com", " https://a.com/x?y=ş ", "HTTPS://a.com"} {
		if _, err := CheckURL(u); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	for _, u := range []string{"", "a.com", "file:///etc/hosts", "javascript:1", "data:,x", "about:blank", "http://", "http://u:p@a.com", "https://a.com/" + strings.Repeat("x", maxURL)} {
		if _, err := CheckURL(u); !errors.Is(err, ErrBadURL) {
			t.Errorf("%q was taken", u)
		}
	}
}

func TestManifest(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "versions", "1", "chrome")
	if err := os.MkdirAll(filepath.Dir(prog), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bad := func(why string) {
		t.Helper()
		if _, err := LoadManifest(dir); !errors.Is(err, ErrNotInstalled) {
			t.Fatalf("%s: %v", why, err)
		}
	}
	bad("no manifest")
	write(`{"version":1,"chromium":{"path":"` + prog + `"}}`)
	bad("no program")
	if err := os.WriteFile(prog, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if m, err := LoadManifest(dir); err != nil || m.Chromium.Path != prog {
		t.Fatal(m, err)
	}
	write(`{"version":2,"chromium":{"path":"` + prog + `"}}`)
	bad("another version")
	write(`{"version":1,"chromium":{"path":"chrome"}}`)
	bad("a relative path")
	write(`{"version":1,"chromium":{"path":"/bin/sh"}}`)
	bad("a program from elsewhere")
	if _, err := LoadManifest("göreli"); !errors.Is(err, ErrNotInstalled) {
		t.Fatal(err)
	}
}

func TestRunDirClearsOnlyTheDead(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	dead, alive, other := filepath.Join(cache, "run-999999999-aa"), filepath.Join(cache, fmt.Sprintf("run-%d-bb", os.Getpid())), filepath.Join(cache, "başka")
	for _, d := range []string{dead, alive, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	run, err := newRunDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for d, want := range map[string]bool{dead: false, alive: true, other: true, run: true} {
		if _, err := os.Stat(d); (err == nil) != want {
			t.Errorf("%s: %v", d, err)
		}
	}
}

func TestAWriterKeepsTheShapeOfThePage(t *testing.T) {
	var nodes []axNode
	if err := json.Unmarshal([]byte(`[
 {"nodeId":"1","role":{"value":"RootWebArea"},"childIds":["2","5","9","20","30","1"]},
 {"nodeId":"2","parentId":"1","role":{"value":"heading"},"properties":[{"name":"level","value":{"value":2}}],"childIds":["3"]},
 {"nodeId":"3","parentId":"2","role":{"value":"StaticText"},"name":{"value":"Baş\nlık"}},
 {"nodeId":"5","parentId":"1","role":{"value":"listitem"},"childIds":["6"]},
 {"nodeId":"6","parentId":"5","role":{"value":"paragraph"},"childIds":["7","8"]},
 {"nodeId":"7","parentId":"6","role":{"value":"StaticText"},"name":{"value":"önce"}},
 {"nodeId":"8","parentId":"6","role":{"value":"code"},"childIds":["80"]},
 {"nodeId":"80","parentId":"8","role":{"value":"StaticText"},"name":{"value":"kod"}},
 {"nodeId":"9","parentId":"1","ignored":true,"childIds":["10","11","12"]},
 {"nodeId":"10","parentId":"9","role":{"value":"link"},"name":{"value":"içeri"},"properties":[{"name":"url","value":{"value":"https://a.com/x"}}]},
 {"nodeId":"11","parentId":"9","role":{"value":"link"},"name":{"value":"dışarı"},"properties":[{"name":"url","value":{"value":"https://b.com/"}}]},
 {"nodeId":"12","parentId":"9","role":{"value":"link"},"name":{"value":"betik"},"properties":[{"name":"url","value":{"value":"javascript:x()"}}]},
 {"nodeId":"20","parentId":"1","role":{"value":"checkbox"},"name":{"value":"Onay"},"properties":[{"name":"checked","value":{"value":"true"}},{"name":"disabled","value":{"value":true}}]},
 {"nodeId":"30","parentId":"1","role":{"value":"listitem"},"childIds":[]}]`), &nodes); err != nil {
		t.Fatal(err)
	}
	w := &axWriter{base: "https://A.com/", book: &book{}}
	w.tree(nodes)
	want := "## Baş lık\n- önce kod\n[içeri]{1}\n[dışarı]{2 b.com}\n[betik]{3}\n[kutu: Onay, işaretli, kapalı]"
	if got := w.String(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if len(w.book.elements) != 3 || w.book.elements[1].url != "https://b.com/" {
		t.Fatal(w.book.elements)
	}
}

func TestViewGivesPartsOnWholeLines(t *testing.T) {
	p := &page{text: strings.Repeat("ğüşiöç satırı\n", 500)}
	var all string
	for off, i := 0, 0; ; i++ {
		v := p.view(off, 1000)
		all += v.Text
		if v.Next == 0 {
			break
		}
		if v.Next <= off || i > 100 || !strings.HasSuffix(v.Text, "\n") {
			t.Fatal(off, v.Next)
		}
		off = v.Next
	}
	if all != p.text {
		t.Fatal("the parts do not make the whole")
	}
	if v := p.view(1<<30, 10); v.Text != "" || v.Next != 0 {
		t.Fatal(v)
	}
}

func TestServiceWithoutABrowserInstalled(t *testing.T) {
	s := New(Config{Dir: t.TempDir()})
	defer s.Close()
	if _, err := s.Open(context.Background(), "x", "https://a.com", 100); !errors.Is(err, ErrNotInstalled) {
		t.Fatal(err)
	}
	if _, err := s.Read(context.Background(), "x", 0, 100); !errors.Is(err, ErrNoPage) {
		t.Fatal(err)
	}
}

// A call that waited behind one that let the page go must not use that page.
func TestAcquireDoesNotUseAPageThatWasLetGo(t *testing.T) {
	s := New(Config{Dir: t.TempDir()})
	defer s.Close()
	p := &page{br: &browserProc{}, lock: make(chan struct{}, 1), session: "a"}
	s.pages["x"] = p
	_, release, err := s.acquire(context.Background(), "x", false)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		_, _, err := s.acquire(context.Background(), "x", false)
		got <- err
	}()
	for {
		s.mu.Lock()
		n := p.users
		s.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	s.forget("x", p)
	release()
	if err := <-got; !errors.Is(err, ErrNoPage) {
		t.Fatal(err)
	}
}

func startTestProxy(blockedIP func(net.IP) bool, off func(string) error) (*guardproxy.Proxy, error) {
	return guardproxy.Start(guardproxy.Config{BlockedIP: blockedIP, Off: off})
}
