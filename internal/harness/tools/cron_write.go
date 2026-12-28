package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// CronCreate and CronDelete (H7.2b): the model sets up a scheduled automation
// in the user's name, and takes down one it set up in this chat.
//
// CronCreate is the CreateGoal shape: input checked, then the person's card
// (every approval mode, once-only, nothing standing left behind), then
// POST /rules. The rule is what the card said and nothing more: no
// pre-approvals, no sources, no delivery targets, the chat and agent the
// host knows rather than anything in the input. The backend holds the same
// limits again (the gateway's check can be skipped), and expires the rule.
//
// Both are registered on every turn of the main chat when -cron-tools is on,
// with the same definitions, so the tool list never moves between turns; where
// nobody can answer a card they refuse and say why. Neither is in a scheduled
// run, so a rule cannot make rules.

// Limits the card and the backend share.
const (
	CronNameMax            = 120
	CronPromptMax          = 4000
	CronMinIntervalMinutes = 15
	// CronLifetimeDays is how long a repeating rule of an agent's lives; the
	// backend sets it, the card says it.
	CronLifetimeDays = 30
)

// ErrAutomationNotFound is a backend answer: there is no such rule.
var ErrAutomationNotFound = errors.New("otomasyon bulunamadı")

// AutomationRefusal is the backend refusing a rule by one of its limits: Code
// is its short code. Raw is for logs and tests only; it never reaches a
// result.
type AutomationRefusal struct {
	Code string
	Raw  string
}

func (e *AutomationRefusal) Error() string { return "otomasyon reddedildi: " + e.Code }

// NewTrigger is the trigger_config CronCreate writes. It is apart from
// AutomationTrigger (what a listing reads) because the backend refuses a key
// that does not belong to the type, so each type is sent with its own fields
// only (H1).
type NewTrigger AutomationTrigger

// MarshalJSON writes only the fields of t.Type: once and daily at, interval
// every_minutes, weekly days and at.
func (t NewTrigger) MarshalJSON() ([]byte, error) {
	switch t.Type {
	case "once", "daily":
		return json.Marshal(struct {
			Type string `json:"type"`
			At   string `json:"at"`
		}{t.Type, t.At})
	case "interval":
		return json.Marshal(struct {
			Type         string `json:"type"`
			EveryMinutes int    `json:"every_minutes"`
		}{t.Type, t.EveryMinutes})
	case "weekly":
		days := t.Days
		if days == nil {
			days = []string{}
		}
		return json.Marshal(struct {
			Type string   `json:"type"`
			Days []string `json:"days"`
			At   string   `json:"at"`
		}{t.Type, days, t.At})
	}
	return json.Marshal(struct {
		Type string `json:"type"`
	}{t.Type})
}

// NewAutomation is the body CronCreate posts to /rules.
type NewAutomation struct {
	Name             string     `json:"name"`
	Prompt           string     `json:"prompt"`
	Enabled          bool       `json:"enabled"`
	TriggerKind      string     `json:"trigger_kind"`
	TriggerConfig    NewTrigger `json:"trigger_config"`
	Mode             string     `json:"mode"`
	RequestedAgentID string     `json:"requested_agent_id"`
	Runner           string     `json:"runner"`
	PreApproved      []string   `json:"pre_approved"`
	Timezone         string     `json:"timezone"`
	CreatedVia       string     `json:"created_via"`
	CreatedSessionID string     `json:"created_session_id"`
	CreatedAgentID   string     `json:"created_agent_id"`
	// H7.2d: where the accepted result goes. CreatedConversationID is the chat's
	// backend id, from the host only; set only with "origin_chat".
	DeliverTo             string `json:"deliver_to"`
	CreatedConversationID string `json:"created_conversation_id,omitempty"`
}

// IsCronWriteTool reports whether name is a cron tool that changes something
// (plan mode refuses them, harness.planRefusal).
func IsCronWriteTool(name string) bool { return name == ToolCronCreate || name == ToolCronDelete }

// CronPlanLockedTR is what the plan lock answers a cron tool that writes.
const CronPlanLockedTR = "plan modu açık: zamanlanmış iş plan onaylanana kadar kurulamaz ya da silinemez (CronCreate, CronDelete). " +
	"CronList ile okuyabilirsin; planını ExitPlanMode ile sun, onaydan sonra kur."

