package tools

import (
	"context"
	"encoding/json"
	"strings"
)

// PlanReasonMaxChars caps the reason an EnterPlanMode call records (H5.1f):
// a note for the person and the audit, not a plan.
const PlanReasonMaxChars = 500

// PlanEntered is told that the model entered plan mode (EnterPlanMode), with
// its reason (trimmed, cut to PlanReasonMaxChars, possibly empty), after the
// turn's lock closed. The gateway's native main chat keeps the chat in plan
// mode past the turn and tells the client. An error means that record could
// not be kept durably: the turn is locked all the same, and the tool says so
// instead of promising the later turns.
type PlanEntered func(ctx context.Context, reason string) error

const (
	planEnteredTR = "Plan moduna geçildi. " + PlanDirectiveTR +
		" Plan modu sonraki turlarda da sürer: ExitPlanMode ile sunduğun plan onaylanana ya da kullanıcı plan modunu kapatana kadar."
	planEnteredUnsavedTR = "Plan moduna geçildi. " + PlanDirectiveTR +
		" Uyarı: plan modu bu süreçte açık; kalıcı kaydedilemedi, gateway yeniden başlarsa sürmeyebilir. " +
		"Bu turda ve gateway çalıştıkça sonraki turlarda ExitPlanMode ile sunduğun plan onaylanana ya da kullanıcı plan modunu kapatana kadar sürer."
	planAlreadyOnTR = "Bu turda zaten plan modundasın; değişen bir şey yok. Araştırmaya devam et ve planını ExitPlanMode ile sun."
	planNoPersonTR  = "plan moduna girilemez: bu turda plan onaylayacak kullanıcı yok (otomatik ya da başsız bir tur). " +
		"İsteği her zamanki onay kurallarıyla sürdür; önce kullanıcıya danışman gerekiyorsa planını yanıtında yaz ve dur."
)

type enterPlanModeTool struct {
	lock    *PlanLock
	entered PlanEntered
}

// NewEnterPlanMode builds EnterPlanMode (H5.1f): the model puts its own turn
// into plan mode, without a card - it only narrows what the turn may do. lock
// is the turn's plan lock (NewPlanLockOff on a turn out of plan mode) and
// entered is told of each entry. Without either there is nobody to approve a
// plan (an automatic turn, a compaction): every call is refused with a
// pointer back to the task, and nothing closes. Already locked: harmless,
// said so. The schema is the same either way, so the chat's tool list does not
// change between such turns (N4).
//
// Its tier is write (it changes the session's stored plan state), so it is no
// read tool anywhere; the plan lock lets it through by name
// (harness.planRefusal), and the gate passes it without a card where the
// session registers it (approval.WithPlanTool). Not parallel-safe: it is a
// barrier, so a write the model asked for after it in the same response
// meets the closed lock.
func NewEnterPlanMode(lock *PlanLock, entered PlanEntered) Tool {
	return &enterPlanModeTool{lock: lock, entered: entered}
}

func (t *enterPlanModeTool) Name() string { return ToolEnterPlanMode }

// Tier implements TieredTool.
func (t *enterPlanModeTool) Tier() Tier { return TierWrite }

func (t *enterPlanModeTool) Schema() Schema {
	return Schema{
		Name: ToolEnterPlanMode,
		Description: "Plan moduna geçer: bu andan itibaren çalışma ağacı salt okunur olur; yalnız okuma araçları ve salt okunur kabuk komutları çalışır. " +
			"Büyük, riskli ya da belirsiz bir değişiklikten önce önce araştırıp kullanıcıya bir plan sunmak istediğinde kullan. " +
			"Onay gerekmez; yetkiyi yalnız daraltır. Plan modundan yalnız ExitPlanMode ile sunduğun plan kullanıcı tarafından onaylanınca çıkılır; " +
			"tur biterse plan modu sonraki turda da sürer.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "reason": {"type": "string", "maxLength": 500, "description": "Neden plan moduna geçtiğin (kısa, isteğe bağlı)."}
  },
  "additionalProperties": false
}`),
	}
}

func (t *enterPlanModeTool) Execute(ctx context.Context, input json.RawMessage) Result {
	if t.lock.Locked() {
		return Ok(planAlreadyOnTR)
	}
	if t.lock == nil || t.entered == nil {
		return Fail(ClassDenied, "%s", planNoPersonTR)
	}
	// Lenient on purpose: the reason is a note, so a missing or malformed one
	// still enters.
	var in struct {
		Reason any `json:"reason"`
	}
	_ = json.Unmarshal(input, &in)
	reason, _ := in.Reason.(string)
	reason = strings.TrimSpace(reason)
	if r := []rune(reason); len(r) > PlanReasonMaxChars {
		reason = strings.TrimSpace(string(r[:PlanReasonMaxChars]))
	}
	if !t.lock.Enter() {
		return Ok(planAlreadyOnTR)
	}
	if err := t.entered(ctx, reason); err != nil {
		return Ok(planEnteredUnsavedTR)
	}
	return Ok(planEnteredTR)
}
