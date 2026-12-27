package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/tools"
)

// H8.2-4: the gateway's reads of the plugin store are the two GETs and
// nothing else; what it decodes is a whitelist.
func TestDashboardAppControlPluginReads(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.EscapedPath())
		mu.Unlock()
		switch r.URL.EscapedPath() {
		case "/plugins":
			_, _ = w.Write([]byte(`[{"id":"p1","name":"Tools","description":"SECRET-DESC","version":"1.0.0","source":"x (sub)","source_url":"https://github.com/acme/tools.git","source_ref":"main","source_subdir":null,"active":true,"skill_count":2}]`))
		case "/plugins/p1/summary":
			_, _ = w.Write([]byte(`{"id":"p1","name":"Tools","active":true,"source_url":"https://github.com/acme/tools.git","source_ref":"main","source_subdir":null,"description":"SECRET-DESC","skills":[{"id":"s1","name":"pdf","kind":"skill","assigned_to":["hera"],"content":"SECRET-BODY"}]}`))
		case "/plugins/a%2Fb/summary":
			http.NotFound(w, r)
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	c := NewDashboardAppControl(srv.URL, "tok")
	var backend tools.PluginBackend = c

	list, err := backend.ListPlugins(context.Background())
	if err != nil || len(list) != 1 || list[0].ID != "p1" || list[0].SourceURL != "https://github.com/acme/tools.git" || list[0].SourceRef == nil || *list[0].SourceRef != "main" || list[0].SourceSubdir != nil {
		t.Fatalf("list %+v %v", list, err)
	}
	if list[0].Key() != (tools.PluginSource{URL: "https://github.com/acme/tools.git", Ref: "main"}).Key() {
		t.Fatal("the stored origin does not key like a card's source")
	}
	sum, err := backend.PluginSummary(context.Background(), "p1")
	if err != nil || len(sum.Skills) != 1 || sum.Skills[0].AssignedTo[0] != "hera" || sum.Key() != list[0].Key() {
		t.Fatalf("summary %+v %v", sum, err)
	}
	if _, err := backend.PluginSummary(context.Background(), "a/b"); !errors.Is(err, tools.ErrPluginNotFound) {
		t.Fatalf("missing plugin = %v", err)
	}
	if _, err := backend.PluginSummary(context.Background(), "other"); err == nil || errors.Is(err, tools.ErrPluginNotFound) || strings.Contains(err.Error(), "boom") {
		t.Fatalf("server error = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range seen {
		if !strings.HasPrefix(s, "GET /plugins") || strings.Contains(s, "inspect") || strings.Contains(s, "install") {
			t.Fatalf("request %q", s)
		}
	}
	// The unreachable store is an error, not an empty list.
	if _, err := NewDashboardAppControl("http://127.0.0.1:1", "").ListPlugins(context.Background()); err == nil {
		t.Fatal("no error from an unreachable store")
	}
}

// H8.2-5b: the saved lists are one GET, decoded into a whitelist; reading
// refreshes nothing.
func TestDashboardAppControlListMarketplaces(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.EscapedPath())
		if r.URL.EscapedPath() != "/plugins/marketplaces" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"m1","name":"Acme","source":"https://github.com/acme/list.git (lists/one)","source_url":"https://github.com/acme/list.git","source_ref":"main","source_subdir":"lists/one","commit":"abc1234","plugin_count":3,"plugins":[` +
			`{"name":"pdf","description":"PDF","version":"1.0","status":"kurulabilir","extras":[{"kind":"hook","detail":"SECRET-EXTRA"}]},` +
			`{"name":"have","description":"","version":null,"status":"kurulu","installed_plugin_id":"p1"},` +
			`{"name":"cov","description":"","version":null,"status":"kurulu","covered_by":"Other"},` +
			`{"name":"npm","description":"","version":null,"status":"desteklenmiyor","reason":"npm"}]}]`))
	}))
	defer srv.Close()
	var backend tools.PluginBackend = NewDashboardAppControl(srv.URL, "tok")
	lists, err := backend.ListMarketplaces(context.Background())
	if err != nil || len(lists) != 1 || lists[0].ID != "m1" || lists[0].Name != "Acme" || len(lists[0].Plugins) != 4 {
		t.Fatalf("lists %+v %v", lists, err)
	}
	if got := lists[0].Source(); got != "https://github.com/acme/list.git#main:lists/one" {
		t.Fatalf("source %q", got)
	}
	e := lists[0].Plugins
	if e[0].Status != "kurulabilir" || e[0].Version == nil || e[1].InstalledPluginID != "p1" || !e[1].Installed() || e[2].CoveredBy != "Other" || !e[2].Installed() || e[3].Installed() {
		t.Fatalf("entries %+v", e)
	}
	if len(methods) != 1 || methods[0] != "GET /plugins/marketplaces" {
		t.Fatalf("requests %v", methods)
	}
	if _, err := NewDashboardAppControl("http://127.0.0.1:1", "").ListMarketplaces(context.Background()); err == nil {
		t.Fatal("no error from an unreachable store")
	}
}