const cronNoPersonCreateTR = "bu turda zamanlanmış işi onaylayacak kullanıcı yok (otomatik ya da başsız bir tur): iş kurulamaz. " +
	"İsteği her zamanki gibi sürdür; gerekiyorsa kullanıcıya yanıtında sor."

const cronNoPersonDeleteTR = "bu turda kullanıcı yok (otomatik ya da başsız bir tur): zamanlanmış iş silinemez. " +
	"İsteği her zamanki gibi sürdür; gerekiyorsa kullanıcıya yanıtında sor."

const cronUnavailableTR = "zamanlanmış iş araçları bu oturumda kullanılamıyor"

// NewCronTools builds the three cron tools on host, in their fixed order:
// CronList, CronCreate, CronDelete. A nil host (or one without a backend)
// refuses every call; the definitions are the same either way.
func NewCronTools(host *AutomationHost) []Tool {
	return []Tool{NewCronList(host), NewCronCreate(host), NewCronDelete(host)}
}

// --- CronCreate ----------------------------------------------------------------

type cronCreateTool struct{ host *AutomationHost }

// NewCronCreate returns the CronCreate tool for h.
func NewCronCreate(h *AutomationHost) Tool { return &cronCreateTool{host: h} }

func (t *cronCreateTool) Name() string { return ToolCronCreate }
func (t *cronCreateTool) Tier() Tier   { return TierWrite }

