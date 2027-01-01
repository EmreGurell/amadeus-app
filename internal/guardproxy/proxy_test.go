package guardproxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseSite(t *testing.T) {
	for raw, want := range map[string]string{
		"ornek.com": "ornek.com", " HTTPS://www.Ornek.com:8443/a?b ": "ornek.com", "örnek.com": "xn--rnek-4qa.com",
		"a.b.com.tr": "a.b.com.tr", "192.168.1.1": "192.168.1.1", "github.io": "github.io",
		"": "", "com": "", "com.tr": "", "a b.com": "", ".com": "",
	} {
		if got, err := ParseSite(raw); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q, %v; want %q", raw, got, err, want)
		}
	}
}

// One client's refusals are told under its own name, and a tunnel is answered
// in the version it was asked in.
func TestTunnelAndRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "geldi ["+r.Host+"]") }))
	defer srv.Close()
	var told []string
	p, err := Start(Config{
		BlockedIP: func(net.IP) bool { return false },
		Off: func(host string) error {
			if Under(host, []string{"127.0.0.1"}) {
				return nil
			}
			return ErrBlocked
		},
		OnRefuse: func(client, host string) { told = append(told, client+" "+host) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ask := func(target, proto string) string {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", p.Port()))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		// "bir:x"
		_, _ = fmt.Fprintf(c, "CONNECT %s %s\r\nHost: %s\r\nProxy-Authorization: Basic YmlyOng=\r\n\r\n", target, proto, target)
		line, _ := bufio.NewReader(c).ReadString('\n')
		return strings.TrimSpace(line)
	}
	at := strings.TrimPrefix(srv.URL, "http://")
	for _, proto := range []string{"HTTP/1.0", "HTTP/1.1"} {
		if got := ask(at, proto); got != proto+" 200 Connection Established" {
			t.Errorf("%s: %q", proto, got)
		}
	}
	// Plain HTTP goes to the host of its address, whatever Host says.
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", p.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = fmt.Fprintf(c, "GET http://%s/ HTTP/1.1\r\nHost: baska.example\r\nConnection: close\r\n\r\n", at)
	if got, _ := io.ReadAll(c); !strings.Contains(string(got), "geldi") || !strings.Contains(string(got), "["+at+"]") {
		t.Errorf("another Host: %s", got)
	}
	if got := ask("listede-yok.example:443", "HTTP/1.1"); !strings.Contains(got, " 403 ") {
		t.Errorf("not listed: %q", got)
	}
	if !slices.Equal(told, []string{"bir listede-yok.example"}) {
		t.Errorf("told %v", told)
	}
}

func TestCutEndsARunningPlainRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "bir")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	var closed atomic.Bool
	p, err := Start(Config{BlockedIP: func(net.IP) bool { return false }, Off: func(string) error {
		if closed.Load() {
			return ErrBlocked
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	via := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", p.Port())})}}
	res, err := via.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadFull(res.Body, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	p.Cut() // nothing is closed: it goes on
	closed.Store(true)
	at := time.Now()
	p.Cut()
	_, _ = io.Copy(io.Discard, res.Body)
	if d := time.Since(at); d > 5*time.Second {
		t.Errorf("went on for %v", d)
	}
}
