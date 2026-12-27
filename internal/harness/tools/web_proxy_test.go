package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Through a proxy the dial check sees the proxy, not the target: the target is
// checked by name before anything is sent.
func proxiedWebFetch(t *testing.T, resolve map[string]string) (*webFetchTool, *int) {
	t.Helper()
	tool := NewWebFetch().(*webFetchTool)
	asked := 0
	proxyURL, _ := url.Parse("http://203.0.113.9:3128")
	tool.proxy = func(*http.Request) (*url.URL, error) { asked++; return proxyURL, nil }
	tool.lookup = func(_ context.Context, host string) ([]net.IP, error) {
		if ip, ok := resolve[host]; ok {
			return []net.IP{net.ParseIP(ip)}, nil
		}
		return nil, errors.New("no such host")
	}
	return tool, &asked
}

func TestWebFetchThroughProxyRefusesInternalTargets(t *testing.T) {
	tool, _ := proxiedWebFetch(t, map[string]string{"intranet.example": "10.0.0.5", "meta.example": "169.254.169.254"})
	for _, target := range []string{
		"http://127.0.0.1/", "http://10.1.2.3/x", "http://[::1]/", "http://169.254.169.254/latest/meta-data",
		"http://localhost/", "http://LOCALHOST./", "http://app.localhost/", "http://intranet.example/", "https://meta.example/",
	} {
		input, _ := json.Marshal(map[string]any{"url": target})
		res := tool.Execute(context.Background(), input)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassNetwork+":") || !strings.Contains(res.Output, "engellenen adres") {
			t.Errorf("%s: vekil üzerinden reddedilmedi: %s", target, res.Output)
		}
		// The refusal names the target, so it came from the target check, not from dialing the proxy.
		if strings.Contains(res.Output, "203.0.113.9") {
			t.Errorf("%s: ret vekilin adresinden geldi: %s", target, res.Output)
		}
	}
}

func TestWebFetchThroughProxyChecksEveryRedirectAndLetsPublicNamesPass(t *testing.T) {
	tool, _ := proxiedWebFetch(t, map[string]string{"public.example": "93.184.216.34", "intranet.example": "10.0.0.5"})
	req := func(raw string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := tool.checkProxiedTarget(req("https://public.example/a")); err != nil {
		t.Fatalf("açık ad reddedildi: %v", err)
	}
	if err := tool.checkProxiedTarget(req("https://unresolvable.example/a")); err != nil {
		t.Fatalf("yalnız vekilin çözdüğü ad reddedildi: %v", err)
	}
	// The redirect hook is the same check: a public page cannot bounce the worker inward.
	if err := tool.client.CheckRedirect(req("http://intranet.example/admin"), []*http.Request{req("https://public.example/a")}); err == nil {
		t.Fatal("yönlendirme iç adrese vekil üzerinden geçti")
	}
	if err := tool.client.CheckRedirect(req("https://public.example/b"), []*http.Request{req("https://public.example/a")}); err != nil {
		t.Fatalf("açık yönlendirme reddedildi: %v", err)
	}
}

func TestWebFetchWithoutProxyLeavesTheTargetToTheDialCheck(t *testing.T) {
	tool := NewWebFetch().(*webFetchTool)
	tool.proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	tool.lookup = func(context.Context, string) ([]net.IP, error) {
		t.Fatal("vekilsiz istekte ad çözüldü")
		return nil, nil
	}
	r, _ := http.NewRequest(http.MethodGet, "http://intranet.example/", nil)
	if err := tool.checkProxiedTarget(r); err != nil {
		t.Fatalf("vekilsiz istek ön denetimde reddedildi: %v", err)
	}
}

// The Explore web worker's WebFetch ignores the proxy settings altogether, so
// the dial check is the one that decides, on the real address.
func TestExploreWebWorkerFetchNeverUsesAProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://203.0.113.9:3128")
	t.Setenv("HTTPS_PROXY", "http://203.0.113.9:3128")
	r := NewExploreWebWorkerRegistry(ExploreWebWorkerConfig{})
	tool, ok := r.Get(ToolWebFetch)
	if !ok {
		t.Fatal("web işçisinde WebFetch yok")
	}
	wf, ok := tool.(*webFetchTool)
	if !ok {
		t.Fatalf("WebFetch beklenen türde değil: %T", tool)
	}
	if wf.proxy != nil {
		t.Fatal("web işçisinin WebFetch'i vekil kullanıyor")
	}
	for _, raw := range []string{"http://example.com/", "https://example.com/"} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		p, err := wf.client.Transport.(*http.Transport).Proxy(req)
		if err != nil || p != nil {
			t.Fatalf("%s: vekil seçildi: %v, %v", raw, p, err)
		}
	}
	// Direct, so an inward address is refused at the dial.
	input, _ := json.Marshal(map[string]any{"url": "http://127.0.0.1:9/"})
	res := wf.Execute(context.Background(), input)
	if !res.IsError || !strings.Contains(res.Output, "engellenen adres") {
		t.Fatalf("iç adres reddedilmedi: %s", res.Output)
	}
}
