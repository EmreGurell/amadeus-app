package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

// PlanMaxChars caps the plan an ExitPlanMode call may present (H3.6g). The
// plan is the model's own text and goes to the card unchanged; one over the
// limit is refused with a request to shorten it rather than cut, so the person
// approves exactly what the model wrote.
const PlanMaxChars = 20000

// PlanLock keeps a native plan-mode turn read-only until its plan is approved
// (H3.6g). The loop refuses every call of a tool that is not read-only while
// it is locked (harness.WithPlanLock), before the approval gate; the
// ExitPlanMode tool opens it when the person approves the plan, and an
// approved plan is carried out in the same turn. The zero value is locked; a
// nil lock never locks.
//
// H5.1f: a turn of a chat out of plan mode may have a lock that starts off
// (NewPlanLockOff): it refuses nothing until the model enters plan mode
// itself (EnterPlanMode, Enter). Only Enter closes a lock, only the person's
// approval (Open) opens one: the model can narrow what it may do, never widen
// it.
//
// The bridge has its own lock (mcpserver.PlanLock) on its own path; the two
// never meet.
type PlanLock struct{ state atomic.Int32 }

// The lock's states; the zero value is planLocked.
const (
	planLocked int32 = iota
	// planOpen: the plan was approved (Open).
	planOpen
	// planOff: the turn started out of plan mode and has not entered it.
	planOff
)

// NewPlanLockOff is the lock of a turn that starts out of plan mode but may
// enter it (H5.1f): not locked, and ExitPlanMode on it answers as out of
// plan mode until Enter.
func NewPlanLockOff() *PlanLock {
	l := &PlanLock{}
	l.state.Store(planOff)
	return l
}

// Open lifts the lock: the person approved the plan.
func (l *PlanLock) Open() { l.state.Store(planOpen) }

// Enter closes the lock (EnterPlanMode) and reports whether it was open; a
// lock already closed, and a nil one, stay as they are.
func (l *PlanLock) Enter() bool {
	if l == nil {
		return false
	}
	for {
		s := l.state.Load()
		if s == planLocked {
			return false
		}
		if l.state.CompareAndSwap(s, planLocked) {
			return true
		}
	}
}

// Locked reports whether calls that are not read-only are still refused.
func (l *PlanLock) Locked() bool { return l != nil && l.state.Load() == planLocked }

// off reports whether the turn never entered plan mode.
func (l *PlanLock) off() bool { return l != nil && l.state.Load() == planOff }

// PlanDirectiveTR is what plan mode asks of the model (H3.6g): the gateway
// adds it to a plan-mode turn's user message, and EnterPlanMode returns it
// (H5.1f), so the two say the same.
const PlanDirectiveTR = "Bu turda plan modundasın; plan onaylanana kadar çalışma ağacı salt okunur. " +
	"Okuma araçlarıyla ve salt okunur kabuk komutlarıyla (Bash: ör. ls, cat, rg, find, git status, git diff, git log) araştır; " +
	"dosya yazma, düzenleme, bellek araçları, yönlendirme ve salt okunur olmayan komutlar reddedilir. " +
	"Planını ExitPlanMode aracıyla sun ve kullanıcının kararını bekle; onaydan önce hiçbir değişiklik yapma. " +
	"Onaylanırsa aynı turda uygula; reddedilirse nota göre düzeltip yeniden sun."

// PlanVerdict is the person's answer to a plan: approved (AcceptEdits: the
// turn goes on with file edits allowed without a card), or rejected with an
// optional note for the model.
type PlanVerdict struct {
	Approved    bool
	AcceptEdits bool
	Note        string
}

// PlanApprover puts a plan in front of the person on the other side of the
// session and blocks until they decide. callID is the ExitPlanMode call, input
// its arguments ({"plan": ...}, the card's input.plan). There is no timeout;
// ctx ending (the turn) is the only other way out, and is an error. Only the
// person may answer: no approval mode answers for them.
type PlanApprover interface {
	ApprovePlan(ctx context.Context, callID string, input json.RawMessage) (PlanVerdict, error)
}

// PlanApproverFunc adapts a function to PlanApprover.
type PlanApproverFunc func(ctx context.Context, callID string, input json.RawMessage) (PlanVerdict, error)

// ApprovePlan calls f.
func (f PlanApproverFunc) ApprovePlan(ctx context.Context, callID string, input json.RawMessage) (PlanVerdict, error) {
	return f(ctx, callID, input)
}

