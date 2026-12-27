package mcpserver

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// PlanApprovalToolName is the tool Claude's CLI is pointed at with
// --permission-prompt-tool (as mcp__amadeus__plan_approval). In plan mode the
// CLI only offers ExitPlanMode to a headless session when a permission prompt
// tool is given (measured against claude 2.1.310), and it then sends every
// permission question for ExitPlanMode here. The CLI keeps this tool out of the
// model's own tool list (measured), so it is not something the model calls.
const PlanApprovalToolName = "plan_approval"

// PlanLock keeps a plan-mode turn read-only on this server's side until its
// plan is approved. The registry of such a turn is the full one, because an
// approved plan continues in the same turn and has to be able to write; the CLI
// already refuses an MCP tool without readOnlyHint in plan mode, and this is
// the second wall behind it. The zero value is locked.
type PlanLock struct {
	open atomic.Bool
	// The turn's plan rejections (H7.1e, planRejectLimit) and the person's
	// last note with one: the lock is the turn's, so the count is too.
	mu       sync.Mutex
	rejected int
	lastNote string
	// The turn's one plan question at a time (H7.1e fix round 1, finding 4):
	// the count's check and the approval are one step, so concurrent requests
	// cannot all pass the check before any rejection is counted. A slot of
	// its own, not mu: a request waiting for it holds nothing the lock's other
	// users (Locked, Open, the count) take.
	askOnce sync.Once
	ask     chan struct{}
}