func (t *cronCreateTool) Schema() Schema {
	return Schema{
		Name: ToolCronCreate,
		Description: "Schedule a prompt to run later or on a repeat, as an automation the user can see on the Automations screen. " +
			"Call only when the user explicitly asks for work to happen later or repeatedly; never turn an ordinary task into a scheduled one. " +
			"The user approves it on a card first (declined: nothing is scheduled). " +
			"The run starts a NEW chat when the user is not at the keyboard, WITHOUT this chat's context, so the prompt must stand on its own. " +
			"The accepted result is written to this chat by default (deliver_to this_chat), or to a separate Automation result chat (result_chat); " +
			"a run with nothing new to report writes nothing. " +
			"There is no cron expression: give the schedule as one of once, interval, daily or weekly. Repeating schedules close themselves after 30 days. " +
			"timezone is a top-level argument next to schedule, never a key inside schedule. " +
			"A run that needs approval for something waits for the user and may time out.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "minLength": 1, "maxLength": 120, "description": "Short title of the automation."},
    "prompt": {"type": "string", "minLength": 1, "maxLength": 4000, "description": "What the run should do. Self-contained."},
    "schedule": {
      "type": "object",
      "description": "When to run. type once: at is a date-time with a UTC offset (2026-12-14T09:00:00+03:00), in the future. type interval: every_minutes, at least 15. type daily: at is HH:MM in the timezone. type weekly: days (mon, tue, wed, thu, fri, sat, sun) and at HH:MM. No other keys: timezone is a top-level argument, not part of schedule.",
      "properties": {
        "type": {"type": "string", "enum": ["once", "interval", "daily", "weekly"]},
        "at": {"type": "string"},
        "every_minutes": {"type": "integer", "minimum": 15},
        "days": {"type": "array", "minItems": 1, "items": {"type": "string", "enum": ["mon", "tue", "wed", "thu", "fri", "sat", "sun"]}}
      },
      "required": ["type"],
      "additionalProperties": false
    },
    "deliver_to": {"type": "string", "enum": ["this_chat", "result_chat"], "description": "Where the accepted result is written: this_chat (default) or a separate result chat."},
    "timezone": {"type": "string", "description": "A top-level argument, a sibling of schedule (not inside it): IANA zone name for daily and weekly times, e.g. {\"schedule\":{\"type\":\"daily\",\"at\":\"09:00\"},\"timezone\":\"Europe/Istanbul\"}. Optional when the chat's zone is known."}
  },
  "required": ["name", "prompt", "schedule"],
  "additionalProperties": false
}`),
	}
}

type cronScheduleInput struct {
	Type         string   `json:"type"`
	At           *string  `json:"at"`
	EveryMinutes *float64 `json:"every_minutes"`
	Days         []string `json:"days"`
}

type cronCreateInput struct {
	Name      *string         `json:"name"`
	Prompt    *string         `json:"prompt"`
	Schedule  json.RawMessage `json:"schedule"`
	Timezone  *string         `json:"timezone"`
	DeliverTo *string         `json:"deliver_to"`
}

// cronConversationID is the id of a saved chat as the client names it.
var cronConversationID = regexp.MustCompile(`^chat-[1-9][0-9]{0,15}$`)

var cronClock = regexp.MustCompile(`^(?:[01]\d|2[0-3]):[0-5]\d$`)

// cronDays is the week in the order the card reads it; the backend's names.
var cronDays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

var cronDayTR = map[string]string{
	"mon": "Pazartesi", "tue": "Salı", "wed": "Çarşamba", "thu": "Perşembe", "fri": "Cuma", "sat": "Cumartesi", "sun": "Pazar",
}

var cronMonthTR = []string{"Ocak", "Şubat", "Mart", "Nisan", "Mayıs", "Haziran", "Temmuz", "Ağustos", "Eylül", "Ekim", "Kasım", "Aralık"}

const cronScheduleHelpTR = "schedule şu dört türden biri olmalı: {type:\"once\", at:\"ofsetli ISO tarih-saat\"}, {type:\"interval\", every_minutes:>=15}, " +
	"{type:\"daily\", at:\"HH:MM\"} ya da {type:\"weekly\", days:[mon..sun], at:\"HH:MM\"}; cron ifadesi desteklenmez"

// cronDraft is a checked CronCreate call.
type cronDraft struct {
	name, prompt, timezone string
	// resultChat: the result goes to a chat of its own, not this one.
	resultChat bool
	// origin: set once the host's chat is usable; the card reads it.
	origin  bool
	trigger AutomationTrigger
	once    time.Time
}

func (d cronDraft) repeats() bool { return d.trigger.Type != "once" }

func (t *cronCreateTool) draft(input json.RawMessage) (cronDraft, error) {
	var in cronCreateInput
	if err := strictDecode(input, &in); err != nil {
		return cronDraft{}, err
	}
	var d cronDraft
	if in.Name == nil {
		return d, errors.New("name zorunlu")
	}
	d.name = strings.Join(strings.Fields(*in.Name), " ")
	if n := utf8.RuneCountInString(d.name); n < 1 || n > CronNameMax {
		return d, fmt.Errorf("name 1..%d karakter olmalı", CronNameMax)
	}
	if in.Prompt == nil {
		return d, errors.New("prompt zorunlu")
	}
	d.prompt = strings.TrimSpace(*in.Prompt)
	if n := utf8.RuneCountInString(d.prompt); n < 1 || n > CronPromptMax {
		return d, fmt.Errorf("prompt 1..%d karakter olmalı", CronPromptMax)
	}
	if len(in.Schedule) == 0 || string(in.Schedule) == "null" {
		return d, errors.New("schedule zorunlu; " + cronScheduleHelpTR)
	}
	if strings.HasPrefix(strings.TrimSpace(string(in.Schedule)), `"`) {
		return d, errors.New("schedule bir nesne olmalı, cron ifadesi desteklenmez; " + cronScheduleHelpTR)
	}
	var sc cronScheduleInput
	if err := strictDecode(in.Schedule, &sc); err != nil {
		return d, fmt.Errorf("schedule: %v; %s", err, cronScheduleHelpTR)
	}
	if err := t.schedule(&d, sc); err != nil {
		return d, err
	}
	if in.DeliverTo != nil {
		switch *in.DeliverTo {
		case "this_chat":
		case "result_chat":
			d.resultChat = true
		default:
			return d, errors.New(`deliver_to "this_chat" ya da "result_chat" olmalı`)
		}
	}
	if in.Timezone != nil {
		d.timezone = strings.TrimSpace(*in.Timezone)
		if d.timezone == "" || d.timezone == "Local" {
			return d, errors.New("timezone bir IANA adı olmalı (örn. Europe/Istanbul)")
		}
		if _, err := time.LoadLocation(d.timezone); err != nil {
			return d, fmt.Errorf("timezone %q tanınmıyor; IANA adı ver (örn. Europe/Istanbul)", d.timezone)
		}
	}
	return d, nil
}

