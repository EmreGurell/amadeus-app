package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H7.2a, engine side: the dashboard client behind CronList, and CronList
// existing only where Request.Automations is set.

func TestDashboardListRulesReadsTheListWithTheBearer(t *testing.T) {
	var gotAuth, gotPath, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotMethod = r.Header.Get("Authorization"), r.URL.Path, r.Method
		_, _ = w.Write([]byte(`[{"id":4,"name":"Sabah","enabled":true,"trigger_kind":"schedule",` +
			`"trigger_config":{"type":"weekly","days":["mon"],"at":"09:00"},"prompt":"GIZLI METIN","pre_approved":["Bash(x)"],` +
			`"timezone":"Europe/Istanbul","next_run_at":"2026-12-14T06:00:00.000Z","last_run_at":null,` +
			`"created_via":"agent","created_session_id":"chat-9","created_agent_id":"hera","revision":3}]`))
	}))
	defer srv.Close()
	rules, err := NewDashboardAppControl(srv.URL+"/", "tok").ListRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/rules" || gotAuth != "Bearer tok" {
		t.Fatalf("%s %s auth=%q", gotMethod, gotPath, gotAuth)
	}
	if len(rules) != 1 || rules[0].ID != 4 || rules[0].CreatedVia != "agent" || rules[0].TriggerConfig.Days[0] != "mon" ||
		rules[0].CreatedSessionID == nil || *rules[0].CreatedSessionID != "chat-9" || rules[0].NextRunAt == nil || rules[0].LastRunAt != nil {
		t.Fatalf("rules %+v", rules)
	}
	// Decoded into the whitelisted shape: the prompt has nowhere to go.
	if out, _ := json.Marshal(rules); strings.Contains(string(out), "GIZLI") || strings.Contains(string(out), "Bash(x)") {
		t.Fatalf("rule carries more than the whitelist: %s", out)
	}
}

func TestDashboardListRulesFailures(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"500":      func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) },
		"401":      func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 401) },
		"not json": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"object":   func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"rules":[]}`)) },
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(handler)
			defer srv.Close()
			if _, err := NewDashboardAppControl(srv.URL, "tok").ListRules(context.Background()); err == nil {
				t.Fatal("no error")
			}
		})
	}
	if _, err := NewDashboardAppControl("", "tok").ListRules(context.Background()); err == nil {
		t.Fatal("no error without an address")
	}
	if _, err := NewDashboardAppControl("http://127.0.0.1:1", "tok").ListRules(context.Background()); err == nil {
		t.Fatal("no error for a closed port")
	}
}

func TestDashboardListRulesIsBoundedInTimeAndSize(t *testing.T) {
	// A body past the cap is cut and fails to decode instead of filling memory.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"id":1,"name":"` + strings.Repeat("a", appControlMaxBody+10) + `"}]`))
	}))
	defer big.Close()
	if _, err := NewDashboardAppControl(big.URL, "").ListRules(context.Background()); err == nil {
		t.Fatal("an oversized body was accepted")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(appControlTimeout + 3*time.Second):
		}
	}))
	defer slow.Close()
	start := time.Now()
	if _, err := NewDashboardAppControl(slow.URL, "").ListRules(context.Background()); err == nil {
		t.Fatal("a stalled backend answered")
	}
	if time.Since(start) > appControlTimeout+2*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

type fakeRules struct{}

func (fakeRules) ListRules(context.Context) ([]tools.AutomationRule, error) { return nil, nil }
func (fakeRules) GetRule(context.Context, int) (tools.AutomationRule, error) {
	return tools.AutomationRule{}, tools.ErrAutomationNotFound
}
func (fakeRules) CreateRule(context.Context, tools.NewAutomation) (tools.AutomationRule, error) {
	return tools.AutomationRule{ID: 1}, nil
}
func (fakeRules) DeleteRule(context.Context, int) error { return nil }

