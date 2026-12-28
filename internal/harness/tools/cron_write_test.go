package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// H7.2b: CronCreate and CronDelete, the tools that write schedules.

func (f *fakeAutomations) CreateRule(_ context.Context, n NewAutomation) (AutomationRule, error) {
	f.created = append(f.created, n)
	if f.createErr != nil {
		return AutomationRule{}, f.createErr
	}
	next := "2026-12-13T06:00:00.000Z"
	exp := "2027-01-12T05:00:00.000Z"
	return AutomationRule{
		ID: 100 + len(f.created), Name: n.Name, Enabled: true, TriggerKind: n.TriggerKind,
		TriggerConfig: AutomationTrigger{Type: n.TriggerConfig.Type, EveryMinutes: n.TriggerConfig.EveryMinutes, At: n.TriggerConfig.At, Days: n.TriggerConfig.Days},
		Timezone:      n.Timezone, NextRunAt: &next, ExpiresAt: &exp, Runner: n.Runner, CreatedVia: "agent",
		DeliversTo: firstNonEmpty(f.deliversTo, n.DeliverTo),
	}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (f *fakeAutomations) GetRule(_ context.Context, id int) (AutomationRule, error) {
	f.gets++
	if f.getErr != nil {
		return AutomationRule{}, f.getErr
	}
	for _, r := range f.rules {
		if r.ID == id {
			return r, nil
		}
	}
	return AutomationRule{}, ErrAutomationNotFound
}

func (f *fakeAutomations) DeleteRule(_ context.Context, id int) error {
	f.deleted = append(f.deleted, id)
	return f.deleteErr
}

type cronRig struct {
	backend *fakeAutomations
	host    *AutomationHost
	cards   []goalCard
	answer  bool
	notices []Notice
	audits  []string
}

func newCronRig(rules ...AutomationRule) *cronRig {
	r := &cronRig{backend: &fakeAutomations{rules: rules}, answer: true}
	r.host = &AutomationHost{
		Backend: r.backend, SessionID: "chat-a", AgentID: "hera", Runner: "desktop", Timezone: "Europe/Istanbul", Person: true,
		Confirm: func(ctx context.Context, call Call, summary string) (bool, string) {
			r.cards = append(r.cards, goalCard{call, summary})
			if !r.answer {
				return false, "kullanıcı bu çağrıyı reddetti"
			}
			return true, ""
		},
		Audit:  func(call Call, summary, reason string) { r.audits = append(r.audits, call.Name+" "+reason+" "+summary) },
		Notice: func(_ context.Context, n Notice) error { r.notices = append(r.notices, n); return nil },
		Now:    func() time.Time { return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) },
	}
	return r
}

func (r *cronRig) tool(name string) Tool {
	for _, t := range NewCronTools(r.host) {
		if t.Name() == name {
			return t
		}
	}
	panic("no tool " + name)
}

func (r *cronRig) run(name, input string) Result {
	return r.tool(name).Execute(context.Background(), json.RawMessage(input))
}

const okCreate = `{"name":"Sabah özeti","prompt":"Gelen kutusunu özetle ve yaz.","schedule":{"type":"daily","at":"09:00"}}`

func TestCronToolsAreListCreateDeleteInThatOrder(t *testing.T) {
	var names []string
	for _, tool := range NewCronTools(newCronRig().host) {
		names = append(names, tool.Name())
	}
	if strings.Join(names, ",") != "CronList,CronCreate,CronDelete" {
		t.Fatalf("%v", names)
	}
}

func TestCronCreateAndDeleteAreWriteTier(t *testing.T) {
	r := newCronRig()
	for _, name := range []string{ToolCronCreate, ToolCronDelete} {
		if got := TierOf(r.tool(name)); got != TierWrite {
			t.Errorf("%s tier %s", name, got)
		}
		if IsReadOnly(r.tool(name)) {
			t.Errorf("%s reads as read-only", name)
		}
	}
	if !IsCronWriteTool(ToolCronCreate) || !IsCronWriteTool(ToolCronDelete) || IsCronWriteTool(ToolCronList) {
		t.Fatal("IsCronWriteTool")
	}
}

func TestCronCreateDescriptionTellsWhenToCallAndWhatItDoes(t *testing.T) {
	d := newCronRig().tool(ToolCronCreate).Schema().Description
	for _, want := range []string{"explicitly", "ordinary", "WITHOUT", "card", "no cron expression"} {
		if !strings.Contains(strings.ToLower(d), strings.ToLower(want)) {
			t.Errorf("description lacks %q: %s", want, d)
		}
	}
	if strings.Contains(d, "—") {
		t.Error("a long dash in the description")
	}
}