func (t *cronCreateTool) schedule(d *cronDraft, sc cronScheduleInput) error {
	d.trigger.Type = sc.Type
	clock := func() error {
		if sc.At == nil || !cronClock.MatchString(*sc.At) {
			return errors.New("schedule.at HH:MM biçiminde olmalı (örn. 09:00)")
		}
		d.trigger.At = *sc.At
		return nil
	}
	switch sc.Type {
	case "once":
		if sc.EveryMinutes != nil || sc.Days != nil {
			return errors.New("once yalnız at alır")
		}
		if sc.At == nil {
			return errors.New("once için schedule.at gerekli (ofsetli ISO tarih-saat)")
		}
		at, err := time.Parse(time.RFC3339, *sc.At)
		if err != nil || !hasOffset(*sc.At) {
			return errors.New("schedule.at UTC ofsetli olmalı (örn. 2026-12-14T09:00:00+03:00)")
		}
		if !at.After(t.host.now()) {
			return errors.New("schedule.at gelecekte olmalı")
		}
		d.trigger.At, d.once = *sc.At, at
	case "interval":
		if sc.At != nil || sc.Days != nil {
			return errors.New("interval yalnız every_minutes alır")
		}
		// The bound keeps the float-to-int conversion honest; a year of minutes
		// is far past anything a 30-day rule can use.
		if sc.EveryMinutes == nil || *sc.EveryMinutes > 525600 || *sc.EveryMinutes != float64(int(*sc.EveryMinutes)) {
			return errors.New("interval için every_minutes tam sayı olmalı (en çok 525600)")
		}
		if n := int(*sc.EveryMinutes); n < CronMinIntervalMinutes {
			return fmt.Errorf("every_minutes en az %d olmalı (sık çalışan işler kullanıcının maliyetini yakar)", CronMinIntervalMinutes)
		}
		d.trigger.EveryMinutes = int(*sc.EveryMinutes)
	case "daily":
		if sc.EveryMinutes != nil || sc.Days != nil {
			return errors.New("daily yalnız at alır")
		}
		return clock()
	case "weekly":
		if sc.EveryMinutes != nil {
			return errors.New("weekly yalnız days ve at alır")
		}
		if len(sc.Days) == 0 {
			return errors.New("weekly için schedule.days gerekli (mon..sun)")
		}
		seen := map[string]bool{}
		for _, day := range sc.Days {
			if _, ok := cronDayTR[day]; !ok {
				return fmt.Errorf("schedule.days içinde %q yok; mon, tue, wed, thu, fri, sat, sun kullan", day)
			}
			if seen[day] {
				return fmt.Errorf("schedule.days içinde %q tekrar ediyor", day)
			}
			seen[day] = true
		}
		d.trigger.Days = sortedDays(sc.Days)
		return clock()
	default:
		return fmt.Errorf("schedule.type %q desteklenmez; %s", sc.Type, cronScheduleHelpTR)
	}
	return nil
}

// hasOffset: RFC 3339 needs one (Z or ±hh:mm) and time.Parse insists, but the
// check is kept explicit because the card reads the offset back to the person.
func hasOffset(s string) bool {
	return strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "z") || regexp.MustCompile(`[+-]\d{2}:\d{2}$`).MatchString(s)
}

func sortedDays(days []string) []string {
	out := append([]string(nil), days...)
	rank := map[string]int{}
	for i, d := range cronDays {
		rank[d] = i
	}
	sort.Slice(out, func(i, j int) bool { return rank[out[i]] < rank[out[j]] })
	return out
}