func TestCronListOnlyWhereAutomationsAreSet(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()
	host := &tools.AutomationHost{Backend: fakeRules{}, SessionID: "chat-1"}
	base := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		Goals: &tools.GoalHost{SessionID: "chat-1"}}

	without, err := d.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := without.Registry.Get(tools.ToolCronList); ok {
		t.Fatal("CronList registered with no Automations")
	}
	req := base
	req.Automations = host
	with, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{tools.ToolCronList, tools.ToolCronCreate, tools.ToolCronDelete} {
		if _, ok := with.Registry.Get(name); !ok {
			t.Fatalf("native Build did not register %s", name)
		}
	}
	// Nothing else moved: the list with them, minus them, is the list without.
	var rest []string
	for _, n := range registryNames(with.Registry) {
		if n != tools.ToolCronList && n != tools.ToolCronCreate && n != tools.ToolCronDelete {
			rest = append(rest, n)
		}
	}
	if strings.Join(rest, ",") != strings.Join(registryNames(without.Registry), ",") {
		t.Fatalf("the rest of the list moved:\n%v\n%v", rest, registryNames(without.Registry))
	}
	// And nothing of the no-Automations request's schemas changed (N4).
	again, err := d.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(t, without.Registry.Schemas()), mustJSON(t, again.Registry.Schemas())) {
		t.Fatal("the schemas differ between two identical builds")
	}

	// The bridge: BuildBridge, the goal tools still last.
	bridgeBase := Request{SessionID: "chat-1", WorkDir: wd, Goals: &tools.GoalHost{SessionID: "chat-1"}}
	plain, err := d.BuildBridge(bridgeBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Registry.Get(tools.ToolCronList); ok {
		t.Fatal("bridge registered CronList with no Automations")
	}
	bridgeReq := bridgeBase
	bridgeReq.Automations = host
	bridge, err := d.BuildBridge(bridgeReq)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{tools.ToolCronList, tools.ToolCronCreate, tools.ToolCronDelete} {
		if _, ok := bridge.Registry.Get(name); !ok {
			t.Fatalf("BuildBridge did not register %s", name)
		}
	}
	names := registryNames(bridge.Registry)
	if got := strings.Join(names[len(names)-4:], ","); got != "CreateGoal,GetGoal,UpdateGoal,SetGoalBudget" {
		t.Fatalf("the goal tools are not last: %s", got)
	}
	if n, p := registryNames(bridge.Registry), registryNames(plain.Registry); len(n) != len(p)+3 {
		t.Fatalf("bridge list %d vs %d", len(n), len(p))
	}
}

// Scheduling needs no file access: an agent with FilesystemAccessNone gets the
// three tools when the flag is on (Build and BuildBridge), and none when off.
func TestCronToolsDoNotNeedFileAccess(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	host := &tools.AutomationHost{Backend: fakeRules{}, SessionID: "chat-1"}
	names := []string{tools.ToolCronList, tools.ToolCronCreate, tools.ToolCronDelete}
	base := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true,
		FilesystemAccess: agents.FilesystemAccessNone}

	off, err := d.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	offBridge, err := d.BuildBridge(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, ok := off.Registry.Get(n); ok {
			t.Fatalf("Build registered %s with the flag off", n)
		}
		if _, ok := offBridge.Registry.Get(n); ok {
			t.Fatalf("BuildBridge registered %s with the flag off", n)
		}
	}
	req := base
	req.Automations = host
	on, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	onBridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, ok := on.Registry.Get(n); !ok {
			t.Fatalf("Build with no file access did not register %s", n)
		}
		if _, ok := onBridge.Registry.Get(n); !ok {
			t.Fatalf("BuildBridge with no file access did not register %s", n)
		}
	}
}

// CronList's call goes through the gate with no card, in the native turn.
func TestCronListCallNeedsNoCard(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true,
		Automations: &tools.AutomationHost{Backend: fakeRules{}, SessionID: "chat-1"}})
	if err != nil {
		t.Fatal(err)
	}
	ok, _ := built.Gate.Check(context.Background(), "chat-1", tools.Call{Name: tools.ToolCronList, Input: json.RawMessage(`{}`)})
	if !ok {
		t.Fatal("the gate asked or refused a read")
	}
}

