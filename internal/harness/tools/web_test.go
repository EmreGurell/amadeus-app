package tools

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fetchFrom points WebFetch at a test server. The tool's dial-time guard
// blocks loopback, which is exactly right in production and inconvenient in a
// test - so tests that need a live server install a permissive dialer, and the
// guard itself is tested directly through isBlockedIP and a real dial.
func fetchFrom(t *testing.T, srv *httptest.Server, args map[string]any) Result {
	t.Helper()
	tool := &webFetchTool{client: srv.Client()}
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Execute(context.Background(), input)
}

func TestWebFetchConvertsHTMLToReadableText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<html><head><style>.x{color:red}</style>
<script>var tracking = 1;</script></head>
<body><h1>Başlık</h1><p>Bir paragraf &amp; biraz metin.</p>
<ul><li>birinci</li><li>ikinci</li></ul>
<a href="https://example.com/doc">dokümana git</a></body></html>`))
	}))
	defer srv.Close()

	res := fetchFrom(t, srv, map[string]any{"url": srv.URL})

	if res.IsError {
		t.Fatalf("WebFetch failed: %s", res.Output)
	}
	for _, want := range []string{"# Başlık", "Bir paragraf & biraz metin", "- birinci", "[dokümana git](https://example.com/doc)"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("Output missing %q:\n%s", want, res.Output)
		}
	}
	// Script and style content is noise that would eat the model's context.
	for _, unwanted := range []string{"tracking", "color:red"} {
		if strings.Contains(res.Output, unwanted) {
			t.Fatalf("Output leaked %q:\n%s", unwanted, res.Output)
		}
	}
}

func TestWebFetchIncludesPromptAsNote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("düz metin"))
	}))
	defer srv.Close()

	res := fetchFrom(t, srv, map[string]any{"url": srv.URL, "prompt": "sürüm numarası"})

	if res.IsError {
		t.Fatalf("WebFetch failed: %s", res.Output)
	}
	if !strings.Contains(res.Output, "sürüm numarası") || !strings.Contains(res.Output, "düz metin") {
		t.Fatalf("Output = %q, want the note and the body", res.Output)
	}
}

func TestWebFetchRejectsNonTextContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write([]byte("%PDF-1.4 binary junk"))
	}))
	defer srv.Close()

	res := fetchFrom(t, srv, map[string]any{"url": srv.URL})

	// Mojibake in the context window is worse than an honest refusal.
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want invalid_input for a PDF", res.Output)
	}
}

func TestWebFetchReportsHTTPErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "yok", http.StatusNotFound)
	}))
	defer srv.Close()

	res := fetchFrom(t, srv, map[string]any{"url": srv.URL})

	if !res.IsError || !strings.HasPrefix(res.Output, ClassNetwork+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassNetwork)
	}
	if !strings.Contains(res.Output, "404") {
		t.Fatalf("Output = %q, want the status code", res.Output)
	}
}

func TestWebFetchValidatesURL(t *testing.T) {
	tool := NewWebFetch()

	cases := []struct{ name, url string }{
		{"file scheme", "file:///etc/passwd"},
		{"gopher scheme", "gopher://example.com/"},
		{"ftp scheme", "ftp://example.com/x"},
		{"no host", "http://"},
		{"empty", "   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]any{"url": tc.url})
			res := tool.Execute(context.Background(), input)
			if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
				t.Fatalf("url %q -> %q, want invalid_input", tc.url, res.Output)
			}
		})
	}
}

func TestWebFetchRejectsUnknownField(t *testing.T) {
	input, _ := json.Marshal(map[string]any{"url": "https://example.com", "headers": "x"})

	res := NewWebFetch().Execute(context.Background(), input)

	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want invalid_input", res.Output)
	}
}

// TestBlockedIPRanges covers the addresses a fetched page must never reach.
// 169.254.169.254 is the one that matters most: it is the cloud metadata
// endpoint, and reaching it is how SSRF turns into credential theft.
func TestBlockedIPRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", // loopback
		"169.254.169.254",                       // cloud metadata
		"10.0.0.5", "192.168.1.1", "172.16.0.1", // private
		"100.64.0.1", // carrier-grade NAT
		"0.0.0.0",    // unspecified
		"224.0.0.1",  // multicast
		"fe80::1",    // IPv6 link-local
		"fd00::1",    // IPv6 unique-local (private)
	}
	for _, s := range blocked {
		if ip := net.ParseIP(s); ip == nil || !isBlockedIP(ip) {
			t.Fatalf("isBlockedIP(%s) = false, want true", s)
		}
	}

	allowed := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}
	for _, s := range allowed {
		if ip := net.ParseIP(s); ip == nil || isBlockedIP(ip) {
			t.Fatalf("isBlockedIP(%s) = true, want false", s)
		}
	}
}

// TestWebFetchDialGuardBlocksLoopback exercises the real client (not the test
// server's permissive one) to prove the guard fires at dial time. This is the
// DNS-rebinding defense: the check runs on the IP actually being connected to,
// not on the hostname.
func TestWebFetchDialGuardBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("iç servis"))
	}))
	defer srv.Close()

	input, _ := json.Marshal(map[string]any{"url": srv.URL})
	res := NewWebFetch().Execute(context.Background(), input)

	if !res.IsError {
		t.Fatalf("WebFetch reached a loopback address: %s", res.Output)
	}
	if strings.Contains(res.Output, "iç servis") {
		t.Fatal("WebFetch leaked the body of a blocked internal service")
	}
	if !strings.HasPrefix(res.Output, ClassNetwork+":") {
		t.Fatalf("Output = %q, want %s", res.Output, ClassNetwork)
	}
}

func TestHtmlToTextHandlesEntitiesAndWhitespace(t *testing.T) {
	got := htmlToText(`<p>bir  &nbsp; iki</p>


<p>&lt;kod&gt; &amp; &quot;alıntı&quot;</p>`)

	if strings.Contains(got, "&nbsp;") || strings.Contains(got, "&amp;") {
		t.Fatalf("entities not decoded: %q", got)
	}
	if !strings.Contains(got, `<kod> & "alıntı"`) {
		t.Fatalf("got = %q, want decoded entities", got)
	}
	if strings.Contains(got, "\n\n\n") {
		t.Fatalf("got = %q, want collapsed blank lines", got)
	}
}

func TestWebFetchEmptyPageIsExplicit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><script>var a=1</script></head><body></body></html>`))
	}))
	defer srv.Close()

	res := fetchFrom(t, srv, map[string]any{"url": srv.URL})

	if res.IsError {
		t.Fatalf("an empty page is not an error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "boş") {
		t.Fatalf("Output = %q, want an explicit empty-page message", res.Output)
	}
}