func (t *cronCreateTool) Execute(ctx context.Context, input json.RawMessage) Result {
	h := t.host
	if h == nil || h.Backend == nil {
		return Fail(ClassDenied, "%s", cronUnavailableTR)
	}
	d, err := t.draft(input)
	if err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if d.timezone == "" {
		d.timezone = h.Timezone
	}
	if d.timezone == "" && d.repeats() {
		return Fail(ClassInvalidInput, "timezone verilmedi ve bu sohbetin saat dilimi bilinmiyor: kullanıcıya hangi saat diliminde istediğini sor, "+
			"sonra timezone olarak bir IANA adı (örn. Europe/Istanbul) ver")
	}
	if d.timezone == "" {
		d.timezone = "UTC"
	}
	if h.AgentID == "" || strings.HasPrefix(h.AgentID, "brand:") {
		return Fail(ClassDenied, "bu sohbet bir ajana bağlı değil; zamanlanmış iş için ajanlı bir sohbet gerekir. "+
			"Kullanıcıya bunu söyle; işi Otomasyonlar ekranından kendisi kurabilir.")
	}
	if !h.Person || h.Confirm == nil {
		return Fail(ClassDenied, "%s", cronNoPersonCreateTR)
	}
	runner := h.Runner
	if runner != "server" {
		runner = "desktop"
	}
	// The result is written back to this chat only when the turn's chat has a
	// saved id the backend knows; otherwise it goes to the result chat and the
	// card says so.
	deliverTo, conversationID := "result_chat", ""
	if !d.resultChat && cronConversationID.MatchString(h.ConversationID) {
		deliverTo, conversationID = "origin_chat", h.ConversationID
	}
	d.origin = deliverTo == "origin_chat"
	body := NewAutomation{
		Name: d.name, Prompt: d.prompt, Enabled: true, TriggerKind: "schedule", TriggerConfig: NewTrigger(d.trigger),
		Mode: "single", RequestedAgentID: h.AgentID, Runner: runner, PreApproved: []string{}, Timezone: d.timezone,
		CreatedVia: "agent", CreatedSessionID: h.SessionID, CreatedAgentID: h.AgentID,
		DeliverTo: deliverTo, CreatedConversationID: conversationID,
	}
	card, _ := json.Marshal(map[string]any{"name": redact.Text(d.name), "schedule": d.trigger, "timezone": d.timezone, "runner": runner})
	call := Call{ID: ToolCallID(ctx), Name: ToolCronCreate, Input: card}
	if approved, why := h.Confirm(ctx, call, cronCreateSummary(d, runner)); !approved {
		return FailWithCode(CodeApprovalDenied, ClassDenied, "kullanıcı zamanlanmış işi onaylamadı; iş kurulmadı (%s). "+
			"İşi kurmadan devam et ya da kullanıcıya ne istediğini sor.", why)
	}
	rule, err := h.Backend.CreateRule(ctx, body)
	if err != nil {
		return Fail(ClassDenied, "%s", cronCreateFailure(err))
	}
	if rule.TriggerConfig.Type == "" {
		rule.TriggerConfig = d.trigger
	}
	if h.Notice != nil {
		msg := "Zamanlandı: " + d.name + ", " + cronWhen(d)
		_ = h.Notice(context.WithoutCancel(ctx), Notice{ID: newNoticeID(), Message: NoticeShownText(msg, NoticeMessageMaxChars), At: h.now()})
	}
	out := map[string]any{
		"id": rule.ID, "name": clean(rule.Name, CronNameMax), "schedule": scheduleText(rule.TriggerConfig),
		"timezone": clean(rule.Timezone, 60), "next_run_at": rule.NextRunAt, "runs_on": runner, "expires_at": rule.ExpiresAt,
		"delivers_to": rule.DeliversTo,
	}
	return jsonResult(out)
}

// cronCreateFailure is a clean reason for a backend that did not take the
// rule: its code when it refused by a limit, never its body or its address.
func cronCreateFailure(err error) string {
	var refusal *AutomationRefusal
	if !errors.As(err, &refusal) {
		return "iş kurulmadı: otomasyon servisine ulaşılamadı ya da isteği işleyemedi; kullanıcıya söyle, tekrar denemeden önce sor"
	}
	reasons := map[string]string{
		"agent_rule_min_interval":     fmt.Sprintf("aralık en az %d dakika olmalı", CronMinIntervalMinutes),
		"agent_rule_pre_approved":     "zamanlanmış işe önceden izin verilemez",
		"agent_rule_schedule_only":    "yalnız zamanlanmış (schedule) iş kurulabilir",
		"agent_rule_prompt_length":    fmt.Sprintf("görev metni en çok %d karakter olabilir", CronPromptMax),
		"agent_rule_name_length":      fmt.Sprintf("ad en çok %d karakter olabilir", CronNameMax),
		"agent_rule_sources":          "zamanlanmış işe kaynak eklenemez",
		"agent_rule_delivery_targets": "zamanlanmış işe teslim hedefi eklenemez",
	}
	if why, ok := reasons[refusal.Code]; ok {
		return "iş kurulmadı: " + why
	}
	return "iş kurulmadı: otomasyon servisi isteği reddetti"
}