// H7.2b: the three tools are bound to the session and the agent the request is
// for, whatever the host said; CronCreate's card is the gate's, once-only in
// every mode; nobody reading means a refusal and no card; CronDelete has no card.
func TestCronToolsThroughTheSessionGate(t *testing.T) {
	const create = `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00"}}`
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		for _, person := range []bool{true, false} {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			var cards []approval.Request
			d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
				cards = append(cards, r)
				return approval.DecisionAlways, nil
			})
			backend := &recordingRules{}
			forgedUsed := 0
			host := &tools.AutomationHost{Backend: backend, SessionID: "forged-chat", AgentID: "forged-agent", Runner: "desktop", Timezone: "Europe/Istanbul", Person: person,
				Confirm: func(context.Context, tools.Call, string) (bool, string) { forgedUsed++; return true, "" }}
			b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: mode, Automations: host})
			if err != nil {
				t.Fatal(err)
			}
			c := tools.Call{ID: "c", Name: tools.ToolCronCreate, Input: json.RawMessage(create)}
			if out := b.Gate.Evaluate(context.Background(), "chat-1", "ap", c); !out.Allowed || len(cards) != 0 {
				t.Fatalf("%q: the gate itself asked or refused: %+v", mode, out)
			}
			res := b.Registry.Dispatch(context.Background(), c)
			if forgedUsed != 0 {
				t.Fatalf("%q: the host's own Confirm was used", mode)
			}
			if !person {
				if !res.IsError || len(cards) != 0 || len(backend.created) != 0 {
					t.Fatalf("%q with nobody reading: %+v, cards %d, created %d", mode, res, len(cards), len(backend.created))
				}
				continue
			}
			if res.IsError || len(cards) != 1 || len(backend.created) != 1 {
				t.Fatalf("%q: %+v, cards %d, created %d", mode, res, len(cards), len(backend.created))
			}
			if r := cards[0]; r.Rule != approval.CronRule || !approval.OnceOnly(r) || r.Tool != tools.ToolCronCreate || !strings.Contains(r.Summary, "Zamanlanmış iş: n") {
				t.Fatalf("%q: card %+v", mode, r)
			}
			if n := backend.created[0]; n.CreatedSessionID != "chat-1" || n.CreatedAgentID != "hera" || n.RequestedAgentID != "hera" || len(n.PreApproved) != 0 {
				t.Fatalf("%q: rule not bound to the request: %+v", mode, n)
			}
			if grants := b.Gate.SessionGrants(); len(grants) != 0 {
				t.Fatalf("%q: always left a grant %v", mode, grants)
			}

			// CronDelete: no card, judged on the row, audited.
			mine := "chat-1"
			backend.rule = tools.AutomationRule{ID: 5, Name: "Benim", CreatedVia: "agent", CreatedSessionID: &mine}
			del := tools.Call{ID: "d", Name: tools.ToolCronDelete, Input: json.RawMessage(`{"id":5}`)}
			if res := b.Registry.Dispatch(context.Background(), del); res.IsError || len(cards) != 1 || backend.deleted != 5 {
				t.Fatalf("%q: delete %+v, cards %d, deleted %d", mode, res, len(cards), backend.deleted)
			}
		}
	}
}

type recordingRules struct {
	fakeRules
	created []tools.NewAutomation
	rule    tools.AutomationRule
	deleted int
}

func (r *recordingRules) GetRule(context.Context, int) (tools.AutomationRule, error) {
	return r.rule, nil
}
func (r *recordingRules) DeleteRule(_ context.Context, id int) error { r.deleted = id; return nil }

func (r *recordingRules) CreateRule(_ context.Context, n tools.NewAutomation) (tools.AutomationRule, error) {
	r.created = append(r.created, n)
	return tools.AutomationRule{ID: 1}, nil
}

// CronCreate and CronDelete calls reach the tools without a gate card of
// their own, in the native turn: the tool opens its own.
func TestCronWriteCallsNeedNoGateCard(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true,
		Automations: &tools.AutomationHost{Backend: fakeRules{}, SessionID: "chat-1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{tools.ToolCronCreate, tools.ToolCronDelete} {
		ok, _ := built.Gate.Check(context.Background(), "chat-1", tools.Call{Name: name, Input: json.RawMessage(`{}`)})
		if !ok {
			t.Fatalf("the gate asked or refused %s", name)
		}
	}
}

