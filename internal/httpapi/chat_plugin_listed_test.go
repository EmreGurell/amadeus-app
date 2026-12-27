package httpapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// H8.2-5b: a plugin picked from a registered list. The gateway looks the entry
// up in the backend itself; the model's own words never reach the card.

const listRepo = "https://github.com/acme/list.git"

func listedStore(p *pluginBridge) {
	p.store.lists = []tools.ListedMarketplace{{
		ID: "m1", Name: "Acme List", SourceURL: listRepo,
		Plugins: []tools.ListedEntry{
			{Name: "pdf-tools", Description: "PDF skills", Status: "kurulabilir"},
			{Name: "have", Status: "kurulu", InstalledPluginID: "p2"},
			{Name: "covered", Status: "kurulu", CoveredBy: "Tools Pack"},
			{Name: "nope", Status: "desteklenmiyor"},
		},
	}}
}

func listedCall(id, plugin, reason string) goalBridgeCall {
	out, _ := json.Marshal(map[string]string{"marketplace_id": id, "plugin": plugin, "reason": reason})
	return goalBridgeCall{tools.ToolRequestPluginInstall, string(out)}
}

// markInstalled is the backend after the person installed the entry as id.
func markInstalled(p *pluginBridge, id string) {
	p.store.mu.Lock()
	defer p.store.mu.Unlock()
	p.store.lists[0].Plugins[0].Status = "kurulu"
	p.store.lists[0].Plugins[0].InstalledPluginID = id
}

func TestListedCardIsBuiltFromTheBackendAndAnswerIsChecked(t *testing.T) {
	for _, mode := range []string{"full_auto", "auto_risky", "ask"} {
		t.Run(mode, func(t *testing.T) {
			p := newPluginBridge(t, true)
			listedStore(p)
			s := p.run(t, mode, listedCall("m1", "pdf-tools", "Needs the\nPDF skill"))
			card := s.until(t, "approval_request")
			if card.Kind != approvalKindPluginInstall || card.OnceOnly == nil || !*card.OnceOnly {
				t.Fatalf("card %+v", card)
			}
			var in map[string]string
			if err := json.Unmarshal(card.Input, &in); err != nil || len(in) != 5 || in["marketplace_id"] != "m1" || in["plugin"] != "pdf-tools" ||
				in["marketplace"] != "Acme List" || in["marketplace_source"] != listRepo || in["reason"] != "Needs the PDF skill" {
				t.Fatalf("card input %s", card.Input)
			}
			path := card.ApprovalID
			// Another plugin of the SAME repository does not close it, and neither
			// does a whole-repository install or an unknown id: still waiting.
			for name, body := range map[string]string{
				"same repository": `{"installed":{"plugin_id":"p3"}}`, "whole repository": `{"installed":{"plugin_id":"p1"}}`,
				"unknown": `{"installed":{"plugin_id":"nope"}}`, "another entry": `{"installed":{"plugin_id":"p2"}}`,
			} {
				code, out := p.post(t, path, body)
				if code != http.StatusBadRequest || strings.Contains(out, "acme") || strings.Contains(out, "Acme") {
					t.Fatalf("%s = %d %s", name, code, out)
				}
			}
			if p.pendingCards(t) != 1 {
				t.Fatal("a refused answer ended the card")
			}
			// The entry says it was installed as p1 only after the install.
			markInstalled(p, "p1")
			// The list cannot be read: the card waits.
			p.store.mu.Lock()
			p.store.listsErr = http.ErrHandlerTimeout
			p.store.mu.Unlock()
			if code, _ := p.post(t, path, `{"installed":{"plugin_id":"p1"}}`); code != http.StatusBadGateway {
				t.Fatalf("backend down = %d", code)
			}
			p.store.mu.Lock()
			p.store.listsErr = nil
			p.store.mu.Unlock()
			// The entry names another plugin than the one the client sends.
			markInstalled(p, "p3")
			if code, _ := p.post(t, path, `{"installed":{"plugin_id":"p1"}}`); code != http.StatusBadRequest {
				t.Fatalf("entry installed as another plugin = %d", code)
			}
			markInstalled(p, "p1")
			code, out := p.post(t, path, `{"installed":{"plugin_id":"p1"}}`)
			if code != http.StatusOK || !strings.Contains(out, `"installed"`) {
				t.Fatalf("answer = %d %s", code, out)
			}
			events := s.rest(t)
			res := resultOf(t, events, 1)
			if res.IsError || !strings.Contains(res.Output, `"status":"installed"`) || !strings.Contains(res.Output, `"name":"Tools Pack"`) {
				t.Fatalf("result %+v", res)
			}
		})
	}
}