// cronWhen is when the rule runs, as one phrase the person reads.
func cronWhen(d cronDraft) string {
	c := d.trigger
	switch c.Type {
	case "once":
		return fmt.Sprintf("%d %s %d %02d:%02d (UTC%s)", d.once.Day(), cronMonthTR[d.once.Month()-1], d.once.Year(),
			d.once.Hour(), d.once.Minute(), offsetText(d.once))
	case "interval":
		if c.EveryMinutes%60 == 0 {
			return fmt.Sprintf("Her %d saatte bir", c.EveryMinutes/60)
		}
		return fmt.Sprintf("Her %d dakikada bir", c.EveryMinutes)
	case "daily":
		return fmt.Sprintf("Her gün %s (%s)", c.At, d.timezone)
	case "weekly":
		days := make([]string, 0, len(c.Days))
		for _, day := range c.Days {
			days = append(days, cronDayTR[day])
		}
		return fmt.Sprintf("Her hafta %s %s (%s)", strings.Join(days, ", "), c.At, d.timezone)
	}
	return c.Type
}

func offsetText(t time.Time) string {
	_, sec := t.Zone()
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}
	return fmt.Sprintf("%s%02d:%02d", sign, sec/3600, sec%3600/60)
}

// cronCreateSummary is the card's text, in Turkish for the person: what is
// scheduled, when, where it runs, when it ends, where the result goes, and the
// whole prompt (a run is unattended: what it will be told is the decision).
func cronCreateSummary(d cronDraft, runner string) string {
	where := "Yalnız bu bilgisayar açıkken koşar"
	if runner == "server" {
		where = "Sunucuda koşar"
	}
	var b strings.Builder
	b.WriteString("Zamanlanmış iş: " + redact.Text(d.name) + "\n")
	b.WriteString("Zaman: " + cronWhen(d) + "\n")
	b.WriteString("Nerede: " + where + "\n")
	if d.repeats() {
		b.WriteString("Süre: " + strconv.Itoa(CronLifetimeDays) + " gün sonra kendiliğinden kapanır\n")
	}
	if d.origin {
		b.WriteString("Sonuç: bu sohbete yazılır (onayından sonra)\n")
	} else {
		b.WriteString("Sonuç: ayrı bir Otomasyon sonucu sohbetine gelir, onayını bekler\n")
	}
	// The card goes to the wire and the approval audit: a key in the prompt is
	// masked there (the rule keeps the text as written) and the card says so.
	shown := redact.Text(d.prompt)
	if shown != d.prompt {
		b.WriteString("Not: metindeki gizli bilgi gibi görünen kısımlar kartta maskelendi.\n")
	}
	b.WriteString("Görev metni:\n" + shown)
	return b.String()
}

// ShownInput implements ShownInputTool: what a call's tool_use event, the
// journal and the receipt show of its arguments. The prompt is long text the
// model wrote; it is masked, and nothing that is not a field of the call
// shows. Arguments that are not an object, or are far over the bound, show
// as {}.
func (t *cronCreateTool) ShownInput(input json.RawMessage) json.RawMessage {
	empty := json.RawMessage(`{}`)
	if len(input) > 64<<10 {
		return empty
	}
	var in struct {
		Name     string `json:"name"`
		Prompt   string `json:"prompt"`
		Timezone string `json:"timezone"`
		Schedule struct {
			Type         string   `json:"type"`
			At           string   `json:"at"`
			EveryMinutes int      `json:"every_minutes"`
			Days         []string `json:"days"`
		} `json:"schedule"`
	}
	if json.Unmarshal(input, &in) != nil {
		return empty
	}
	shown := map[string]any{
		"name":     NoticeShownText(in.Name, CronNameMax),
		"prompt":   cronShownPrompt(in.Prompt),
		"timezone": NoticeShownText(in.Timezone, 60),
		"schedule": map[string]any{
			"type": NoticeShownText(in.Schedule.Type, 20), "at": NoticeShownText(in.Schedule.At, 40),
			"every_minutes": in.Schedule.EveryMinutes, "days": shownDays(in.Schedule.Days),
		},
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return empty
	}
	return data
}