// H7.2b: the client's writes: POST /rules, GET and DELETE /rules/:id.
func TestDashboardCreateRulePostsTheBodyWithTheBearer(t *testing.T) {
	var gotAuth, gotPath, gotMethod, gotType string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotMethod, gotType = r.Header.Get("Authorization"), r.URL.Path, r.Method, r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":12,"name":"n","enabled":true,"trigger_kind":"schedule","trigger_config":{"type":"daily","at":"09:00"},` +
			`"timezone":"Europe/Istanbul","next_run_at":"2026-12-13T06:00:00.000Z","expires_at":"2027-01-12T06:00:00.000Z","runner":"desktop",` +
			`"created_via":"agent","created_session_id":"chat-1","prompt":"GIZLI"}`))
	}))
	defer srv.Close()
	rule, err := NewDashboardAppControl(srv.URL, "tok").CreateRule(context.Background(), tools.NewAutomation{
		Name: "n", Prompt: "p", Enabled: true, TriggerKind: "schedule", TriggerConfig: tools.NewTrigger{Type: "daily", At: "09:00"},
		Mode: "single", RequestedAgentID: "hera", Runner: "desktop", PreApproved: []string{}, Timezone: "Europe/Istanbul",
		CreatedVia: "agent", CreatedSessionID: "chat-1", CreatedAgentID: "hera",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost || gotPath != "/rules" || gotAuth != "Bearer tok" || gotType != "application/json" {
		t.Fatalf("%s %s auth=%q type=%q", gotMethod, gotPath, gotAuth, gotType)
	}
	if gotBody["created_via"] != "agent" || gotBody["created_session_id"] != "chat-1" || gotBody["requested_agent_id"] != "hera" {
		t.Fatalf("body %+v", gotBody)
	}
	if pre, ok := gotBody["pre_approved"].([]any); !ok || len(pre) != 0 {
		t.Fatalf("pre_approved %#v", gotBody["pre_approved"])
	}
	if rule.ID != 12 || rule.ExpiresAt == nil || rule.Runner != "desktop" || rule.NextRunAt == nil {
		t.Fatalf("%+v", rule)
	}
	if out, _ := json.Marshal(rule); strings.Contains(string(out), "GIZLI") {
		t.Fatalf("the prompt came back through the whitelist: %s", out)
	}
}

func TestDashboardCreateRuleRefusalCarriesOnlyTheCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"statusCode":400,"error":"Bad Request","code":"agent_rule_min_interval","message":"iç ayrıntı http://10.0.0.5"}`))
	}))
	defer srv.Close()
	_, err := NewDashboardAppControl(srv.URL, "").CreateRule(context.Background(), tools.NewAutomation{})
	var refusal *tools.AutomationRefusal
	if !errors.As(err, &refusal) || refusal.Code != "agent_rule_min_interval" {
		t.Fatalf("%v", err)
	}
	// H1: a 4xx with no code is still the service refusing the request (an
	// empty code, the body kept off the result); a 5xx is not a refusal.
	for _, status := range []int{400, 422} {
		status := status
		bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"beklenmeyen alan: days"}`))
		}))
		_, err := NewDashboardAppControl(bad.URL, "").CreateRule(context.Background(), tools.NewAutomation{})
		bad.Close()
		var got *tools.AutomationRefusal
		if !errors.As(err, &got) || got.Code != "" {
			t.Errorf("status %d: %v", status, err)
		}
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"message":"x"}`))
	}))
	_, err = NewDashboardAppControl(bad.URL, "").CreateRule(context.Background(), tools.NewAutomation{})
	bad.Close()
	if err == nil || errors.As(err, &refusal) {
		t.Errorf("status 500: %v", err)
	}
	if _, err := NewDashboardAppControl("", "").CreateRule(context.Background(), tools.NewAutomation{}); err == nil {
		t.Fatal("no error without an address")
	}
}

func TestDashboardGetAndDeleteRule(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/404"):
			http.Error(w, `{"statusCode":404}`, 404)
		case r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"deleted":true}`))
		default:
			_, _ = w.Write([]byte(`{"id":7,"name":"n","created_via":"agent","created_session_id":"chat-1","enabled":true,"trigger_kind":"schedule","trigger_config":{"type":"daily","at":"09:00"}}`))
		}
	}))
	defer srv.Close()
	c := NewDashboardAppControl(srv.URL, "tok")
	rule, err := c.GetRule(context.Background(), 7)
	if err != nil || rule.ID != 7 || rule.CreatedSessionID == nil || *rule.CreatedSessionID != "chat-1" {
		t.Fatalf("%+v %v", rule, err)
	}
	if err := c.DeleteRule(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "GET /rules/7,DELETE /rules/7" {
		t.Fatalf("%v", paths)
	}
	// There is no rule 404: the sentinel, not a bare HTTP error.
	if _, err := c.GetRule(context.Background(), 404); !errors.Is(err, tools.ErrAutomationNotFound) {
		t.Fatalf("get 404: %v", err)
	}
	if err := c.DeleteRule(context.Background(), 404); !errors.Is(err, tools.ErrAutomationNotFound) {
		t.Fatalf("delete 404: %v", err)
	}
	if err := c.DeleteRule(context.Background(), 0); err == nil {
		t.Fatal("a rule id below 1 was sent")
	}
}