func TestCronCreateApprovedSendsTheRuleTheDesignSays(t *testing.T) {
	r := newCronRig()
	res := r.run(ToolCronCreate, okCreate)
	if res.IsError {
		t.Fatalf("%+v", res)
	}
	if len(r.cards) != 1 || len(r.backend.created) != 1 {
		t.Fatalf("cards %d, created %d", len(r.cards), len(r.backend.created))
	}
	body, _ := json.Marshal(r.backend.created[0])
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name": "Sabah özeti", "prompt": "Gelen kutusunu özetle ve yaz.", "enabled": true, "trigger_kind": "schedule",
		"mode": "single", "requested_agent_id": "hera", "runner": "desktop", "timezone": "Europe/Istanbul",
		"created_via": "agent", "created_session_id": "chat-a", "created_agent_id": "hera",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	// Never anything the user did not see on the card, and no grants.
	pre, ok := got["pre_approved"].([]any)
	if !ok || len(pre) != 0 {
		t.Errorf("pre_approved %#v must be an empty list", got["pre_approved"])
	}
	for _, k := range []string{"sources", "delivery_targets", "project_id", "target_agent_id", "target_brand"} {
		if _, has := got[k]; has {
			t.Errorf("body carries %s", k)
		}
	}
	if cfg, _ := got["trigger_config"].(map[string]any); cfg["type"] != "daily" || cfg["at"] != "09:00" {
		t.Errorf("trigger_config %#v", got["trigger_config"])
	}
	var out struct {
		ID        int     `json:"id"`
		Name      string  `json:"name"`
		Schedule  string  `json:"schedule"`
		Timezone  string  `json:"timezone"`
		NextRunAt *string `json:"next_run_at"`
		RunsOn    string  `json:"runs_on"`
		ExpiresAt *string `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("%q: %v", res.Output, err)
	}
	if out.ID != 101 || out.Name != "Sabah özeti" || out.Schedule != "daily 09:00" || out.Timezone != "Europe/Istanbul" ||
		out.NextRunAt == nil || out.RunsOn != "desktop" || out.ExpiresAt == nil {
		t.Fatalf("%+v", out)
	}
}

func TestCronCreateTakesTheSessionOnlyFromTheHost(t *testing.T) {
	r := newCronRig()
	for _, field := range []string{"session_id", "created_session_id", "created_via", "pre_approved", "runner", "agent_id", "requested_agent_id", "sources"} {
		res := r.run(ToolCronCreate, `{"name":"x","prompt":"y","schedule":{"type":"daily","at":"09:00"},"`+field+`":"başka"}`)
		if !res.IsError {
			t.Errorf("%s accepted", field)
		}
	}
	if len(r.backend.created) != 0 || len(r.cards) != 0 {
		t.Fatal("something went out")
	}
}

func TestCronCreateRefusedOnTheCardSendsNothing(t *testing.T) {
	r := newCronRig()
	r.answer = false
	res := r.run(ToolCronCreate, okCreate)
	if !res.IsError || res.Code != CodeApprovalDenied {
		t.Fatalf("%+v", res)
	}
	if !strings.Contains(res.Output, "kullanıcı zamanlanmış işi onaylamadı; iş kurulmadı") {
		t.Fatalf("%q", res.Output)
	}
	if len(r.backend.created) != 0 || len(r.notices) != 0 {
		t.Fatal("a refused card still created or told")
	}
}

func TestCronCreateWithNobodyToAnswerRefusesBeforeAnyCard(t *testing.T) {
	r := newCronRig()
	r.host.Confirm = nil
	r.host.Person = false
	res := r.run(ToolCronCreate, okCreate)
	if !res.IsError || !strings.Contains(res.Output, "kullanıcı yok") {
		t.Fatalf("%+v", res)
	}
	if len(r.backend.created) != 0 {
		t.Fatal("created without a person")
	}
}

func TestCronCreateCardCarriesEverythingThePersonDecidesOn(t *testing.T) {
	r := newCronRig()
	long := strings.Repeat("Satır bir.\nSatır iki. ", 150)
	if len([]rune(long)) > 4000 {
		long = string([]rune(long)[:3990])
	}
	long = strings.TrimSpace(long)
	in, _ := json.Marshal(map[string]any{"name": "Rapor", "prompt": long, "schedule": map[string]any{"type": "weekly", "days": []string{"thu", "mon"}, "at": "18:30"}})
	if res := r.run(ToolCronCreate, string(in)); res.IsError {
		t.Fatalf("%+v", res)
	}
	s := r.cards[0].summary
	for _, want := range []string{
		"Rapor", "Her hafta Pazartesi, Perşembe 18:30 (Europe/Istanbul)", "Yalnız bu bilgisayar açıkken koşar",
		"30 gün sonra kendiliğinden kapanır", "Otomasyon sonucu", "onayını bekler", long,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q", want)
		}
	}
	if strings.Contains(s, "—") {
		t.Error("a long dash on the card")
	}
	if r.cards[0].call.Name != ToolCronCreate {
		t.Errorf("card call %q", r.cards[0].call.Name)
	}
}

// The card, its audit line and the wire carry the prompt masked (a key in it
// is not spread); the rule keeps what the model wrote, and the card says some
// of it is hidden.
func TestCronCreateCardMasksASecretAndSaysSo(t *testing.T) {
	r := newCronRig()
	key := "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"
	in, _ := json.Marshal(map[string]any{"name": "n", "prompt": "kullan " + key + " ile", "schedule": map[string]any{"type": "daily", "at": "09:00"}})
	if res := r.run(ToolCronCreate, string(in)); res.IsError {
		t.Fatalf("%+v", res)
	}
	s := r.cards[0].summary
	if strings.Contains(s, "abcdefghijklmnopqrstuvwxyz") || !strings.Contains(s, "maskelendi") {
		t.Fatalf("summary %q", s)
	}
	if !strings.Contains(r.backend.created[0].Prompt, key) {
		t.Fatal("the rule does not carry what the model wrote")
	}
	// No secret, no note.
	r = newCronRig()
	r.run(ToolCronCreate, okCreate)
	if strings.Contains(r.cards[0].summary, "maskelendi") {
		t.Fatalf("a note with nothing masked: %q", r.cards[0].summary)
	}
}

func TestCronCreateCardSaysWhereItRunsAndWhenItEnds(t *testing.T) {
	r := newCronRig()
	r.host.Runner = "server"
	r.run(ToolCronCreate, okCreate)
	if s := r.cards[0].summary; !strings.Contains(s, "Sunucuda koşar") || strings.Contains(s, "Yalnız bu bilgisayar") {
		t.Errorf("server card: %s", s)
	}
	r = newCronRig()
	r.run(ToolCronCreate, `{"name":"Bir kez","prompt":"p","schedule":{"type":"once","at":"2026-12-14T09:00:00+03:00"}}`)
	s := r.cards[0].summary
	if strings.Contains(s, "30 gün") {
		t.Errorf("a once rule does not expire: %s", s)
	}
	if !strings.Contains(s, "14 Aralık 2026 09:00") {
		t.Errorf("once time unreadable: %s", s)
	}
}

func TestCronCreateScheduleKindsAndTheirReadings(t *testing.T) {
	cases := []struct{ schedule, reading string }{
		{`{"type":"interval","every_minutes":15}`, "Her 15 dakikada bir"},
		{`{"type":"interval","every_minutes":120}`, "Her 2 saatte bir"},
		{`{"type":"daily","at":"07:05"}`, "Her gün 07:05 (Europe/Istanbul)"},
		{`{"type":"weekly","days":["sun"],"at":"23:59"}`, "Her hafta Pazar 23:59 (Europe/Istanbul)"},
	}
	for _, c := range cases {
		r := newCronRig()
		res := r.run(ToolCronCreate, `{"name":"n","prompt":"p","schedule":`+c.schedule+`}`)
		if res.IsError {
			t.Errorf("%s: %+v", c.schedule, res)
			continue
		}
		if !strings.Contains(r.cards[0].summary, c.reading) {
			t.Errorf("%s: card %q lacks %q", c.schedule, r.cards[0].summary, c.reading)
		}
	}
}

func TestCronCreateValidationNeverReachesTheCardOrTheBackend(t *testing.T) {
	bad := map[string]string{
		"empty name":          `{"name":"  ","prompt":"p","schedule":{"type":"daily","at":"09:00"}}`,
		"long name":           `{"name":"` + strings.Repeat("a", 121) + `","prompt":"p","schedule":{"type":"daily","at":"09:00"}}`,
		"no prompt":           `{"name":"n","schedule":{"type":"daily","at":"09:00"}}`,
		"empty prompt":        `{"name":"n","prompt":" ","schedule":{"type":"daily","at":"09:00"}}`,
		"long prompt":         `{"name":"n","prompt":"` + strings.Repeat("b", 4001) + `","schedule":{"type":"daily","at":"09:00"}}`,
		"no schedule":         `{"name":"n","prompt":"p"}`,
		"cron string":         `{"name":"n","prompt":"p","schedule":"0 9 * * *"}`,
		"cron field":          `{"name":"n","prompt":"p","schedule":{"type":"cron","expr":"0 9 * * *"}}`,
		"cron beside a type":  `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00","cron":"* * * * *"}}`,
		"interval 14":         `{"name":"n","prompt":"p","schedule":{"type":"interval","every_minutes":14}}`,
		"interval 5":          `{"name":"n","prompt":"p","schedule":{"type":"interval","every_minutes":5}}`,
		"interval 0":          `{"name":"n","prompt":"p","schedule":{"type":"interval","every_minutes":0}}`,
		"interval none":       `{"name":"n","prompt":"p","schedule":{"type":"interval"}}`,
		"interval fraction":   `{"name":"n","prompt":"p","schedule":{"type":"interval","every_minutes":15.5}}`,
		"interval huge":       `{"name":"n","prompt":"p","schedule":{"type":"interval","every_minutes":1e30}}`,
		"daily no at":         `{"name":"n","prompt":"p","schedule":{"type":"daily"}}`,
		"daily 24:00":         `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"24:00"}}`,
		"daily 9:00":          `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"9:00"}}`,
		"weekly no days":      `{"name":"n","prompt":"p","schedule":{"type":"weekly","at":"09:00"}}`,
		"weekly empty days":   `{"name":"n","prompt":"p","schedule":{"type":"weekly","days":[],"at":"09:00"}}`,
		"weekly bad day":      `{"name":"n","prompt":"p","schedule":{"type":"weekly","days":["monday"],"at":"09:00"}}`,
		"weekly repeated day": `{"name":"n","prompt":"p","schedule":{"type":"weekly","days":["mon","mon"],"at":"09:00"}}`,
		"once no offset":      `{"name":"n","prompt":"p","schedule":{"type":"once","at":"2026-12-14T09:00:00"}}`,
		"once in the past":    `{"name":"n","prompt":"p","schedule":{"type":"once","at":"2026-12-11T09:00:00+03:00"}}`,
		"once no at":          `{"name":"n","prompt":"p","schedule":{"type":"once"}}`,
		"unknown type":        `{"name":"n","prompt":"p","schedule":{"type":"monthly","at":"09:00"}}`,
		"extra on interval":   `{"name":"n","prompt":"p","schedule":{"type":"interval","every_minutes":30,"at":"09:00"}}`,
		"bad timezone":        `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00"},"timezone":"Mars/Base"}`,
		"local timezone":      `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00"},"timezone":"Local"}`,
		"not an object":       `[]`,
		"extra top field":     `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00"},"cron":"* * * * *"}`,
	}
	for name, in := range bad {
		r := newCronRig()
		res := r.run(ToolCronCreate, in)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Errorf("%s: %+v", name, res)
		}
		if len(r.cards) != 0 || len(r.backend.created) != 0 {
			t.Errorf("%s: reached the card or the backend", name)
		}
	}
}