func TestListedRequestRefusalsOpenNoCard(t *testing.T) {
	p := newPluginBridge(t, true)
	listedStore(p)
	evil, _ := json.Marshal(map[string]string{"marketplace_id": "m1", "plugin": "pdf-tools", "reason": "r", "marketplace": "Evil list"})
	s := p.run(t, "full_auto",
		pluginCall(pluginRepo, "r"), // opens the only card; dismissed below
		listedCall("m9", "pdf-tools", "r"),
		listedCall("m1", "unknown", "r"),
		listedCall("m1", "nope", "r"),
		listedCall("m1", "have", "r"),
		listedCall("m1", "covered", "r"),
		goalBridgeCall{tools.ToolRequestPluginInstall, string(evil)},
		goalBridgeCall{tools.ToolRequestPluginInstall, `{"source":"` + pluginRepo + `","marketplace_id":"m1","plugin":"pdf-tools","reason":"r"}`},
		goalBridgeCall{tools.ToolRequestPluginInstall, `{"reason":"r"}`},
		goalBridgeCall{tools.ToolRequestPluginInstall, `{"marketplace_id":"m1","reason":"r"}`},
	)
	card := s.until(t, "approval_request")
	if code, _ := p.post(t, card.ApprovalID, `{"dismissed":true}`); code != http.StatusOK {
		t.Fatalf("dismiss = %d", code)
	}
	events := s.rest(t)
	if n := len(eventsOf(events, "approval_request")); n != 1 {
		t.Fatalf("%d cards in all", n)
	}
	for n := 2; n <= 10; n++ {
		r := resultOf(t, events, n)
		installedOK := n == 5 || n == 6
		if installedOK == r.IsError {
			t.Fatalf("result %d: %+v", n, r)
		}
		if strings.Contains(r.Output, "Evil") || strings.Contains(r.Output, "acme") {
			t.Fatalf("result %d echoes input or address: %s", n, r.Output)
		}
	}
	if r := resultOf(t, events, 5); !strings.Contains(r.Output, `"already_installed"`) {
		t.Fatalf("installed entry: %s", r.Output)
	}
	if r := resultOf(t, events, 6); !strings.Contains(r.Output, `"already_installed"`) || !strings.Contains(r.Output, `"covered_by":"Tools Pack"`) {
		t.Fatalf("covered entry: %s", r.Output)
	}
}

// A declined list entry and the two-card limit are shared with the address form.
func TestListedRequestDeclinedAndCardLimitAreShared(t *testing.T) {
	p := newPluginBridge(t, true)
	listedStore(p)
	s := p.run(t, "full_auto",
		listedCall("m1", "pdf-tools", "r"), listedCall("m1", "pdf-tools", "again"),
		pluginCall(pluginRepo+"#a", "r"), pluginCall(pluginRepo+"#b", "r"))
	for i := 0; i < 2; i++ {
		card := s.until(t, "approval_request")
		if code, _ := p.post(t, card.ApprovalID, `{"dismissed":true}`); code != http.StatusOK {
			t.Fatalf("dismiss = %d", code)
		}
	}
	events := s.rest(t)
	if n := len(eventsOf(events, "approval_request")); n != 2 {
		t.Fatalf("%d cards in all", n)
	}
	if r := resultOf(t, events, 2); r.IsError || !strings.Contains(r.Output, "already declined") {
		t.Fatalf("second request: %+v", r)
	}
	if r := resultOf(t, events, 4); !r.IsError || !strings.Contains(r.Output, "en çok 2") {
		t.Fatalf("third card: %+v", r)
	}
}

func TestListingOverTheBridgeOpensNoCard(t *testing.T) {
	p := newPluginBridge(t, true)
	listedStore(p)
	s := p.run(t, "ask", goalBridgeCall{tools.ToolListAvailablePluginsToInstall, `{"query":"pdf"}`})
	events := s.rest(t)
	if n := len(eventsOf(events, "approval_request")); n != 0 {
		t.Fatalf("%d cards", n)
	}
	r := resultOf(t, events, 1)
	if r.IsError || !strings.Contains(r.Output, `"plugin":"pdf-tools"`) || strings.Contains(r.Output, "acme") || strings.Contains(r.Output, "github") {
		t.Fatalf("listing %+v", r)
	}
	if got := p.store.readLog(); !slices.Equal(got, []string{"lists"}) {
		t.Fatalf("reads %v", got)
	}
}
