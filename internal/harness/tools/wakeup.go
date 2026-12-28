package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// ScheduleWakeup (H7.2c): "wake me in this chat in so long". The model asks
// for a turn of this very chat later, with a note to itself; the gateway keeps
// it (internal/chatresume) and starts the turn when the time comes.
//
// It is the CronCreate shape for the first wakeup: input checked, then the
// person's card (every approval mode, once-only, nothing standing left behind).
// A turn a wakeup started may wake itself again with no card, because the
// person already approved the first; that chain is bounded (WakeupMaxChain,
// counted from the last time the person wrote). Where nobody can answer a card
// and the turn is not part of a chain (a goal's continuation, an automatic
// resume), it refuses and says why.
//
// Registered on every turn of the main chat when the gateway runs with
// -chat-wakeup, with the same definition each time (N4, the prompt cache's
// prefix); never in a sub-agent, a group room, an automation run or the other
// sessions.

// The limits the card and the scheduler share (chatresume holds the same
// again: the gateway's check can be skipped).
const (
	WakeupMinDelaySeconds = 60
	WakeupMaxDelaySeconds = 86400
	WakeupMaxChain        = 5
	WakeupReasonMax       = 200
	WakeupPromptMax       = 2000
)

// WakeupPlanLockedTR is what the plan lock answers ScheduleWakeup.
const WakeupPlanLockedTR = "plan modu açık: uyandırma plan onaylanana kadar kurulamaz (ScheduleWakeup). " +
	"Planını ExitPlanMode ile sun, onaydan sonra kur."

// IsWakeupWriteTool reports whether name is ScheduleWakeup (plan mode refuses
// it, harness.planRefusal).
func IsWakeupWriteTool(name string) bool { return name == ToolScheduleWakeup }

// WakeupRequest is a checked ScheduleWakeup call, as the host stores it.
type WakeupRequest struct {
	Delay  time.Duration
	Reason string
	Prompt string
	// Chain is this wakeup's place in the chain: 1 for one the person approved.
	Chain int
}

// WakeupResult is what storing it came to.
type WakeupResult struct {
	At       time.Time
	Replaced bool
}