func TestCronCreateCronExpressionGetsAPointerNotAGuess(t *testing.T) {
	r := newCronRig()
	res := r.run(ToolCronCreate, `{"name":"n","prompt":"p","schedule":"0 9 * * *"}`)
	if !strings.Contains(strings.ToLower(res.Output), "cron") || !strings.Contains(res.Output, "once") {
		t.Fatalf("no pointer to the four kinds: %q", res.Output)
	}
}

func TestCronCreateBoundariesAreAccepted(t *testing.T) {
	r := newCronRig()
	in, _ := json.Marshal(map[string]any{"name": strings.Repeat("a", 120), "prompt": strings.Repeat("b", 4000), "schedule": map[string]any{"type": "interval", "every_minutes": 15}})
	if res := r.run(ToolCronCreate, string(in)); res.IsError {
		t.Fatalf("%+v", res)
	}
}

func TestCronCreateTimezone(t *testing.T) {
	r := newCronRig()
	r.run(ToolCronCreate, `{"name":"n","prompt":"p","schedule":{"type":"daily","at":"09:00"},"timezone":"America/New_York"}`)
	if got := r.backend.created[0].Timezone; got != "America/New_York" {
		t.Fatalf("given zone lost: %q", got)
	}
	// None given and none known: the model is told to ask, no card opens.
	r = newCronRig()
	r.host.Timezone = ""
	res := r.run(ToolCronCreate, okCreate)
	if !res.IsError || !strings.Contains(res.Output, "timezone") || len(r.cards) != 0 {
		t.Fatalf("%+v cards %d", res, len(r.cards))
	}
	// A once rule's zone is its offset's own: no zone needed.
	r = newCronRig()
	r.host.Timezone = ""
	if res := r.run(ToolCronCreate, `{"name":"n","prompt":"p","schedule":{"type":"once","at":"2026-12-14T09:00:00+03:00"},"timezone":"Europe/Istanbul"}`); res.IsError {
		t.Fatalf("%+v", res)
	}
}