// Tool results the model reads; kept here so the loop's refusal and the tool
// speak the same way.
const (
	planApprovedTR          = "Kullanıcı planı onayladı; plan modu bu tur için kapandı. Şimdi planı uygula."
	planApprovedEditsTR     = " Dosya düzenlemeleri bu oturumda onay sormadan geçer."
	planAlreadyApprovedTR   = "Plan bu turda zaten onaylandı; plan modu kapalı. Uygulamaya devam et."
	planRejectedTR          = "Kullanıcı planı reddetti. Plan modunda kal: yalnız okuma araçlarıyla gerekeni araştır, planı düzelt ve yeniden ExitPlanMode ile sun."
	planRejectedNoteLeadTR  = "\n\nKullanıcının notu (kullanıcının kendi yazdığı, olduğu gibi):\n<<<\n"
	planRejectedNoteTrailTR = "\n>>>"
	// PlanLockedTR is what a call refused by the plan lock returns (H5.1d:
	// the native lock and the bridge's say the same, see PlanLockedMessage).
	PlanLockedTR = "plan modu açık: plan onaylanana kadar çalışma ağacı salt okunur. Yalnız okuma araçları ve salt okunur kabuk komutları " +
		"(ör. ls, cat, rg, git status, git diff, git log) çalışır; dosya yazma, düzenleme, bellek ve diğer komutlar reddedilir. " +
		"Araştırmayı bunlarla yap, planını ExitPlanMode ile sun ve onayı bekle."
	planLockedWhyTR = " Bu komut salt okunur sayılmadı: "
	// planOffTR is ExitPlanMode's answer on a turn that is not in plan mode
	// (NewExitPlanModeOutsidePlan).
	planOffTR = "plan modu bu turda kapalı: ExitPlanMode yalnız plan modunda kullanılır. Onaya sunulacak bir plan gerekmiyor; " +
		"isteği doğrudan sürdür (değişiklikler her zamanki onay kurallarından geçer)."
)

// PlanRejectLimit is how many times a turn's plan is put to the person
// (H7.1e, live finding B9: a small model presented its plan again after every
// rejection, 16 cards in ten minutes): once it has been rejected this often in
// the turn, ExitPlanMode answers PlanRejectedTooOftenTR without a card. The
// bridge's plan approval keeps the same limit (mcpserver).
const PlanRejectLimit = 2

// PlanRejectedTooOftenTR is ExitPlanMode's answer once the turn's plan was
// rejected PlanRejectLimit times.
const PlanRejectedTooOftenTR = "Plan bu turda iki kez reddedildi; yeniden sunma. Kullanıcının geri bildirimini bekle: " +
	"turu şimdi bitir, gerekirse kullanıcıya planı nasıl değiştirmek istediğini kısaca sor."

// PlanRejectedTooOftenMessage is PlanRejectedTooOftenTR with the person's
// last note (as the rejection gave it), when there was one.
func PlanRejectedTooOftenMessage(lastNote string) string {
	if note := strings.TrimSpace(lastNote); note != "" {
		return PlanRejectedTooOftenTR + planRejectedNoteLeadTR + note + planRejectedNoteTrailTR
	}
	return PlanRejectedTooOftenTR
}

// PlanLockedMessage is PlanLockedTR with why, when not empty: which part of a
// shell command kept it from being read-only (approval.CallTier).
func PlanLockedMessage(why string) string {
	if why == "" {
		return PlanLockedTR
	}
	return PlanLockedTR + planLockedWhyTR + why + "."
}

type exitPlanModeTool struct {
	approver PlanApprover
	lock     *PlanLock
	// off: a turn out of plan mode (NewExitPlanModeOutsidePlan).
	off bool

	// The turn's rejections (H7.1e, PlanRejectLimit) and the person's last
	// note with one. The tool is built per turn (engine.Build), so the count
	// is the turn's.
	mu       sync.Mutex
	rejected int
	lastNote string
}

// NewExitPlanModeOutsidePlan is ExitPlanMode on a turn of a chat with a plan
// switch that is not in plan mode (H5.1d): the same name and schema bytes as
// the plan-mode tool, so the chat's tool definitions do not change when the
// switch flips (N4, the prompt cache prefix), and every call is refused with
// a pointer back to the task. Read-only, so it raises no card where the gate
// knows the tool (approval.WithPlanTool).
func NewExitPlanModeOutsidePlan() Tool {
	return &exitPlanModeTool{off: true}
}