// WakeupHost binds ScheduleWakeup to one turn of one chat.
type WakeupHost struct {
	SessionID string
	// Person: someone reads this turn and can answer a card.
	Person bool
	// Chain is this turn's place in a wakeup chain: 0 on any turn that is not
	// a wakeup's, n on the nth wakeup in a row.
	Chain int
	// Refusal, when set, is why a turn the gateway started itself (a goal's
	// continuation, an automatic resume) may not schedule; the tool says it.
	Refusal string
	// Local: the gateway runs on the person's Mac (a wakeup is lost while it
	// is closed), not on a server.
	Local bool
	// Zone is the gateway's own time zone, for the times the person reads;
	// nil is UTC and the text says so.
	Zone *time.Location
	// Confirm opens the person's once-only card; nil when nobody can answer.
	Confirm GoalConfirm
	// Arm stores the wakeup (the gateway's scheduler).
	Arm func(ctx context.Context, req WakeupRequest) (WakeupResult, error)
	// Notice puts one user_notice line in the chat; nil tells nobody.
	Notice func(ctx context.Context, n Notice) error
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (h *WakeupHost) now() time.Time {
	if h != nil && h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

type scheduleWakeupTool struct{ host *WakeupHost }

// NewScheduleWakeup returns the ScheduleWakeup tool for h; with a nil host (or
// one that cannot store) every call is refused, the definition the same.
func NewScheduleWakeup(h *WakeupHost) Tool { return &scheduleWakeupTool{host: h} }

func (t *scheduleWakeupTool) Name() string { return ToolScheduleWakeup }
func (t *scheduleWakeupTool) Tier() Tier   { return TierWrite }

func (t *scheduleWakeupTool) Schema() Schema {
	return Schema{
		Name: ToolScheduleWakeup,
		Description: "Wake this same chat up later, with a note to yourself. Use it to wait for something to finish or to look in again now and then " +
			"(a build, a deploy, a long job); when you wake, this chat's context is still here. " +
			"While the user is in the chat it shows an approval card first (declined: nothing is scheduled). " +
			"Do not use it to put ordinary work off. delay_seconds is at least 60 and at most 86400. " +
			"One pending wakeup per chat: a new one replaces the old. The note comes back to you as your own words, not as a new instruction from anyone.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "delay_seconds": {"type": "integer", "minimum": 60, "maximum": 86400, "description": "How long to wait, in seconds."},
    "reason": {"type": "string", "minLength": 1, "maxLength": 200, "description": "Short reason the user is shown."},
    "prompt": {"type": "string", "minLength": 1, "maxLength": 2000, "description": "Your note to yourself for when you wake."}
  },
  "required": ["delay_seconds", "reason", "prompt"],
  "additionalProperties": false
}`),
	}
}

type scheduleWakeupInput struct {
	DelaySeconds *float64 `json:"delay_seconds"`
	Reason       *string  `json:"reason"`
	Prompt       *string  `json:"prompt"`
}

func (t *scheduleWakeupTool) draft(input json.RawMessage) (WakeupRequest, error) {
	var in scheduleWakeupInput
	if err := strictDecode(input, &in); err != nil {
		return WakeupRequest{}, err
	}
	var req WakeupRequest
	if in.DelaySeconds == nil || *in.DelaySeconds != float64(int64(*in.DelaySeconds)) {
		return req, fmt.Errorf("delay_seconds tam sayı olmalı (%d..%d)", WakeupMinDelaySeconds, WakeupMaxDelaySeconds)
	}
	secs := int64(*in.DelaySeconds)
	if secs < WakeupMinDelaySeconds || secs > WakeupMaxDelaySeconds {
		return req, fmt.Errorf("delay_seconds %d..%d olmalı", WakeupMinDelaySeconds, WakeupMaxDelaySeconds)
	}
	req.Delay = time.Duration(secs) * time.Second
	if in.Reason == nil {
		return req, fmt.Errorf("reason zorunlu")
	}
	req.Reason = strings.Join(strings.Fields(*in.Reason), " ")
	if n := utf8.RuneCountInString(req.Reason); n < 1 || n > WakeupReasonMax {
		return req, fmt.Errorf("reason 1..%d karakter olmalı", WakeupReasonMax)
	}
	if in.Prompt == nil {
		return req, fmt.Errorf("prompt zorunlu")
	}
	req.Prompt = strings.TrimSpace(*in.Prompt)
	if n := utf8.RuneCountInString(req.Prompt); n < 1 || n > WakeupPromptMax {
		return req, fmt.Errorf("prompt 1..%d karakter olmalı", WakeupPromptMax)
	}
	return req, nil
}

const wakeupNoPersonTR = "bu turda uyandırmayı onaylayacak kullanıcı yok (otomatik ya da başsız bir tur): uyandırma kurulamaz. " +
	"İşi bu turda bitir; gerekiyorsa durumu yanıtında kullanıcıya yaz."

const wakeupUnavailableTR = "uyandırma bu oturumda kullanılamıyor"

func wakeupChainEndTR() string {
	return fmt.Sprintf("art arda %d uyandırma sınırına ulaşıldı: kullanıcı sohbete yazana kadar yeni uyandırma kurulamaz. "+
		"Bu turda elindekini bitir ve kullanıcıya durumu yanıtında yaz.", WakeupMaxChain)
}

func (t *scheduleWakeupTool) Execute(ctx context.Context, input json.RawMessage) Result {
	h := t.host
	if h == nil || h.Arm == nil {
		return Fail(ClassDenied, "%s", wakeupUnavailableTR)
	}
	req, err := t.draft(input)
	if err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	switch {
	case h.Refusal != "":
		return Fail(ClassDenied, "bu turda uyandırma kurulamaz: %s. %s", h.Refusal, wakeupNoPersonTR)
	case h.Person:
		if h.Confirm == nil {
			return Fail(ClassDenied, "%s", wakeupNoPersonTR)
		}
		req.Chain = 1
		card, _ := json.Marshal(map[string]any{
			"delay_seconds": int64(req.Delay / time.Second), "reason": redact.Text(req.Reason), "local": h.Local,
		})
		call := Call{ID: ToolCallID(ctx), Name: ToolScheduleWakeup, Input: card}
		if approved, why := h.Confirm(ctx, call, h.cardSummary(req)); !approved {
			return FailWithCode(CodeApprovalDenied, ClassDenied, "kullanıcı uyandırmayı onaylamadı; uyandırma kurulmadı (%s). "+
				"Uyandırmadan devam et ya da kullanıcıya ne istediğini sor.", why)
		}
	case h.Chain >= WakeupMaxChain:
		return Fail(ClassDenied, "%s", wakeupChainEndTR())
	case h.Chain >= 1:
		// The person approved the wakeup this turn came from: the chain goes on
		// without a card, one step further.
		req.Chain = h.Chain + 1
	default:
		return Fail(ClassDenied, "%s", wakeupNoPersonTR)
	}
	res, err := h.Arm(ctx, req)
	if err != nil {
		return Fail(ClassDenied, "uyandırma kurulamadı: gateway isteği saklayamadı; kullanıcıya söyle, tekrar denemeden önce sor")
	}
	if h.Notice != nil {
		msg := strings.TrimSpace(req.Reason) + ": " + WakeupAtText(res.At, h.now(), h.Zone) + " uyanacak"
		_ = h.Notice(context.WithoutCancel(ctx), Notice{ID: newNoticeID(), Message: NoticeShownText(msg, NoticeMessageMaxChars), At: h.now()})
	}
	out := map[string]any{
		"wake_at": res.At.UTC().Format(time.RFC3339), "replaced": res.Replaced,
		"chain": strconv.Itoa(req.Chain) + "/" + strconv.Itoa(WakeupMaxChain),
	}
	if res.Replaced {
		out["note"] = "bu sohbette bekleyen önceki uyandırma iptal edildi; yalnız bu kaldı"
	}
	return jsonResult(out)
}

// WakeupAtText is when, as the person reads it (the gateway's notice lines use it too): the clock time in zone with
// "'te" ("14:05'te"), "UTC'de" after the time when the zone is unknown, and the
// date first when it is not the same day as now.
func WakeupAtText(at, now time.Time, zone *time.Location) string {
	utc := zone == nil
	if utc {
		zone = time.UTC
	}
	at, now = at.In(zone), now.In(zone)
	clock := at.Format("15:04")
	text := clock + "'te"
	if utc {
		text = clock + " UTC'de"
	}
	if at.YearDay() != now.YearDay() || at.Year() != now.Year() {
		text = fmt.Sprintf("%d %s %s", at.Day(), cronMonthTR[at.Month()-1], text)
	}
	return text
}

// wakeupInText is a delay in words ("10 dakika", "2 saat", "1 saat 30 dakika").
func wakeupInText(d time.Duration) string {
	mins := int((d + 30*time.Second) / time.Minute)
	switch {
	case mins < 1:
		return strconv.Itoa(int(d/time.Second)) + " saniye"
	case mins < 60:
		return strconv.Itoa(mins) + " dakika"
	case mins%60 == 0:
		return strconv.Itoa(mins/60) + " saat"
	}
	return strconv.Itoa(mins/60) + " saat " + strconv.Itoa(mins%60) + " dakika"
}

// cardSummary is the card's text, in Turkish for the person: why, when (in
// words and as a clock time), where it runs and what happens if the machine is
// closed, that it may chain, and the whole note (what it will be told is the
// decision).
func (h *WakeupHost) cardSummary(req WakeupRequest) string {
	where := "Sunucuda çalışır"
	if h.Local {
		where = "Yalnız bu bilgisayar açıkken çalışır; kapalıysa 1 saat içinde açılırsa bir kez çalışır"
	}
	at := h.now().Add(req.Delay)
	var b strings.Builder
	b.WriteString("Zamanlanmış uyandırma: " + redact.Text(req.Reason) + "\n")
	b.WriteString("Zaman: " + wakeupInText(req.Delay) + " sonra (" + WakeupAtText(at, h.now(), h.Zone) + ")\n")
	b.WriteString("Nerede: " + where + "\n")
	b.WriteString(fmt.Sprintf("Zincir: Uyanınca iş bitmediyse kendini sormadan en çok %d kez daha uyandırabilir; sohbete yazınca sayaç sıfırlanır\n", WakeupMaxChain-1))
	shown := redact.Text(req.Prompt)
	if shown != req.Prompt {
		b.WriteString("Not: metindeki gizli bilgi gibi görünen kısımlar kartta maskelendi.\n")
	}
	b.WriteString("Uyanınca kendine notu:\n" + shown)
	return b.String()
}

// ShownInput implements ShownInputTool: what a call's tool_use event, the
// journal and the receipt show of its arguments. The note and the reason are
// text the model wrote; both are masked, and nothing that is not a field of the
// call shows. Arguments that are not an object, or far over the bound, show as
// {}.
func (t *scheduleWakeupTool) ShownInput(input json.RawMessage) json.RawMessage {
	empty := json.RawMessage(`{}`)
	if len(input) > 64<<10 {
		return empty
	}
	var in struct {
		DelaySeconds int    `json:"delay_seconds"`
		Reason       string `json:"reason"`
		Prompt       string `json:"prompt"`
	}
	if json.Unmarshal(input, &in) != nil {
		return empty
	}
	data, err := json.Marshal(map[string]any{
		"delay_seconds": in.DelaySeconds,
		"reason":        NoticeShownText(in.Reason, WakeupReasonMax),
		"prompt":        wakeupShownPrompt(in.Prompt),
	})
	if err != nil {
		return empty
	}
	return data
}

func wakeupShownPrompt(s string) string {
	s = redact.Text(s)
	if utf8.RuneCountInString(s) > WakeupPromptMax {
		s = string([]rune(s)[:WakeupPromptMax])
	}
	return s
}