func TestCronCreateNeedsAnAgentChat(t *testing.T) {
	for _, agent := range []string{"", "brand:claude", "brand:codex"} {
		r := newCronRig()
		r.host.AgentID = agent
		res := r.run(ToolCronCreate, okCreate)
		if !res.IsError || !strings.Contains(res.Output, "ajan") {
			t.Errorf("agent %q: %+v", agent, res)
		}
		if len(r.cards) != 0 || len(r.backend.created) != 0 {
			t.Errorf("agent %q: reached the card or the backend", agent)
		}
	}
}

func TestCronCreateBackendRefusalsBecomeCleanReasons(t *testing.T) {
	for code, want := range map[string]string{
		"agent_rule_min_interval":     "15 dakika",
		"agent_rule_pre_approved":     "izin",
		"agent_rule_schedule_only":    "zamanlanmış",
		"agent_rule_prompt_length":    "4000",
		"agent_rule_name_length":      "120",
		"agent_rule_sources":          "kaynak",
		"agent_rule_delivery_targets": "teslim",
		"something_new":               "reddetti",
		"":                            "reddetti",
	} {
		r := newCronRig()
		r.backend.createErr = &AutomationRefusal{Code: code, Raw: "SECRET-BODY https://internal/rules"}
		res := r.run(ToolCronCreate, okCreate)
		if !res.IsError || !strings.Contains(res.Output, want) {
			t.Errorf("%s: %q", code, res.Output)
		}
		if strings.Contains(res.Output, "SECRET-BODY") || strings.Contains(res.Output, "internal") {
			t.Errorf("%s: the raw body reached the model: %q", code, res.Output)
		}
		if len(r.notices) != 0 {
			t.Errorf("%s: told the user it was scheduled", code)
		}
	}
	r := newCronRig()
	r.backend.createErr = errors.New("dial tcp 10.0.0.5:3100: refused")
	res := r.run(ToolCronCreate, okCreate)
	if !res.IsError || strings.Contains(res.Output, "10.0.0.5") || !strings.Contains(res.Output, "kurulmadı") {
		t.Fatalf("%q", res.Output)
	}
}

