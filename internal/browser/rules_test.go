package browser

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestSiteRules(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{Dir: dir})
	defer s.Close()
	if s.SiteBlocked("a.com") != nil || !s.AgentAllowed("hera") {
		t.Fatal("closed without a rule")
	}
	for _, bad := range []string{"", "com", "com.tr", "localhost", "a b.com", "http://", ".com"} {
		if err := s.BlockSite(bad, true); !errors.Is(err, ErrBadSite) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, site := range []string{"https://www.Banka.com.tr/giris?x=1", "örnek.com", "mail.a.com:8080", "banka.com.tr", "1.2.3.4"} {
		if err := s.BlockSite(site, true); err != nil {
			t.Fatal(site, err)
		}
	}
	if r, err := s.Rules(); err != nil || !slices.Equal(r.Blocked, []string{"1.2.3.4", "banka.com.tr", "mail.a.com", "örnek.com"}) {
		t.Fatal(r, err)
	}
	other := New(Config{Dir: dir}) // another gateway, or the next start
	defer other.Close()
	for host, want := range map[string]bool{"banka.com.tr": true, "SUBE.banka.com.tr.": true, "banka.com.tr:443": true, "xbanka.com.tr": false, "a.com": false, "x.mail.a.com": true,
		"xn--rnek-4qa.com": true, "ÖRNEK.com": true, "1.2.3.4": true, "1.2.3.40": false} {
		if got := other.SiteBlocked(host) != nil; got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
	if err := s.BlockSite("örnek.com", false); err != nil || other.SiteBlocked("örnek.com") != nil {
		t.Fatal(err, "still closed")
	}
	// A bot without the browser: its page goes, its next step is refused.
	s.Bind("x", "hera")
	s.mu.Lock()
	s.pages["x"] = &page{br: &browserProc{}, lock: make(chan struct{}, 1)}
	s.mu.Unlock()
	if err := s.AllowAgent("hera", false); err != nil || s.AgentAllowed("hera") || !s.AgentAllowed("zeus") {
		t.Fatal(err)
	}
	if s.pages["x"] != nil {
		t.Fatal("the page stayed")
	}
	if _, err := s.Open(t.Context(), "x", "https://c.com", 10); !errors.Is(err, ErrBotOff) {
		t.Fatal(err)
	}
	// Unreadable: all closed, and nothing written over it.
	for _, bad := range []string{"{", "{}", "null"} {
		if err := os.WriteFile(filepath.Join(dir, rulesFile), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(s.SiteBlocked("c.com"), ErrRules) || s.AgentAllowed("zeus") || !errors.Is(s.BlockSite("c.com", true), ErrRules) {
			t.Fatal("open with unreadable rules", bad)
		}
		if raw, _ := os.ReadFile(filepath.Join(dir, rulesFile)); string(raw) != bad {
			t.Fatal("written over")
		}
	}
}

func TestProxyKeepsTheRules(t *testing.T) {
	hits := 0
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++ }))
	defer site.Close()
	closed := false
	p, err := startTestProxy(func(net.IP) bool { return false }, func(host string) error {
		if closed && host == "127.0.0.1" {
			return ErrOffLimits
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	via := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(p.Port()))})}}
	get := func() int {
		res, err := via.Get(site.URL)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	tunnel := func() (net.Conn, string) {
		c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.Port())))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		host := site.Listener.Addr().String()
		_, _ = c.Write([]byte("CONNECT " + host + " HTTP/1.1\r\nHost: " + host + "\r\n\r\n"))
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, _ := bufio.NewReader(c).ReadString('\n')
		return c, line
	}
	if get() != 200 {
		t.Fatal("open site")
	}
	open, line := tunnel()
	if line != "HTTP/1.1 200 Connection Established\r\n" {
		t.Fatal(line)
	}
	closed = true
	p.Cut()
	if _, err := open.Read(make([]byte, 100)); err == nil {
		// the end of the header may still be there
		if _, err := open.Read(make([]byte, 100)); err == nil {
			t.Fatal("the open connection stayed")
		}
	}
	if get() != 403 || hits != 1 { // also over the kept connection
		t.Fatal("reached", hits)
	}
	if _, line := tunnel(); line != "HTTP/1.1 403 Forbidden\r\n" {
		t.Fatal(line)
	}
}