func cronShownPrompt(s string) string {
	s = redact.Text(s)
	if utf8.RuneCountInString(s) > CronPromptMax {
		s = string([]rune(s)[:CronPromptMax])
	}
	return s
}

func shownDays(days []string) []string {
	out := []string{}
	for i, d := range days {
		if i >= 7 {
			break
		}
		out = append(out, NoticeShownText(d, 3))
	}
	return out
}

// --- CronDelete ----------------------------------------------------------------

type cronDeleteTool struct{ host *AutomationHost }

// NewCronDelete returns the CronDelete tool for h.
func NewCronDelete(h *AutomationHost) Tool { return &cronDeleteTool{host: h} }

func (t *cronDeleteTool) Name() string { return ToolCronDelete }
func (t *cronDeleteTool) Tier() Tier   { return TierWrite }

func (t *cronDeleteTool) Schema() Schema {
	return Schema{
		Name: ToolCronDelete,
		Description: "Delete a scheduled automation that was set up in THIS chat (see CronList: created_here). " +
			"Cannot delete the user's own automations or those from other chats; those go through the Automations screen. No card.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "id": {"type": "integer", "minimum": 1, "description": "The automation's id from CronList or CronCreate."}
  },
  "required": ["id"],
  "additionalProperties": false
}`),
	}
}

func (t *cronDeleteTool) Execute(ctx context.Context, input json.RawMessage) Result {
	h := t.host
	if h == nil || h.Backend == nil {
		return Fail(ClassDenied, "%s", cronUnavailableTR)
	}
	var in struct {
		ID *int `json:"id"`
	}
	if err := strictDecode(input, &in); err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if in.ID == nil || *in.ID < 1 {
		return Fail(ClassInvalidInput, "id zorunlu ve 1 ya da daha büyük bir tam sayı olmalı")
	}
	if !h.Person {
		return Fail(ClassDenied, "%s", cronNoPersonDeleteTR)
	}
	// The rule as the backend has it now: a list read earlier may be stale, and
	// what this chat may delete is judged on the row itself.
	rule, err := h.Backend.GetRule(ctx, *in.ID)
	if errors.Is(err, ErrAutomationNotFound) {
		return Fail(ClassNotFound, "böyle bir otomasyon yok (silinmiş olabilir); CronList ile bak")
	}
	if err != nil {
		return Fail(ClassNetwork, "otomasyon okunamadı; silinmedi")
	}
	if rule.CreatedVia != "agent" || h.SessionID == "" || rule.CreatedSessionID == nil || *rule.CreatedSessionID != h.SessionID {
		return Fail(ClassDenied, "yalnız bu sohbette kurulan iş silinebilir; diğerleri Otomasyonlar ekranından silinir. Kullanıcıya söyle.")
	}
	if err := h.Backend.DeleteRule(ctx, rule.ID); err != nil && !errors.Is(err, ErrAutomationNotFound) {
		return Fail(ClassNetwork, "otomasyon silinemedi; kullanıcıya söyle")
	}
	name := clean(rule.Name, CronNameMax)
	call := Call{ID: ToolCallID(ctx), Name: ToolCronDelete, Input: input}
	if h.Audit != nil {
		h.Audit(call, "Zamanlanmış iş silindi: "+name, "CronDelete: bu sohbetin kendi işi (id "+strconv.Itoa(rule.ID)+")")
	}
	if h.Notice != nil {
		msg := "Zamanlanmış iş silindi: " + name
		_ = h.Notice(context.WithoutCancel(ctx), Notice{ID: newNoticeID(), Message: NoticeShownText(msg, NoticeMessageMaxChars), At: h.now()})
	}
	return jsonResult(map[string]any{"deleted": true, "id": rule.ID, "name": name})
}