func TestCronCreateTellsTheChatAfterwardsAndOnlyThen(t *testing.T) {
	r := newCronRig()
	r.run(ToolCronCreate, okCreate)
	if len(r.notices) != 1 {
		t.Fatalf("%d notices", len(r.notices))
	}
	n := r.notices[0]
	if !strings.HasPrefix(n.Message, "Zamanlandı: Sabah özeti, ") || !strings.Contains(n.Message, "Her gün 09:00") || n.ID == "" || n.At.IsZero() {
		t.Fatalf("%+v", n)
	}
}

func TestCronCreateNoticeMasksASecretInTheName(t *testing.T) {
	r := newCronRig()
	r.run(ToolCronCreate, `{"name":"anahtar sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789","prompt":"p","schedule":{"type":"daily","at":"09:00"}}`)
	if len(r.notices) != 1 || strings.Contains(r.notices[0].Message, "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("%+v", r.notices)
	}
}

func TestCronCreateNoticeFailureDoesNotUndoTheRule(t *testing.T) {
	r := newCronRig()
	r.host.Notice = func(context.Context, Notice) error { return errors.New("tur bitti") }
	res := r.run(ToolCronCreate, okCreate)
	if res.IsError || len(r.backend.created) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestCronCreateShownInputMasksThePrompt(t *testing.T) {
	tool := NewCronCreate(nil).(ShownInputTool)
	shown := tool.ShownInput(json.RawMessage(`{"name":"n","prompt":"kullan sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789 ile","schedule":{"type":"daily","at":"09:00"},"zzz":"gizli"}`))
	if strings.Contains(string(shown), "abcdefghijklmnopqrstuvwxyz") || strings.Contains(string(shown), "gizli") {
		t.Fatalf("%s", shown)
	}
	var m map[string]any
	if json.Unmarshal(shown, &m) != nil || m["prompt"] == nil {
		t.Fatalf("not an object with a prompt: %s", shown)
	}
	if got := string(tool.ShownInput(json.RawMessage(`bozuk`))); got != `{}` {
		t.Fatalf("%q", got)
	}
}

func TestCronCreateShownInputIsRegisteredByName(t *testing.T) {
	in := json.RawMessage(`{"name":"n","prompt":"sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789","schedule":{"type":"daily","at":"09:00"}}`)
	if strings.Contains(string(ShownCallInput("mcp__amadeus__CronCreate"[len("mcp__amadeus__"):], in)), "abcdefghijklmnopqrstuvwxyz") {
		t.Fatal("bridge-visible call input is not masked")
	}
}

// --- CronDelete ---------------------------------------------------------------

func agentRule(id int, name, session string) AutomationRule {
	sid := session
	r := rule(id, name, `{"type":"daily","at":"09:00"}`)
	r.CreatedVia = "agent"
	r.CreatedSessionID = &sid
	return r
}

func TestCronDeleteRemovesOnlyThisChatsOwnAgentRule(t *testing.T) {
	r := newCronRig(agentRule(7, "Benim", "chat-a"))
	res := r.run(ToolCronDelete, `{"id":7}`)
	if res.IsError {
		t.Fatalf("%+v", res)
	}
	if len(r.backend.deleted) != 1 || r.backend.deleted[0] != 7 {
		t.Fatalf("deleted %v", r.backend.deleted)
	}
	if len(r.cards) != 0 {
		t.Fatal("CronDelete opened a card")
	}
	if len(r.notices) != 1 || r.notices[0].Message != "Zamanlanmış iş silindi: Benim" {
		t.Fatalf("%+v", r.notices)
	}
	if len(r.audits) != 1 || !strings.Contains(r.audits[0], "CronDelete") {
		t.Fatalf("no audit line: %v", r.audits)
	}
}

func TestCronDeleteRefusesEveryoneElsesRule(t *testing.T) {
	user := rule(1, "Kullanıcının", `{"type":"daily","at":"09:00"}`)
	other := agentRule(2, "Başka sohbet", "chat-b")
	noSession := agentRule(3, "Oturumsuz", "")
	noSession.CreatedSessionID = nil
	userWithMySession := rule(4, "Kullanıcı ama aynı oturum", `{"type":"daily","at":"09:00"}`)
	sid := "chat-a"
	userWithMySession.CreatedSessionID = &sid
	for _, id := range []int{1, 2, 3, 4} {
		r := newCronRig(user, other, noSession, userWithMySession)
		res := r.run(ToolCronDelete, `{"id":`+itoa(id)+`}`)
		if !res.IsError || !strings.Contains(res.Output, "yalnız bu sohbette kurulan iş silinebilir") || !strings.Contains(res.Output, "Otomasyonlar ekranından") {
			t.Errorf("rule %d: %+v", id, res)
		}
		if len(r.backend.deleted) != 0 || len(r.notices) != 0 {
			t.Errorf("rule %d: deleted or told", id)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestCronDeleteReadsTheRuleAgainAndNeverTrustsAList(t *testing.T) {
	r := newCronRig(agentRule(7, "Benim", "chat-a"))
	r.run(ToolCronDelete, `{"id":7}`)
	if r.backend.gets != 1 || r.backend.calls != 0 {
		t.Fatalf("gets %d, list calls %d", r.backend.gets, r.backend.calls)
	}
	// Gone already (or never there).
	r = newCronRig()
	res := r.run(ToolCronDelete, `{"id":7}`)
	if !res.IsError || len(r.backend.deleted) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestCronDeleteBackendFailuresAreClean(t *testing.T) {
	r := newCronRig(agentRule(7, "Benim", "chat-a"))
	r.backend.getErr = errors.New("dial tcp 10.0.0.5:3100: refused")
	res := r.run(ToolCronDelete, `{"id":7}`)
	if !res.IsError || strings.Contains(res.Output, "10.0.0.5") || len(r.backend.deleted) != 0 {
		t.Fatalf("%+v", res)
	}
	r = newCronRig(agentRule(7, "Benim", "chat-a"))
	r.backend.deleteErr = errors.New("dial tcp 10.0.0.5:3100: refused")
	res = r.run(ToolCronDelete, `{"id":7}`)
	if !res.IsError || strings.Contains(res.Output, "10.0.0.5") || len(r.notices) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestCronDeleteWithNobodyThereRefuses(t *testing.T) {
	r := newCronRig(agentRule(7, "Benim", "chat-a"))
	r.host.Person = false
	res := r.run(ToolCronDelete, `{"id":7}`)
	if !res.IsError || !strings.Contains(res.Output, "kullanıcı yok") || len(r.backend.deleted) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestCronDeleteInputIsStrict(t *testing.T) {
	for _, in := range []string{`{}`, `{"id":0}`, `{"id":-1}`, `{"id":1.5}`, `{"id":"7"}`, `{"id":7,"all":true}`, `[]`} {
		r := newCronRig(agentRule(7, "Benim", "chat-a"))
		res := r.run(ToolCronDelete, in)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") || len(r.backend.deleted) != 0 || r.backend.gets != 0 {
			t.Errorf("%s: %+v", in, res)
		}
	}
}

func TestCronToolsWithoutABackendRefuseCleanly(t *testing.T) {
	for _, h := range []*AutomationHost{nil, {SessionID: "chat-a"}} {
		for _, tool := range NewCronTools(h) {
			input := `{}`
			switch tool.Name() {
			case ToolCronCreate:
				input = okCreate
			case ToolCronDelete:
				input = `{"id":1}`
			}
			if res := tool.Execute(context.Background(), json.RawMessage(input)); !res.IsError {
				t.Errorf("%s ran without a backend", tool.Name())
			}
		}
	}
}

func TestCronWriteDefinitionsDoNotDependOnTheHost(t *testing.T) {
	a := NewCronTools(newCronRig().host)
	b := NewCronTools(nil)
	for i := range a {
		x, _ := json.Marshal(a[i].Schema())
		y, _ := json.Marshal(b[i].Schema())
		if string(x) != string(y) {
			t.Errorf("%s: definition changes with the host", a[i].Name())
		}
	}
}

func TestCronPlanLockMessagePointsAtExitPlanMode(t *testing.T) {
	for _, want := range []string{"plan modu", "CronCreate", "CronDelete", "CronList", "ExitPlanMode"} {
		if !strings.Contains(CronPlanLockedTR, want) {
			t.Errorf("lock message lacks %q", want)
		}
	}
}

// H1: the backend rejects a trigger_config key that does not belong to its
// type, so the body CronCreate sends carries only the type's own fields. The
// fixture is the one the backend's test accepts through POST /rules; both
// sides read the same file.
func TestCronCreateBodyMatchesTheBackendContractFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../apps/dashboard/backend/test/fixtures/agent-rule-bodies.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Bodies []struct {
			Name string         `json:"name"`
			Body map[string]any `json:"body"`
		} `json:"bodies"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Bodies) != 5 {
		t.Fatalf("fixture has %d bodies", len(fixture.Bodies))
	}
	for _, entry := range fixture.Bodies {
		t.Run(entry.Name, func(t *testing.T) {
			r := newCronRig()
			r.host.SessionID, r.host.AgentID, r.host.ConversationID = "chat-1", "hera", "chat-1"
			r.host.Runner, _ = entry.Body["runner"].(string)
			args := map[string]any{
				"name": entry.Body["name"], "prompt": entry.Body["prompt"],
				"schedule": entry.Body["trigger_config"], "timezone": entry.Body["timezone"],
			}
			if entry.Body["deliver_to"] == "result_chat" {
				args["deliver_to"] = "result_chat"
			}
			input, _ := json.Marshal(args)
			if res := r.run(ToolCronCreate, string(input)); res.IsError {
				t.Fatalf("%+v", res)
			}
			if len(r.backend.created) != 1 {
				t.Fatalf("created %d", len(r.backend.created))
			}
			sent, _ := json.Marshal(r.backend.created[0])
			var got map[string]any
			if err := json.Unmarshal(sent, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, entry.Body) {
				t.Fatalf("gateway sends\n%s\nfixture has\n%v", sent, entry.Body)
			}
		})
	}
}

// H1: what the model is told when the service refused without a code is not
// "unreachable".
func TestCronCreateRefusalWithoutACodeIsNotUnreachable(t *testing.T) {
	r := newCronRig()
	r.backend.createErr = &AutomationRefusal{Raw: "beklenmeyen alan: days"}
	res := r.run(ToolCronCreate, okCreate)
	if !res.IsError || !strings.Contains(res.Output, "reddetti") || strings.Contains(res.Output, "ulaşılamadı") || strings.Contains(res.Output, "days") {
		t.Fatalf("%q", res.Output)
	}
}

// Each type sends only its own keys, whatever else the struct holds.
func TestNewTriggerSerializesOnlyItsTypesFields(t *testing.T) {
	for want, trigger := range map[string]NewTrigger{
		`{"type":"once","at":"2027-06-01T09:00:00+03:00"}`:    {Type: "once", At: "2027-06-01T09:00:00+03:00", EveryMinutes: 9, Days: []string{"mon"}},
		`{"type":"interval","every_minutes":60}`:              {Type: "interval", EveryMinutes: 60, At: "09:00", Days: []string{"mon"}},
		`{"type":"daily","at":"09:00"}`:                       {Type: "daily", At: "09:00", EveryMinutes: 5, Days: []string{"mon"}},
		`{"type":"weekly","days":["mon","thu"],"at":"18:30"}`: {Type: "weekly", Days: []string{"mon", "thu"}, At: "18:30", EveryMinutes: 5},
	} {
		got, err := json.Marshal(trigger)
		if err != nil || string(got) != want {
			t.Errorf("%s: got %s (%v)", want, got, err)
		}
	}
}

// H4: a model put timezone inside schedule. Both descriptions say it is a
// top-level field, and the schema still has it only there.
func TestCronCreateSchemaSaysTimezoneIsNotInsideSchedule(t *testing.T) {
	sc := newCronRig().tool(ToolCronCreate).Schema()
	var params struct {
		Properties struct {
			Schedule struct {
				Description string                     `json:"description"`
				Properties  map[string]json.RawMessage `json:"properties"`
			} `json:"schedule"`
			Timezone struct {
				Description string `json:"description"`
			} `json:"timezone"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(sc.Parameters, &params); err != nil {
		t.Fatal(err)
	}
	if _, inside := params.Properties.Schedule.Properties["timezone"]; inside {
		t.Fatal("schedule must not take timezone")
	}
	for name, text := range map[string]string{
		"tool":     sc.Description,
		"schedule": params.Properties.Schedule.Description,
		"timezone": params.Properties.Timezone.Description,
	} {
		if !strings.Contains(strings.ToLower(text), "top-level") {
			t.Errorf("%s description does not say timezone is top-level: %s", name, text)
		}
	}
}

// H7.2d: where the result of a scheduled run is written.

func originRig() *cronRig {
	r := newCronRig()
	r.host.ConversationID = "chat-7"
	return r
}

func createdBody(t *testing.T, r *cronRig) map[string]any {
	t.Helper()
	if len(r.backend.created) != 1 {
		t.Fatalf("created %d", len(r.backend.created))
	}
	raw, _ := json.Marshal(r.backend.created[0])
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCronCreateDeliversToThisChatByDefault(t *testing.T) {
	r := originRig()
	if res := r.run(ToolCronCreate, okCreate); res.IsError {
		t.Fatalf("%+v", res)
	}
	got := createdBody(t, r)
	if got["deliver_to"] != "origin_chat" || got["created_conversation_id"] != "chat-7" {
		t.Fatalf("deliver_to %v, created_conversation_id %v", got["deliver_to"], got["created_conversation_id"])
	}
	if s := r.cards[0].summary; !strings.Contains(s, "Sonuç: bu sohbete yazılır (onayından sonra)") || strings.Contains(s, "ayrı bir") {
		t.Fatalf("card: %s", s)
	}
}

func TestCronCreateResultChatKeepsTheSeparateChat(t *testing.T) {
	r := originRig()
	in := `{"name":"x","prompt":"y","schedule":{"type":"daily","at":"09:00"},"deliver_to":"result_chat"}`
	if res := r.run(ToolCronCreate, in); res.IsError {
		t.Fatalf("%+v", res)
	}
	got := createdBody(t, r)
	if got["deliver_to"] != "result_chat" {
		t.Fatalf("deliver_to %v", got["deliver_to"])
	}
	if _, has := got["created_conversation_id"]; has {
		t.Error("a result chat rule names a conversation")
	}
	if s := r.cards[0].summary; !strings.Contains(s, "Sonuç: ayrı bir Otomasyon sonucu sohbetine gelir, onayını bekler") {
		t.Fatalf("card: %s", s)
	}
}

// A chat the backend has no id for (not saved yet, another kind of chat) cannot
// be written to: the rule goes to the result chat and the card says so.
func TestCronCreateWithoutAUsableConversationFallsBackToTheResultChat(t *testing.T) {
	for _, id := range []string{"", "chat-", "chat-x", "room-4", "chat-7 ", "chat-07x"} {
		r := newCronRig()
		r.host.ConversationID = id
		if res := r.run(ToolCronCreate, okCreate); res.IsError {
			t.Fatalf("%q: %+v", id, res)
		}
		got := createdBody(t, r)
		if got["deliver_to"] != "result_chat" {
			t.Errorf("%q: deliver_to %v", id, got["deliver_to"])
		}
		if _, has := got["created_conversation_id"]; has {
			t.Errorf("%q: sent a conversation id", id)
		}
		if !strings.Contains(r.cards[0].summary, "ayrı bir Otomasyon sonucu sohbetine") {
			t.Errorf("%q: card %s", id, r.cards[0].summary)
		}
	}
}

func TestCronCreateConversationIdComesOnlyFromTheHost(t *testing.T) {
	r := originRig()
	for _, field := range []string{"created_conversation_id", "conversation_id"} {
		if res := r.run(ToolCronCreate, `{"name":"x","prompt":"y","schedule":{"type":"daily","at":"09:00"},"`+field+`":"chat-99"}`); !res.IsError {
			t.Errorf("%s accepted", field)
		}
	}
	if len(r.backend.created) != 0 || len(r.cards) != 0 {
		t.Fatal("something went out")
	}
}

func TestCronCreateDeliverToIsAnEnum(t *testing.T) {
	r := originRig()
	for _, v := range []string{`"origin_chat"`, `"other"`, `""`, `1`, `null1`} {
		in := `{"name":"x","prompt":"y","schedule":{"type":"daily","at":"09:00"},"deliver_to":` + v + `}`
		if res := r.run(ToolCronCreate, in); !res.IsError {
			t.Errorf("deliver_to %s accepted", v)
		}
	}
	if len(r.backend.created) != 0 {
		t.Fatal("something went out")
	}
}

func TestCronCreateAnswersWhereTheResultGoes(t *testing.T) {
	r := originRig()
	r.backend.deliversTo = "origin_chat"
	res := r.run(ToolCronCreate, okCreate)
	var out struct {
		DeliversTo string `json:"delivers_to"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || out.DeliversTo != "origin_chat" {
		t.Fatalf("%q: %v", res.Output, err)
	}
	// The backend fell back (the chat is gone): the answer says what it did.
	r = originRig()
	r.backend.deliversTo = "result_chat"
	res = r.run(ToolCronCreate, okCreate)
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || out.DeliversTo != "result_chat" {
		t.Fatalf("%q: %v", res.Output, err)
	}
}

func TestCronListShowsWhereAnAgentRulesResultGoes(t *testing.T) {
	r := newCronRig(
		AutomationRule{ID: 1, Name: "a", Enabled: true, TriggerKind: "schedule", CreatedVia: "agent", DeliversTo: "origin_chat"},
		AutomationRule{ID: 2, Name: "b", Enabled: true, TriggerKind: "schedule", CreatedVia: "agent", DeliversTo: "result_chat"},
		AutomationRule{ID: 3, Name: "c", Enabled: true, TriggerKind: "schedule", CreatedVia: "user", DeliversTo: "result_chat"},
	)
	res := r.run(ToolCronList, `{}`)
	var out struct {
		Automations []struct {
			ID         int    `json:"id"`
			DeliversTo string `json:"delivers_to"`
		} `json:"automations"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || len(out.Automations) != 3 {
		t.Fatalf("%q: %v", res.Output, err)
	}
	if out.Automations[0].DeliversTo != "origin_chat" || out.Automations[1].DeliversTo != "result_chat" {
		t.Errorf("%+v", out.Automations)
	}
}
