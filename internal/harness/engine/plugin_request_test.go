package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H8.2-4, engine side: RequestPluginInstall exists only where
// Request.PluginRequest is set, in Build and BuildBridge alike, and nowhere
// else; its gate never opens a card of its own.

func pluginHost(person bool, asked *int) *tools.PluginRequestHost {
	return &tools.PluginRequestHost{
		Person:    person,
		Installed: func(context.Context) ([]tools.InstalledPlugin, error) { return nil, nil },
		Ask: func(context.Context, string, tools.PluginInstallCard) (tools.PluginInstallReply, error) {
			*asked++
			return tools.PluginInstallReply{Dismissed: true}, nil
		},
	}
}

func TestRequestPluginInstallOnlyWhereTheHostIsSet(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()
	var asked int
	base := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		Goals: &tools.GoalHost{SessionID: "chat-1"}}

	without, err := d.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := without.Registry.Get(tools.ToolRequestPluginInstall); ok {
		t.Fatal("registered with no PluginRequest")
	}
	if _, ok := without.Registry.Get(tools.ToolListAvailablePluginsToInstall); ok {
		t.Fatal("the listing is registered with no PluginRequest")
	}
	if strings.Contains(string(mustJSON(t, without.Registry.Schemas())), tools.ToolListAvailablePluginsToInstall) {
		t.Fatal("the schemas of a request with no host name the listing")
	}
	if strings.Contains(string(mustJSON(t, without.Registry.Schemas())), tools.ToolRequestPluginInstall) {
		t.Fatal("the schemas of a request with no host name the tool")
	}
	req := base
	req.PluginRequest = pluginHost(true, &asked)
	with, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := with.Registry.Get(tools.ToolRequestPluginInstall); !ok {
		t.Fatal("native Build did not register it")
	}
	if _, ok := with.Registry.Get(tools.ToolListAvailablePluginsToInstall); !ok {
		t.Fatal("native Build did not register the listing")
	}
	names := registryNames(with.Registry)
	if i, j := indexOf(names, tools.ToolListAvailablePluginsToInstall), indexOf(names, tools.ToolRequestPluginInstall); i < 0 || i+1 != j {
		t.Fatalf("the listing is not right before the request: %v", names)
	}
	var rest []string
	for _, n := range registryNames(with.Registry) {
		if n != tools.ToolRequestPluginInstall && n != tools.ToolListAvailablePluginsToInstall {
			rest = append(rest, n)
		}
	}
	if strings.Join(rest, ",") != strings.Join(registryNames(without.Registry), ",") {
		t.Fatalf("the rest of the list moved:\n%v\n%v", rest, registryNames(without.Registry))
	}
	// The same definition whoever reads the turn (N4).
	other := req
	other.PluginRequest = pluginHost(false, &asked)
	turn, err := d.Build(other)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(t, with.Registry.Schemas()), mustJSON(t, turn.Registry.Schemas())) {
		t.Fatal("the host's state moved the definitions")
	}

	// The bridge.
	bridgeBase := Request{SessionID: "chat-1", WorkDir: wd}
	plain, err := d.BuildBridge(bridgeBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Registry.Get(tools.ToolRequestPluginInstall); ok {
		t.Fatal("bridge registered it with no host")
	}
	bridgeReq := bridgeBase
	bridgeReq.PluginRequest = pluginHost(true, &asked)
	bridge, err := d.BuildBridge(bridgeReq)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get(tools.ToolRequestPluginInstall); !ok {
		t.Fatal("BuildBridge did not register it")
	}
	if _, ok := bridge.Registry.Get(tools.ToolListAvailablePluginsToInstall); !ok {
		t.Fatal("BuildBridge did not register the listing")
	}
	if _, ok := plain.Registry.Get(tools.ToolListAvailablePluginsToInstall); ok {
		t.Fatal("bridge registered the listing with no host")
	}
	if n, p := registryNames(bridge.Registry), registryNames(plain.Registry); len(n) != len(p)+2 {
		t.Fatalf("bridge list %d vs %d", len(n), len(p))
	}
}