// acquireAsk takes the turn's plan-question slot, waiting behind a question
// out; ctx (the request's: the turn's cancellation) lets a waiter go. release
// gives the slot back. A nil lock has no slot: nothing to take.
func (l *PlanLock) acquireAsk(ctx context.Context) (release func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	l.askOnce.Do(func() { l.ask = make(chan struct{}, 1) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case l.ask <- struct{}{}:
		return func() { <-l.ask }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// rejections is how many times the turn's plan was rejected, and the last
// note given with one.
func (l *PlanLock) rejections() (int, string) {
	if l == nil {
		return 0, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rejected, l.lastNote
}

// reject counts a rejection of the turn's plan, with its note.
func (l *PlanLock) reject(note string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rejected++
	if note != "" {
		l.lastNote = note
	}
}

// The turn's plan limit (H7.1e): the native ExitPlanMode's, so both paths
// stop asking after the same number of rejections and say the same.
const (
	planRejectLimit        = tools.PlanRejectLimit
	planRejectedTooOftenTR = tools.PlanRejectedTooOftenTR
)

// Open lifts the lock for the rest of the turn.
func (l *PlanLock) Open() { l.open.Store(true) }

// Locked reports whether writes are still refused. A nil lock never locks.
func (l *PlanLock) Locked() bool { return l != nil && !l.open.Load() }

// PlanDecision is a human's answer to a plan. Mode is the mode the turn goes on
// in after an approval ("default" or "acceptEdits"); Message is the note that
// goes back to the model with a rejection.
type PlanDecision struct {
	Approved bool
	Mode     string
	Message  string
}

// PlanApprover asks a human about a plan and blocks until they answer. toolUseID
// is the CLI's id of the ExitPlanMode call and input its arguments (the plan).
type PlanApprover func(ctx context.Context, toolUseID string, input json.RawMessage) (PlanDecision, error)

// PlanTextFallback returns the text the model wrote just before calling
// ExitPlanMode (toolUseID is that call), or "" when there is none.
type PlanTextFallback func(ctx context.Context, toolUseID string) string

// WithPlanTextFallback sets where the plan comes from when the CLI sent none
// and the turn wrote no plan file.
func WithPlanTextFallback(f PlanTextFallback) Option {
	return func(s *Server) { s.planFallback = f }
}

// WithPlanMode makes this server a plan-mode bridge: tools that are not
// read-only are refused until approve has approved a plan, and the
// plan_approval tool answers the CLI's permission questions through approve.
func WithPlanMode(lock *PlanLock, approve PlanApprover) Option {
	return func(s *Server) { s.planLock, s.planApprover = lock, approve }
}

var planApprovalSchema = json.RawMessage(`{"type":"object","properties":{"tool_name":{"type":"string"},"input":{"type":"object"},"tool_use_id":{"type":"string"}},"required":["tool_name","input"]}`)

func (s *Server) planApprovalTool() mcpTool {
	return mcpTool{
		Name:        PlanApprovalToolName,
		Description: "Permission prompt for the Claude CLI. Not for the model.",
		InputSchema: planApprovalSchema,
	}
}

// planLockedTR is the bridge's plan-lock refusal (H5.1d): what the native
// lock says (tools.PlanLockedTR), in the words this server always used to
// start it with.
const planLockedTR = "plan modunda çalışma ağacı plan onaylanana kadar salt okunur: yalnız okuma araçları ve salt okunur kabuk komutları " +
	"(ör. ls, cat, rg, git status, git diff, git log) çalışır; önce planı ExitPlanMode ile sun ve onayını bekle."

// refusePlanWrite reports the tool result for a call that plan mode does not
// allow yet, and whether the call was refused. Like the native lock it reads
// the call's tier (approval.CallTier, H5.1d) from the gate's session root: a
// read-only Bash command passes on to the gate, any other call that is not
// read is refused here, before any card, mode or grant. No gate, no root: no
// Bash call is read.
//
// What reaches this from Claude's CLI is unchanged: the CLI refuses an MCP
// tool without readOnlyHint in plan mode on its own (PlanLock), and Bash has
// no hint, so a plan-mode CLI does not send Bash here. This wall decides for
// any other client of a plan-mode server.
func (s *Server) refusePlanWrite(call tools.Call) (tools.Result, bool) {
	if !s.planLock.Locked() {
		return tools.Result{}, false
	}
	tool, _ := s.registry.Get(call.Name)
	tier, why := approval.CallTier(tool, call, s.gate.Root())
	if tier == tools.TierRead {
		return tools.Result{}, false
	}
	msg := planLockedTR
	if why != "" {
		msg += " Bu komut salt okunur sayılmadı: " + why + "."
	}
	return tools.Fail(tools.ClassDenied, "%s", msg), true
}

// handlePlanApproval answers the CLI's permission question. The reply is the
// JSON the CLI expects from a permission prompt tool, as the tool's text:
// {behavior: allow, updatedInput, updatedPermissions} or {behavior: deny,
// message}. An approval switches the CLI's own mode (setMode) so the model
// leaves plan mode in this turn.
func (s *Server) handlePlanApproval(ctx context.Context, args json.RawMessage) tools.Result {
	var q struct {
		ToolName  string          `json:"tool_name"`
		Input     json.RawMessage `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
	}
	if err := json.Unmarshal(args, &q); err != nil {
		return planReply(map[string]any{"behavior": "deny", "message": "izin isteği çözümlenemedi"})
	}
	// A legacy prefixed name (mcp__amadeus__write_file) is the same tool.
	if toolName := tools.CanonicalToolName(q.ToolName); toolName == MCPToolName(tools.ToolWrite) || toolName == MCPToolName(tools.ToolEdit) {
		// The CLI asks before a write in plan mode: the plan file is the only
		// one that is allowed.
		if s.planFiles.Allows(strings.TrimPrefix(toolName, MCPToolName("")), q.Input) {
			return planReply(map[string]any{"behavior": "allow", "updatedInput": q.Input})
		}
		return planReply(map[string]any{"behavior": "deny", "message": "Plan modunda yalnız plans/*.md dosyası yazılabilir: " + q.ToolName})
	}
	if q.ToolName != approval.ToolExitPlanMode {
		return planReply(map[string]any{"behavior": "deny", "message": "Bu araç plan köprüsünde izinli değil: " + q.ToolName})
	}
	input := q.Input
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	// The CLI sends no plan (measured): the plan is then this turn's plan file,
	// and failing that the text the model wrote before calling ExitPlanMode.
	// The CLI is given back its own input below.
	shown, source := input, "none"
	if strings.TrimSpace(planText(input)) != "" {
		source = "input"
	} else if text := s.planFiles.planFileText(input); strings.TrimSpace(text) != "" {
		shown, source = withPlan(input, text), "file"
	} else if s.planFallback != nil {
		if text := s.planFallback(ctx, q.ToolUseID); strings.TrimSpace(text) != "" {
			shown, source = withPlan(input, strings.TrimSpace(text)), "text"
		}
	}
	logPlanInputShape(input, source)
	// One question per turn at a time: a request behind another one checks the
	// count after the other was answered. A cancelled request (the turn's) is
	// let go without a card or a counted rejection.
	release, err := s.planLock.acquireAsk(ctx)
	if err != nil {
		return planReply(map[string]any{"behavior": "deny", "message": "Plan onayı alınamadı: " + err.Error()})
	}
	defer release()
	if n, lastNote := s.planLock.rejections(); n >= planRejectLimit {
		// Rejected enough this turn (H7.1e): denied without a card, the turn
		// ends on the person's feedback.
		message := planRejectedTooOftenTR
		if lastNote != "" {
			message += " Kullanıcının son notu: " + lastNote
		}
		return planReply(map[string]any{"behavior": "deny", "message": message})
	}
	d, err := s.planApprover(ctx, q.ToolUseID, shown)
	if err != nil {
		return planReply(map[string]any{"behavior": "deny", "message": "Plan onayı alınamadı: " + err.Error()})
	}
	if !d.Approved {
		note := strings.TrimSpace(d.Message)
		s.planLock.reject(note)
		message := "Kullanıcı planı reddetti. Plan modunda kal ve planı düzelt."
		if note != "" {
			message += " Kullanıcının notu: " + note
		}
		return planReply(map[string]any{"behavior": "deny", "message": message})
	}
	mode := d.Mode
	if mode == "" {
		mode = approval.PlanModeDefault
	}
	s.planLock.Open()
	if mode == approval.PlanModeAcceptEdits && s.gate != nil {
		s.gate.AcceptEdits()
	}
	return planReply(map[string]any{
		"behavior":     "allow",
		"updatedInput": input,
		"updatedPermissions": []map[string]any{
			{"type": "setMode", "mode": mode, "destination": "session"},
		},
	})
}

func planReply(v map[string]any) tools.Result {
	out, _ := json.Marshal(v)
	return tools.Result{Output: string(out)}
}

// logPlanInputShape records which fields the CLI put in the ExitPlanMode
// permission question (names and whether the plan is filled, never its text),
// so what the CLI sends can be told apart from what the gateway fills in.
func logPlanInputShape(input json.RawMessage, source string) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var plan string
	_ = json.Unmarshal(fields["plan"], &plan)
	log.Printf("mcpserver: ExitPlanMode izin isteği alanları=%v plan_dolu=%t kaynak=%s", keys, strings.TrimSpace(plan) != "", source)
}