// NewExitPlanMode builds the ExitPlanMode tool of a native plan-mode turn:
// approver asks the person, lock is the turn's plan lock, opened on approval.
// Registered on such a turn (engine.Request.PlanApprover); the chat's other
// turns register NewExitPlanModeOutsidePlan in its place (H5.1d), and a
// session without a plan switch has neither, so its tool list keeps its bytes.
//
// Not parallel-safe on purpose: it is a barrier, so a write the model asked
// for after it in the same response runs only once the plan is decided.
func NewExitPlanMode(approver PlanApprover, lock *PlanLock) Tool {
	return &exitPlanModeTool{approver: approver, lock: lock}
}

func (t *exitPlanModeTool) Name() string { return ToolExitPlanMode }

// ReadOnly implements ReadOnlyTool: presenting a plan changes nothing, so the
// plan lock lets it through and it raises no approval card of its own (it is
// in approval's readOnly list); the plan card is its own.
func (t *exitPlanModeTool) ReadOnly() bool { return true }

func (t *exitPlanModeTool) Schema() Schema {
	return Schema{
		Name: ToolExitPlanMode,
		Description: "Plan modunda hazırladığın planı kullanıcının onayına sunar ve kararını bekler. " +
			"Plan modunda yalnız okuma araçları çalışır; değişiklik yapmadan önce planını bununla sun. " +
			"Onaylanırsa aynı turda uygulamaya geç; reddedilirse kullanıcının notuna göre düzelt ve yeniden sun. " +
			"Plan metni Markdown olabilir: ne yapacağını, hangi dosyalara dokunacağını ve sırayı kısa ve somut yaz.",
		Parameters: json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "plan": {"type": "string", "minLength": 1, "maxLength": %d, "description": "Onaya sunulan plan (Markdown)."}
  },
  "required": ["plan"],
  "additionalProperties": false
}`, PlanMaxChars)),
	}
}

func (t *exitPlanModeTool) Execute(ctx context.Context, input json.RawMessage) Result {
	// A turn out of plan mode that never entered it (H5.1d, H5.1f): there is
	// no plan to approve.
	if t.off || t.lock.off() {
		return Fail(ClassDenied, "%s", planOffTR)
	}
	var in struct {
		Plan *string `json:"plan"`
	}
	// Lenient on purpose: a field the model added is ignored, as is a
	// non-object; only the plan matters.
	if err := json.Unmarshal(input, &in); err != nil {
		return Fail(ClassInvalidInput, "plan metnini ver: {\"plan\": \"...\"}")
	}
	plan := ""
	if in.Plan != nil {
		plan = strings.TrimSpace(*in.Plan)
	}
	if plan == "" {
		return Fail(ClassInvalidInput, "plan metnini ver: plan alanı boş olamaz")
	}
	if n := utf8.RuneCountInString(plan); n > PlanMaxChars {
		return Fail(ClassInvalidInput, "plan çok uzun (%d karakter, en çok %d); kısaltıp yeniden sun", n, PlanMaxChars)
	}
	if !t.lock.Locked() {
		return Ok(planAlreadyApprovedTR)
	}
	if t.approver == nil {
		return Fail(ClassDenied, "bu oturumda planı onaylayacak kimse yok")
	}
	t.mu.Lock()
	rejected, lastNote := t.rejected, t.lastNote
	t.mu.Unlock()
	if rejected >= PlanRejectLimit {
		// Rejected enough this turn: no card, the turn ends on the person's
		// feedback (H7.1e).
		return Fail(ClassDenied, "%s", PlanRejectedTooOftenMessage(lastNote))
	}
	card, _ := json.Marshal(map[string]string{"plan": plan})
	verdict, err := t.approver.ApprovePlan(ctx, ToolCallID(ctx), card)
	if err != nil {
		return Fail(ClassDenied, "plan onayı alınamadı: %v", err)
	}
	if !verdict.Approved {
		note := strings.TrimSpace(verdict.Note)
		t.mu.Lock()
		t.rejected++
		if note != "" {
			t.lastNote = note
		}
		t.mu.Unlock()
		out := planRejectedTR
		if note != "" {
			out += planRejectedNoteLeadTR + note + planRejectedNoteTrailTR
		}
		return Fail(ClassDenied, "%s", out)
	}
	t.lock.Open()
	out := planApprovedTR
	if verdict.AcceptEdits {
		out += planApprovedEditsTR
	}
	return Ok(out)
}