func indexOf(list []string, name string) int {
	for i, n := range list {
		if n == name {
			return i
		}
	}
	return -1
}

// The listing reads in plan mode and with nobody reading the turn, with no
// card; the request itself is refused there.
func TestListingWorksInPlanModeWithoutACard(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	var asked int
	host := pluginHost(false, &asked)
	host.Marketplaces = func(context.Context) ([]tools.ListedMarketplace, error) {
		return []tools.ListedMarketplace{{ID: "m1", Name: "L", Plugins: []tools.ListedEntry{{Name: "p", Status: "kurulabilir"}}}}, nil
	}
	b, err := d.BuildBridge(Request{SessionID: "chat-1", WorkDir: t.TempDir(), PlanMode: true, PluginRequest: host})
	if err != nil {
		t.Fatal(err)
	}
	res := b.Registry.Dispatch(context.Background(), tools.Call{ID: "c", Name: tools.ToolListAvailablePluginsToInstall, Input: json.RawMessage(`{}`)})
	if res.IsError || !strings.Contains(res.Output, `"plugin":"p"`) || asked != 0 {
		t.Fatalf("listing in plan mode: %+v asked %d", res, asked)
	}
}

// A search worker, which inherits its parent's request, never has it.
func TestRequestPluginInstallIsStrippedFromAnExploreWorker(t *testing.T) {
	var asked int
	req := stripExploreRequest(Request{SessionID: "chat-1", PluginRequest: pluginHost(true, &asked)})
	if req.PluginRequest != nil {
		t.Fatal("the worker kept the host")
	}
}

// Plan mode keeps the tool in the list and refuses it, with no card.
func TestRequestPluginInstallRefusedInBridgePlanMode(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	var asked int
	b, err := d.BuildBridge(Request{SessionID: "chat-1", WorkDir: t.TempDir(), PlanMode: true, PluginRequest: pluginHost(true, &asked)})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Registry.Get(tools.ToolRequestPluginInstall); !ok {
		t.Fatal("plan mode moved the tool list")
	}
	res := b.Registry.Dispatch(context.Background(), tools.Call{ID: "c", Name: tools.ToolRequestPluginInstall,
		Input: json.RawMessage(`{"source":"https://github.com/acme/tools.git","reason":"r"}`)})
	if !res.IsError || asked != 0 || !strings.Contains(res.Output, "plan") {
		t.Fatalf("plan mode: %+v asked %d", res, asked)
	}
}

// No approval mode, grant or pre-approval changes anything: the gate passes
// the call with no card of its own, the tool's card is the only one, and a
// session without the host treats the tool as the unknown write tool.
func TestRequestPluginInstallThroughTheGateInEveryMode(t *testing.T) {
	const call = `{"source":"https://github.com/acme/tools.git","reason":"r"}`
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
		gateCards := 0
		d.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
			gateCards++
			return approval.DecisionAlways, nil
		})
		var asked int
		b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: mode,
			PreApproved: []string{tools.ToolRequestPluginInstall, tools.ToolRequestPluginInstall + ":*"}, PluginRequest: pluginHost(true, &asked)})
		if err != nil {
			t.Fatal(err)
		}
		c := tools.Call{ID: "c", Name: tools.ToolRequestPluginInstall, Input: json.RawMessage(call)}
		if out := b.Gate.Evaluate(context.Background(), "chat-1", "ap", c); !out.Allowed || gateCards != 0 {
			t.Fatalf("%q: the gate asked or refused: %+v", mode, out)
		}
		if res := b.Registry.Dispatch(context.Background(), c); res.IsError || asked != 1 {
			t.Fatalf("%q: %+v asked %d", mode, res, asked)
		}
		if grants := b.Gate.SessionGrants(); len(grants) != 0 {
			t.Fatalf("%q: a grant was left: %v", mode, grants)
		}
	}
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	plain, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, asks := plain.Gate.WouldAsk(tools.Call{Name: tools.ToolRequestPluginInstall, Input: json.RawMessage(call)}); !asks {
		t.Fatal("a gate without the host passes the tool")
	}
}
