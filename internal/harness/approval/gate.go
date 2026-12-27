package approval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/tools"
)

// ToolExitPlanMode is the Tool of a plan approval: Claude's own plan-presenting
// tool, asked through the same broker as a tool call but never granted beyond
// the one call (see OnceOnly).
const ToolExitPlanMode = "ExitPlanMode"

// Decision is the gate outcome or the answer delivered by an Asker.
type Decision string

const (
	// DecisionOnce permits this call only.
	DecisionOnce Decision = "once"
	// DecisionSession permits matching signatures for the rest of this session.
	DecisionSession Decision = "session"
	// DecisionAlways permits matching signatures permanently (allowlist file).
	DecisionAlways Decision = "always"
	// DecisionDeny refuses this call.
	DecisionDeny Decision = "deny"
	// DecisionAuto is recorded when no human was asked - a read-only tool, or
	// a signature already permitted. Only the broker may return it for a
	// trusted live-mode resolution; ValidDecision rejects it over the wire.
	DecisionAuto Decision = "auto"
	// DecisionBlocked is recorded when the blocklist refused the call outright.
	DecisionBlocked Decision = "blocked"
)

// ValidDecision reports whether d is something a human is allowed to answer.
//
// DecisionAuto and DecisionBlocked are audit outcomes the gate records itself;
// accepting either over the wire would let a caller mark a call "nobody was
// asked" after the fact, which is exactly the record that must stay truthful.
func ValidDecision(d Decision) bool {
	switch d {
	case DecisionOnce, DecisionSession, DecisionAlways, DecisionDeny:
		return true
	default:
		return false
	}
}

// NewID mints an approval id. Random rather than sequential: ids travel to the
// dashboard and back as the address of a decision, and a guessable address
// invites answering someone else's question.
func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is not recoverable here and must not silently
		// produce a colliding id, so fall back to something still unique per
		// process-nanosecond rather than to a constant.
		return fmt.Sprintf("ap-%d", time.Now().UnixNano())
	}
	return "ap-" + hex.EncodeToString(b[:])
}

// Asker presents a Request to a human and returns their decision.
//
// It blocks for as long as it takes. There is no timeout, and that is a
// decision rather than an omission: Hermes fails closed after 300s, which in a
// night-run means the agent gets refused at 3am, gives up half-finished, and
// there is nothing to look at in the morning. Waiting turns "the task failed"
// into "the task is paused", and a paused task can be resumed from the same
// worktree (which Amadeus#8 already keeps).
//
// Cancellation still works: an Asker must return ctx.Err() when the context is
// cancelled, so killing the session does not leave a goroutine parked forever.
type Asker interface {
	Ask(ctx context.Context, req Request) (Decision, error)
}

// AskerFunc adapts a function to Asker.
type AskerFunc func(ctx context.Context, req Request) (Decision, error)

// Ask calls f.
func (f AskerFunc) Ask(ctx context.Context, req Request) (Decision, error) { return f(ctx, req) }

// DenyAll refuses everything that needs approval. The correct Asker for a
// context where nobody can answer and silence must not mean yes.
var DenyAll Asker = AskerFunc(func(context.Context, Request) (Decision, error) {
	return DecisionDeny, nil
})

// Record is one audit line. Appended as JSONL, the same append-only shape
// internal/receipt and internal/memory/approval already use.
type Record struct {
	Time      time.Time `json:"time"`
	SessionID string    `json:"session_id,omitempty"`
	Tool      string    `json:"tool"`
	// Via is the proxy the call came through (Request.Via, H2.9d).
	Via       string   `json:"via,omitempty"`
	Signature string   `json:"signature,omitempty"`
	Decision  Decision `json:"decision"`
	Risk      Risk     `json:"risk,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	// Rule names the permission rule(s) that decided the call (H5.1c): the
	// deny or ask rule, or the allow rules that covered it, comma-separated.
	Rule string `json:"rule,omitempty"`
	// Sandbox is the state of the Bash cage when the call was decided: on or
	// unavailable (H5.2b), or bypassed for the card that let one command out of
	// it (H5.2e); absent means off. Set on Bash calls only, from the
	// gateway's setting; never any content of the command.
	Sandbox string `json:"sandbox,omitempty"`
}

// ExternalClassifier classifies a call that an OA-02 mediation layer's
// alias scheme (internal/mcpmediation) identifies as an external MCP tool
// call - see internal/mcpapproval.Classifier for the concrete
// implementation (binding/policy-aware, not something this package knows
// about). Returns ok=false for any call it does not recognize, in which
// case the Gate falls through to the native Classify - an alias namespace
// it does not own is not this classifier's to answer for.
type ExternalClassifier interface {
	ClassifyExternal(call tools.Call) (Request, bool)
}

// ExternalClassifierFunc adapts a function to ExternalClassifier.
type ExternalClassifierFunc func(call tools.Call) (Request, bool)

// ClassifyExternal calls f.
func (f ExternalClassifierFunc) ClassifyExternal(call tools.Call) (Request, bool) { return f(call) }

// Gate decides whether a tool call may run.
type Gate struct {
	asker     Asker
	allowlist *Allowlist
	auditPath string
	external  ExternalClassifier
	// agentID scopes this Gate's own "always" grants (OA-06) - which agent
	// they are written for and which agent's existing grants they may reuse.
	// Empty for an identity-less bridge session (e.g. mcp.go's raw endpoint
	// with no agent_id query param); such a Gate can still match a pre-OA-06
	// global allowlist entry, just never a different agent's scoped one.
	agentID        string
	pathAccess     PathAccess
	pathSessions   *PathSessions
	pathSessionKey string
	mode           atomic.Value
	inherited      atomic.Bool
	inheritedBase  agents.ApprovalMode
	acceptEdits    atomic.Bool
	automatic      map[string]string
	workdir        string
	// planTool marks this Gate's session as a native plan-mode turn, the one
	// session ExitPlanMode is registered in (WithPlanTool, H3.6g).
	planTool bool
	// goalTool marks this Gate's session as the native main chat, the one
	// session the goal tools are registered in (WithGoalTool, H7.1a).
	goalTool bool
	// cronTool marks this Gate's session as one that registers CronCreate and
	// CronDelete (WithCronTool, H7.2b).
	cronTool bool
	// wakeupTool marks this Gate's session as one that registers
	// ScheduleWakeup (WithWakeupTool, H7.2c).
	wakeupTool bool
	// pluginRequestTool marks this Gate's session as one that registers
	// RequestPluginInstall (WithPluginRequestTool, H8.2-4).
	pluginRequestTool bool
	// memoryView is the session's memory view (WithMemoryView, H4.1b): a
	// Memory write naming no layer is signed for where the tool sends it.
	memoryView memory.View
	// rules are the permission rules (WithRules, H5.1c); nil applies the
	// built-in table alone.
	rules *RuleSet
	// askExpiry ends some tools' cards (WithAskExpiry, H7.3e-1a fix 1); nil:
	// every card waits for its answer.
	askExpiry *AskExpiry
	// noCards are the tools whose ask rules refuse (WithoutCards).
	noCards []string
	// neverAsk is a gate with no ask at all (WithNeverAsk).
	neverAsk    bool
	neverAskFor string

	mu sync.Mutex
	// session holds signatures granted for this session only. Lost on restart
	// by design - "for this session" has to mean something.
	session map[string]bool
	// preApproved holds signatures granted up front, e.g. by a night task
	// that said "you may run go test and commit without asking".
	preApproved map[string]bool
	// turnReads holds the environment files (resolved) a card approved
	// reading in this turn (K4): not asked about again until the turn ends
	// (the gate's life, or ForgetTurnReads).
	turnReads map[string]bool
	// noTurnReads keeps turnReads empty (WithoutTurnReads): the gate's turns
	// end without it being told, so every environment file read asks.
	noTurnReads bool
	// hooks are the user's PreToolUse commands (WithHooks); nil: none.
	hooks HookSource
	// hookWarn is where a hook that could not run is said in the chat
	// (WithHookWarn); nil: the log alone.
	hookWarn tools.HookWarn
}

// Option configures a Gate.
type Option func(*Gate)

// WithAllowlist gives the Gate a persistent store for "always" decisions.
// Without it, "always" behaves like "session" and nothing is written to disk.
func WithAllowlist(a *Allowlist) Option {
	return func(g *Gate) { g.allowlist = a }
}

// WithAgentID scopes this Gate's "always" grants to one agent (OA-06). A
// Gate built without it behaves exactly like every Gate did before this
// option existed: its own "always" decisions land as pre-OA-06 global
// entries (empty AgentID), matching whatever caller was too identity-less
// to know better - see buildGate's own single call site for why every real
// session gets a real one.
func WithAgentID(id string) Option {
	return func(g *Gate) { g.agentID = id }
}

// WithMemoryView tells the Gate the session's memory view, the one its
// Memory tool is bound to (H4.1b). A write that names no layer goes to the
// view's narrowest (memory.View.DefaultWriteScope) and must be signed - and
// matched against grants - as that layer, not as the shared one. Without it
// the view is the shared one alone, as Classify assumes.
func WithMemoryView(v memory.View) Option {
	return func(g *Gate) { g.memoryView = v }
}

// WithRules gives the Gate its permission rules (H5.1c): the built-in table
// and the user's rules file, reloaded when the file changes. Without it the
// Gate applies the built-in table alone.
func WithRules(rs *RuleSet) Option {
	return func(g *Gate) { g.rules = rs }
}

func (g *Gate) ruleSnapshot() *ruleSnapshot {
	if g.rules == nil {
		return builtin()
	}
	return g.rules.current()
}

// WithAudit appends every decision to path as JSONL.
func WithAudit(path string) Option {
	return func(g *Gate) { g.auditPath = path }
}

// WithExternalClassifier lets an OA-02 mediation layer classify external
// MCP tool calls (alias names it resolved from an agent's assigned skills)
// instead of falling through to Classify's generic "unknown tool" branch.
// WouldAsk and Evaluate both go through the same classify() helper, so a UI
// preview and the actual execution decision can never disagree about what a
// call is (design doc 5.3's "UI önce farklı, execute sonra farklı
// sınıflandırma görmemeli").
func WithExternalClassifier(c ExternalClassifier) Option {
	return func(g *Gate) { g.external = c }
}

// WithPlanTool tells the Gate its session registers the native ExitPlanMode
// tool (H3.6g): only then is an ExitPlanMode call passed without an approval
// card, because presenting a plan changes nothing and the plan is its own
// card (an approval card on top of it would ask permission to ask). The same
// for EnterPlanMode (H5.1f), registered beside it: entering plan mode only
// narrows. A Gate built without it classifies both as the unknown tools they
// are in that session, exactly as before the native plan mode existed.
func WithPlanTool() Option {
	return func(g *Gate) { g.planTool = true }
}

// WithGoalTool tells the Gate its session registers the goal tools (H7.1a,
// the native main chat): their calls pass without a card, because the tools
// open the person's card themselves where one is needed (CreateGoal, a
// budget raise; Confirm) - a gate card in front of it would ask permission to
// ask - and the rest only read the goal or narrow it. A Gate built without it
// classifies them as the unknown tools they are in that session.
func WithGoalTool() Option {
	return func(g *Gate) { g.goalTool = true }
}

// WithCronTool tells the Gate its session registers CronCreate and CronDelete
// (H7.2b, the main chat with -cron-tools): their calls pass without a card,
// because CronCreate opens the person's card itself (ConfirmAs under CronRule)
// and CronDelete only removes a rule this very chat made, and says so in the
// audit. A Gate built without it classifies them as the unknown tools they
// are in that session.
func WithCronTool() Option {
	return func(g *Gate) { g.cronTool = true }
}

// WithWakeupTool tells the Gate its session registers ScheduleWakeup (H7.2c,
// the main chat with -chat-wakeup): its calls pass without a card, because the
// tool opens the person's card itself (ConfirmAs under WakeupRule) where one is
// needed, and a wakeup turn's own call inside the chain the person approved
// has none. A Gate built without it classifies the tool as the unknown write
// tool it is in that session.
func WithWakeupTool() Option {
	return func(g *Gate) { g.wakeupTool = true }
}

// WithPluginRequestTool tells the Gate its session registers
// RequestPluginInstall (H8.2-4, the main chat with -plugin-request): its calls
// pass without a card of the gate's, because the tool opens the person's own
// card (the broker's AskPluginInstall) that no approval mode, rule or grant
// can answer. A Gate built without it classifies the tool as the unknown
// write tool it is in that session.
func WithPluginRequestTool() Option {
	return func(g *Gate) { g.pluginRequestTool = true }
}

// WakeupRule is the rule id a ScheduleWakeup card carries: once-only in every
// mode, never answered by a mode, a grant or an allow rule, as an ask rule's
// card.
const WakeupRule = "wakeup"

// BrowserRule is the rule id of BrowserAct's card (H9.1b): once-only in every
// mode, as an ask rule's card.
const BrowserRule = "browser"

// ComputerRule is the rule id of the Computer tools' cards (H9.1g): once-only in
// every mode, as an ask rule's card.
const ComputerRule = "computer"

// CronRule is the rule id a CronCreate card carries: once-only in every mode,
// never answered by a mode, a grant or an allow rule, as an ask rule's card.
const CronRule = "cron"

// GoalRule is the rule id a goal card (Confirm) carries: once-only in every
// mode, never answered by a mode, a grant or an allow rule, as an ask rule's
// card (H5.1c).
const GoalRule = "goal"

// Confirm opens a card for call with summary as its line and waits for the
// person (H7.1a: CreateGoal, a goal budget raise). The card is an ask rule's
// card: opened in every approval mode, over every standing permission,
// pre-approval and allow rule; once-only, so "session" or "always" is reduced
// to once and leaves nothing behind; never answered by the broker for a mode
// (automaticMode). The decision is in the audit like any card's (Apply). A
// cancelled wait or a dead channel is a refusal.
func (g *Gate) Confirm(ctx context.Context, sessionID string, call tools.Call, summary string) Outcome {
	return g.ConfirmAs(ctx, sessionID, GoalRule, RiskWrite, call, summary)
}

// UnsandboxedRule is the rule id of the card in front of one Bash command run
// outside the cage (H5.2e): once-only in every mode, never answered by a mode, a
// grant or an allow rule. UnsandboxedTool is the name the card and its audit
// line carry: the card is not a Bash call's own (that one passed the gate
// before), and its text is not a command to be parsed.
const (
	UnsandboxedRule = "unsandboxed"
	UnsandboxedTool = "BashUnsandboxed"
)

// ConfirmUnsandboxed opens the person's card for ONE Bash command outside the
// cage. It is ConfirmAs under UnsandboxedRule: a card in every approval mode
// (full_auto too), "always" and "session" reduced to once so nothing stands
// afterwards, a refusal when the wait is cancelled. An approval is audited
// with sandbox: bypassed.
func (g *Gate) ConfirmUnsandboxed(ctx context.Context, sessionID string, call tools.Call, summary string) Outcome {
	call.Name = UnsandboxedTool
	return g.ConfirmAs(ctx, sessionID, UnsandboxedRule, RiskExec, call, summary)
}

// SendFileRule is the rule id of SendFileToUser's card (H7.3c-1).
const SendFileRule = "send-file"

// ArtifactRule is the rule id of Artifact's card (H7.3d-1).
const ArtifactRule = "artifact"

// ReadRules is what this gate says of reading path, for a tool that reads
// files on the person's behalf outside Read itself (H7.3c-1, SendFileToUser
// in call): the same decision a Read call of path meets - the path policy,
// the protected path table, the person's deny and ask rules - and, for an
// image's name, ReadMediaFile's too. A refusal in it is the result to answer
// with (audited, like any refusal). With look false only the person's rules are
// asked, which know the tool and not the path: the path policy and the table
// resolve path, and a caller that must ask the person before it looks cannot
// use them yet (fix round 1, finding 1). It opens no card and grants nothing;
// a folder Read would ask about is not told here
// (tools.Workdir.PathAccessTarget is).
func (g *Gate) ReadRules(sessionID string, call tools.Call, path string, look bool) (v tools.ReadVerdict) {
	input, err := json.Marshal(map[string]string{"path": path})
	if err != nil {
		res := tools.Fail(tools.ClassInvalidInput, "%v", err)
		v.Denied = &res
		return v
	}
	names := []string{tools.ToolRead}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		names = append(names, tools.ToolReadMediaFile)
	}
	snap := g.ruleSnapshot()
	refuse := func(decision Decision, risk Risk, rule, reason, text string) *tools.Result {
		g.record(Record{
			Time: time.Now(), SessionID: sessionID, Tool: call.Name,
			Decision: decision, Risk: risk, Reason: reason, Summary: path, Rule: rule,
		})
		res := tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s", text)
		return &res
	}
	denied := func(rule *Rule, risk Risk, name string) *tools.Result {
		return refuse(DecisionDeny, risk, rule.ID, "kural "+rule.ID+": "+rule.Reason,
			fmt.Sprintf("%s: izin kuralı %q %s çağrısını reddediyor: %s - dosya gönderilemez; onay kartı açılmaz", path, rule.ID, name, rule.Reason))
	}
	asks := func(rule *Rule) string { return "kural " + rule.ID + ": " + rule.Reason }
	calls := make([]tools.Call, len(names))
	for i, name := range names {
		calls[i] = tools.Call{ID: call.ID, Name: name, Input: input}
		switch rule := snap.strictest(snap.view(calls[i], Request{})); {
		case rule == nil:
		case rule.Decision == RuleDeny:
			v.Denied = denied(rule, RiskNone, name)
			return v
		case v.Ask == "":
			v.Ask = asks(rule)
		}
	}
	if !look {
		return v
	}
	for _, c := range calls {
		req, rule := g.prepare(snap, c)
		switch {
		case req.Risk == RiskBlocked:
			v.Blocked = refuse(DecisionBlocked, req.Risk, "", req.Reason, path+": "+req.Reason)
			return v
		case rule == nil || !rule.protected:
		case rule.Decision == RuleDeny:
			v.Denied = denied(rule, req.Risk, c.Name)
			return v
		case v.Found == "":
			v.Found = asks(rule)
		}
	}
	return v
}

// WriteRefused is what a deny rule or the path policy says against a tool of
// its own card writing path (H9.1c-2, a download): the refusal Write would get,
// nil when there is none. Ask rules are met by that card.
func (g *Gate) WriteRefused(sessionID string, call tools.Call, path string) *tools.Result {
	input, err := json.Marshal(map[string]string{"path": path, "content": ""})
	if err != nil {
		res := tools.Fail(tools.ClassInvalidInput, "%v", err)
		return &res
	}
	req, rule := g.prepare(g.ruleSnapshot(), tools.Call{ID: call.ID, Name: tools.ToolWrite, Input: input})
	decision, reason, id := DecisionBlocked, req.Reason, ""
	switch {
	case req.Risk == RiskBlocked:
	case rule != nil && rule.Decision == RuleDeny:
		decision, reason, id = DecisionDeny, "kural "+rule.ID+": "+rule.Reason, rule.ID
	default:
		return nil
	}
	g.record(Record{Time: time.Now(), SessionID: sessionID, Tool: call.Name, Decision: decision, Risk: req.Risk, Reason: reason, Summary: path, Rule: id})
	res := tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s yazılamaz: %s; dosya kaydedilmedi", path, reason)
	return &res
}

// ConfirmAs is Confirm's card under its own rule id and risk: for a tool other
// than the goal tools that asks the person itself (H7.3c-1, SendFileToUser).
func (g *Gate) ConfirmAs(ctx context.Context, sessionID, rule string, risk Risk, call tools.Call, summary string) Outcome {
	req := Request{
		ID: NewID(), SessionID: sessionID, Tool: call.Name, Input: call.Input, Risk: risk,
		Summary: summary, Signatures: []string{call.Name}, Rule: rule,
	}
	req.gate, req.toolCallID, req.expiry = g, call.ID, g.expiryOf(call.Name)
	if g.neverAsk || slices.Contains(g.noCards, tools.CanonicalToolName(call.Name)) {
		return g.neverAskRefusal(req, sessionID, rule)
	}
	defer g.takeAutomatic(req.ID)
	decision, err := g.asker.Ask(ctx, req)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		g.record(Record{
			Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via, Signature: call.Name,
			Decision: DecisionDeny, Risk: req.Risk, Reason: err.Error(), Summary: summary, Rule: rule,
		})
		return Outcome{Decision: DecisionDeny, Request: req,
			Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "onay alınamadı: %v", err)}
	}
	if decision == DecisionAuto {
		// Nobody answers this card for a mode; an automatic answer is no
		// person's.
		decision = DecisionDeny
	}
	allowed, res := g.Apply(sessionID, req, decision)
	return Outcome{Allowed: allowed, Decision: decision, Result: res, Request: req}
}

// Note writes one audit line that no card decided (H7.1a: a goal marked
// complete, with its evidence in summary): decision auto, reason as given.
func (g *Gate) Note(sessionID, tool, summary, reason string) {
	g.record(Record{Time: time.Now(), SessionID: sessionID, Tool: tool, Decision: DecisionAuto, Reason: reason, Summary: summary})
}

// WithPreApproved grants signatures up front, without asking.
//
// This is what makes "give the task in the evening, have it done by morning"
// work in practice: a task carries the permissions it is expected to need
// (`Bash:go test`, `Edit:internal/router/*`), so the typical night run
// never stops. It is the pre-approval list from Amadeus#20, using the exact
// same signature form the prompt shows and the allowlist stores - one
// vocabulary, three places.
func WithPreApproved(signatures []string) Option {
	return func(g *Gate) {
		for _, s := range signatures {
			if s = strings.TrimSpace(s); s != "" {
				// A task written before H1.2 lists `bash:go test`; store
				// the canonical form so it matches `Bash:go test`.
				g.preApproved[tools.CanonicalSignature(s)] = true
			}
		}
	}
}

// NewGate builds a Gate that asks through asker.
func NewGate(asker Asker, opts ...Option) *Gate {
	g := &Gate{
		asker:       asker,
		session:     make(map[string]bool),
		preApproved: make(map[string]bool),
	}
	for _, opt := range opts {
		opt(g)
	}
	if g.asker == nil {
		// A Gate with no way to ask must refuse, never wave things through.
		g.asker = DenyAll
	}
	return g
}

// WouldAsk reports whether call is about to stop the loop for a human
// decision, and returns the classified request.
//
// Pure: it writes no audit line and changes no state, so the caller can use it
// to prepare for a pause (persisting the conversation, for one) before Check
// actually blocks. A blocklisted call answers false - it never reaches a
// human, so nothing waits on it.
func (g *Gate) WouldAsk(call tools.Call) (Request, bool) {
	req, rule := g.prepare(g.ruleSnapshot(), call)
	switch {
	case g.neverAsk:
		return req, false // nothing waits on a person: it is refused or runs
	case req.Risk == RiskBlocked || (rule != nil && rule.Decision == RuleDeny):
		return req, false
	case rule != nil:
		return req, true
	case g.modeAllows(req) || !req.NeedsApproval():
		return req, false
	}
	ok, _ := g.permittedBy(req)
	return req, !ok
}

// prepare classifies call and applies the deny and ask rules (H5.1c), which
// come right after the blocklist: the deny or ask rule deciding the call is
// returned, nil when there is none. An ask rule's request is marked once-only
// (Request.Rule) and its Summary carries the rule's reason, the card's text
// line; a Bash command then moves to Request.Command so it stays exact.
//
// Protected paths (H5.1e) decide at the same level: a protected path's
// refusal comes first, then a deny rule, then a protected path's card, then
// an ask rule. Their rule id is protected:<id> and the card's line reads
// [korumalı yol <id>: …].
//
// Reading an environment file in the root (K4, read_ask) is a protected
// path's card too; a file whose read a card approved in this turn is not
// asked about again (unreadThisTurn).
//
// A Bash chain's card is fixed here, as the gate reads it now (pinParts): its
// parts, and the signatures a session or always answer grants.
func (g *Gate) prepare(snap *ruleSnapshot, call tools.Call) (Request, *Rule) {
	req, rule, hits := g.decideRule(snap, call)
	if req.Risk != RiskBlocked {
		g.pinParts(snap, &req, hits)
	}
	return req, rule
}

// decideRule is prepare without the card's parts; it also returns the
// protected path hits still asking in this turn.
func (g *Gate) decideRule(snap *ruleSnapshot, call tools.Call) (Request, *Rule, []protectedHit) {
	req := g.classify(call)
	if req.Risk == RiskBlocked {
		return req, nil, nil
	}
	hits, envReads := g.unreadThisTurn(g.protectedHits(call, req))
	prot := protectedRule(tools.CanonicalToolName(call.Name), hits)
	var rule *Rule
	if len(snap.rules) > 0 {
		rule = snap.strictest(snap.view(call, req))
	}
	switch {
	case prot != nil && prot.Decision == RuleDeny:
		rule = prot
	case rule != nil && rule.Decision == RuleDeny:
	case prot != nil:
		rule = prot
	}
	if rule == nil {
		return req, nil, hits
	}
	rule = g.withoutCard(call.Name, rule)
	if rule.Decision == RuleAsk {
		if tools.CanonicalToolName(req.Tool) == tools.ToolBash && req.Command == "" && req.CommandWorkdir == "" {
			req.Command = req.Summary
		}
		if rule.readAsk && req.Risk == RiskNone {
			// A read tool asks nothing otherwise: its card says what is read.
			var in struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(call.Input, &in)
			req.Risk, req.Summary = RiskPathRead, in.Path
		}
		if req.Summary == "" {
			req.Summary = tools.ShownCallSummary(req.Tool, req.Input)
		}
		req.envReads = envReads
		label := "[kural " + rule.ID
		if rule.protected {
			label = "[korumalı yol " + strings.TrimPrefix(rule.ID, protectedRulePrefix)
		}
		req.Summary = label + ": " + rule.Reason + "] " + req.Summary
	}
	req.Rule = rule.ID
	return req, rule, hits
}

// classify is the single classification path WouldAsk and Evaluate share:
// try the external classifier first (if one is configured), fall back to
// the native Classify for anything it does not recognize as one of its own
// aliases. A proxied call (tools.Call.Via, H2.9d) is classified as its target
// and only carries the proxy's name along.
func (g *Gate) classify(call tools.Call) Request {
	req := g.classifyCall(call)
	req.Via = call.Via
	return req
}

func (g *Gate) classifyCall(call tools.Call) Request {
	if tools.CanonicalToolName(call.Name) == tools.ToolBash {
		if req := Classify(call); req.Risk == RiskBlocked {
			return req
		}
	}
	if g.external != nil {
		if req, ok := g.external.ClassifyExternal(call); ok {
			req.External = true
			return req
		}
	}
	req := ClassifyIn(call, g.memoryView)
	if g.planTool && (req.Tool == tools.ToolExitPlanMode || req.Tool == tools.ToolEnterPlanMode) {
		// What a read-only tool classifies as (WithPlanTool). EnterPlanMode
		// (H5.1f) is not read-only - it changes the session's plan state - but
		// it only narrows what the session may do: no card in any mode, no
		// grant.
		req = Request{Tool: req.Tool, Input: req.Input}
	}
	if g.goalTool && isGoalTool(req.Tool) {
		// WithGoalTool: no card for the call itself; CreateGoal and a budget
		// raise open their own (Confirm).
		req = Request{Tool: req.Tool, Input: req.Input}
	}
	if g.cronTool && (req.Tool == tools.ToolCronCreate || req.Tool == tools.ToolCronDelete) {
		// WithCronTool: no card for the call itself; CronCreate opens its own.
		req = Request{Tool: req.Tool, Input: req.Input}
	}
	if g.wakeupTool && req.Tool == tools.ToolScheduleWakeup {
		// WithWakeupTool: no card for the call itself; ScheduleWakeup opens its own.
		req = Request{Tool: req.Tool, Input: req.Input}
	}
	if g.pluginRequestTool && req.Tool == tools.ToolRequestPluginInstall {
		// WithPluginRequestTool: no card for the call itself; the tool opens its own.
		req = Request{Tool: req.Tool, Input: req.Input}
	}
	if g.pathAccess != nil && !req.External {
		return g.classifyPath(call, req)
	}
	return req
}

func isGoalTool(name string) bool {
	switch name {
	case tools.ToolCreateGoal, tools.ToolGetGoal, tools.ToolUpdateGoal, tools.ToolSetGoalBudget:
		return true
	}
	return false
}

// Check decides whether call may proceed, generating the approval id itself.
//
// Returns (true, zero Result) to proceed, or (false, Result) where the Result
// is what the model should see instead of the tool's output. A refusal is
// never a Go error: the loop keeps running, the model is told it was refused,
// and it can choose another approach. That is the whole difference between a
// gate and a crash.
func (g *Gate) Check(ctx context.Context, sessionID string, call tools.Call) (bool, tools.Result) {
	out := g.Evaluate(ctx, sessionID, NewID(), call)
	return out.Allowed, out.Result
}

// CheckWithID is Check with the approval id supplied by the caller.
//
// The caller needs the id before the gate blocks: it is what the persisted
// pending session is keyed by and what the eventual decision is addressed to,
// so it cannot be minted inside the call that is already waiting.
func (g *Gate) CheckWithID(ctx context.Context, sessionID, approvalID string, call tools.Call) (bool, tools.Result) {
	out := g.Evaluate(ctx, sessionID, approvalID, call)
	return out.Allowed, out.Result
}

// Outcome is everything the gate concluded about one call.
type Outcome struct {
	Allowed bool
	// Decision is what actually happened, not just whether it passed:
	// DecisionAuto for a call nobody had to be asked about, the human's own
	// answer when there was one, DecisionBlocked for the blocklist.
	//
	// Reported because the receipt records it, and "allowed" would flatten a
	// deliberate human "always" and a pre-approved night-task signature into
	// the same line - which is exactly the distinction anyone auditing what an
	// agent was permitted to do would be looking for.
	Decision Decision
	// Result is what the model sees instead of the tool's output when the call
	// is refused. Zero when Allowed.
	Result tools.Result
	// Request is the classified call, for callers that need its signatures.
	Request Request
}

// Evaluate decides whether call may run and reports how that was decided.
func (g *Gate) Evaluate(ctx context.Context, sessionID, approvalID string, call tools.Call) Outcome {
	req, rule := g.prepare(g.ruleSnapshot(), call)
	req.ID = approvalID
	req.SessionID = sessionID
	req.gate = g
	req.toolCallID = call.ID
	req.expiry = g.expiryOf(call.Name)

	if req.Risk == RiskBlocked {
		g.record(Record{
			Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
			Decision: DecisionBlocked, Risk: req.Risk, Reason: req.Reason, Summary: req.Summary,
		})
		if req.Tool == "fs_access" {
			return Outcome{Decision: DecisionBlocked, Request: req, Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s", req.Reason)}
		}
		return Outcome{Decision: DecisionBlocked, Request: req, Result: tools.Fail(tools.ClassBlocked,
			"%s - bu komut kara listede ve onaylanamaz", req.Reason)}
	}

	// A deny rule refuses in every mode, over every grant, without a card.
	if rule != nil && rule.Decision == RuleDeny {
		reason := "kural " + rule.ID + ": " + rule.Reason
		if rule.protected {
			reason = "korunan yol " + strings.TrimPrefix(rule.ID, protectedRulePrefix) + ": " + rule.Reason
		}
		g.record(Record{
			Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
			Signature: strings.Join(req.Signatures, ","),
			Decision:  DecisionDeny, Risk: req.Risk, Reason: reason,
			Summary: req.Summary, Rule: rule.ID,
		})
		if rule.protected {
			return Outcome{Decision: DecisionDeny, Request: req, Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied,
				"korunan yol: %s; onay kartı açılmaz, izin ve mod bunu açamaz - başka bir yol dene", rule.Reason)}
		}
		return Outcome{Decision: DecisionDeny, Request: req, Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied,
			"izin kuralı %q bu çağrıyı reddediyor: %s - onay kartı açılmaz; başka bir yol dene", rule.ID, rule.Reason)}
	}

	// A gate with no ask refuses whatever needs a person: before any mode, grant
	// or pre-approval can let it through, and before anything is asked.
	if g.neverAsk && (rule != nil || req.NeedsApproval()) {
		return g.neverAskRefusal(req, sessionID, req.Rule)
	}

	// Hooks come after every refusal above (a refused call runs none) and before
	// anything that could let the call through: no mode, grant or card is over
	// a hook's block.
	if out, refused := g.runHooks(ctx, sessionID, req, call); refused {
		return out
	}

	// An ask rule skips the mode and every grant: the card is opened, once.
	if rule == nil {
		if mode := g.automaticMode(req); mode != "" {
			return g.allowByMode(req, mode)
		}

		if !req.NeedsApproval() {
			return g.allowOutcome(req, DecisionAuto)
		}

		if ok, ruleIDs := g.permittedBy(req); ok {
			reason := ""
			if len(ruleIDs) > 0 {
				reason = "kural " + strings.Join(ruleIDs, ",") + ": allow"
			}
			g.record(Record{
				Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
				Signature: strings.Join(req.Signatures, ","),
				Decision:  DecisionAuto, Risk: req.Risk, Reason: reason, Summary: req.Summary,
				Rule: strings.Join(ruleIDs, ","),
			})
			return g.allowOutcome(req, DecisionAuto)
		}
	}

	defer g.takeAutomatic(approvalID)
	decision, err := g.asker.Ask(ctx, req)
	// An asker may deliver a buffered reply after cancellation; never persist its grant.
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		// Context cancelled, or the asking channel died. Refuse: silence is
		// never consent.
		g.record(Record{
			Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
			Signature: strings.Join(req.Signatures, ","),
			Decision:  DecisionDeny, Risk: req.Risk, Reason: err.Error(), Summary: req.Summary,
			Rule: req.Rule,
		})
		return Outcome{Decision: DecisionDeny, Request: req,
			Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "onay alınamadı: %v", err)}
	}

	if decision == DecisionAuto {
		if mode := g.takeAutomatic(approvalID); mode != "" {
			return g.allowByMode(req, mode)
		}
	}
	allowed, res := g.Apply(sessionID, req, decision)
	return Outcome{Allowed: allowed, Decision: decision, Result: res, Request: req}
}

// OnceOnly reports whether an approval request may only be approved for one
// call. A bash call is once-only unless planBash can prove every command it
// runs and each of them may carry a standing permission: complex shell
// syntax, wrappers it cannot open, re-interpreters, privilege, programs like
// rm whose bare signature is too wide, target-changing options and a cd or
// workdir outside the session's write scope (N11) all are. The approval event
// carries this fact so the UI does not offer a scope the gate will silently
// reduce.
//
// The cd and workdir check needs the session root: a request still bound to
// its gate uses that gate's; one that is not (read back from disk) has no
// known scope, so any cd or workdir is once-only here. Gate.Apply and
// permitted always use the gate's own root.
func OnceOnly(req Request) bool {
	root := ""
	if req.gate != nil {
		root = req.gate.workdir
	}
	return onceOnlyAt(req, root)
}

func (g *Gate) onceOnly(req Request) bool { return onceOnlyAt(req, g.workdir) }

func onceOnlyAt(req Request, root string) bool {
	if req.Rule != "" || req.Tool == ToolExitPlanMode || req.Tool == tools.ToolEnterPlanMode || tools.IsAppControlWrite(req.Tool) {
		return true
	}
	if tools.CanonicalToolName(req.Tool) != tools.ToolBash {
		return false
	}
	return planBash(bashCommand(req), req.CommandWorkdir, root).once
}

// Apply records a decision and widens the gate to match its scope.
//
// Exported because a decision does not always come back through the Ask that
// raised it: a session paused across a gateway restart is answered by a
// process that was never blocked, and it still has to mean the same thing -
// same audit line, same session grant, same allowlist entry. Non-simple bash
// calls are the deliberate exception: their wider scope is reduced to once
// here and the reduction is written to the audit record.
func (g *Gate) Apply(sessionID string, req Request, decision Decision) (bool, tools.Result) {
	if req.Tool == "fs_access" && req.Risk == RiskBlocked {
		return false, tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s", req.Reason)
	}
	// A once-only request (an ask rule's card among them) is reduced to once
	// before any grant is made: a folder grant for this call alone, never a
	// standing one (GrantRoot) that would outlive the reduced decision.
	reduced := g.onceOnly(req) && (decision == DecisionSession || decision == DecisionAlways)
	if ValidDecision(decision) && decision != DecisionDeny {
		grant := decision
		if reduced {
			grant = DecisionOnce
		}
		if err := g.grantPath(req, grant); err != nil {
			return false, tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s", err)
		}
		g.rememberReads(req.envReads)
	}
	reason := ""
	if reduced {
		reason = fmt.Sprintf("%s kararı basit olmayan bash çağrısı için once kapsamına indirgendi", decision)
		if req.Rule != "" {
			reason = fmt.Sprintf("%s kararı kural %s (ask) gereği once kapsamına indirgendi", decision, req.Rule)
		}
		if id, ok := strings.CutPrefix(req.Rule, protectedRulePrefix); ok {
			reason = fmt.Sprintf("%s kararı korumalı yol %s gereği once kapsamına indirgendi", decision, id)
		}
	}
	g.record(Record{
		Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
		Signature: strings.Join(req.Signatures, ","),
		Decision:  decision, Risk: req.Risk, Reason: reason, Summary: req.Summary,
		Rule: req.Rule,
	})
	if reason != "" {
		return true, tools.Result{}
	}

	switch decision {
	case DecisionOnce:
		return true, tools.Result{}

	case DecisionSession:
		g.grantSession(grantSignatures(req))
		return true, tools.Result{}

	case DecisionAlways:
		// A chain grants only the commands its card asked for (K2), as pinned
		// when the card was prepared: nothing is read again now.
		store := grantSignatures(req)
		g.grantSession(store)
		if g.allowlist != nil {
			for _, s := range store {
				if err := g.allowlist.Grant(g.agentID, s, req.Summary); err != nil {
					// The call still proceeds - the user did approve it. Only
					// the persistence failed, and they will be asked again
					// next session rather than silently losing the call.
					g.record(Record{
						Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
						Signature: s, Decision: DecisionAlways,
						Reason: "kalıcı kayıt başarısız: " + err.Error(),
					})
				}
			}
		}
		return true, tools.Result{}

	default: // DecisionDeny and anything unrecognized
		return false, tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied,
			"kullanıcı bu çağrıyı reddetti; başka bir yol dene veya nedenini sor")
	}
}

func (g *Gate) grantSession(signatures []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, s := range signatures {
		g.session[tools.CanonicalSignature(s)] = true
		if g.pathSessions != nil && strings.HasPrefix(s, "fsroot:") {
			g.pathSessions.grant(g.pathSessionKey, s)
		}
	}
}

// permitted reports whether this exact call may use a standing permission.
func (g *Gate) permitted(req Request) bool {
	ok, _ := g.permittedBy(req)
	return ok
}

// permittedBy reports whether this exact call may use a standing permission,
// and which allow rules (H5.1c) stood in for one. A bash signature is
// reusable only for simple commands: checking here, at match time, prevents
// shell syntax from riding on an older benign grant. Every signature must
// still be present for non-bash multi-part requests.
//
// An allow rule is exactly as strong as a standing permission: it covers one
// command of a call that could carry a standing permission at all (never a
// once-only one: rm, sudo, a target-changing option, unproven shell), and
// every command still has to be covered by a grant or a rule. This holds in
// every mode: in auto_risky a risky command that a standing permission would
// let through passes with an allow rule too, and one it would not (rm, a
// target-changing option, unproven shell) still asks.
func (g *Gate) permittedBy(req Request) (bool, []string) {
	if len(req.Signatures) == 0 || req.Rule != "" {
		return false, nil
	}
	tool := tools.CanonicalToolName(req.Tool)
	var plan bashPlan
	if tool == tools.ToolBash {
		plan = planBash(bashCommand(req), req.CommandWorkdir, g.workdir)
		if plan.once {
			return false, nil
		}
	} else if g.onceOnly(req) {
		return false, nil
	}
	var snap *ruleSnapshot
	if !req.External {
		snap = g.ruleSnapshot()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var used []string
	for i, s := range req.Signatures {
		if g.hasPermission(s) {
			continue
		}
		if strings.HasPrefix(s, "fsroot:r:") && g.hasPermission(strings.Replace(s, "fsroot:r:", "fsroot:rw:", 1)) {
			continue
		}
		if id := allowRuleFor(snap, tool, plan, i, s); id != "" {
			if !containsString(used, id) {
				used = append(used, id)
			}
			continue
		}
		return false, nil
	}
	return true, used
}

// allowRuleFor finds the allow rule covering signature i of a Bash request:
// the plan's command behind that signature must be the one signed (a request
// read back from disk may carry signatures an older build made). Allow rules
// exist for Bash only (validateRule).
func allowRuleFor(snap *ruleSnapshot, tool string, plan bashPlan, i int, signature string) string {
	if snap == nil || len(snap.rules) == 0 || tool != tools.ToolBash {
		return ""
	}
	if len(plan.argvs) != len(plan.signatures) || i >= len(plan.argvs) || plan.argvs[i] == nil ||
		tools.CanonicalSignature(tools.BashSignature(plan.signatures[i])) != tools.CanonicalSignature(signature) {
		return ""
	}
	return snap.allowFor(tool, plan.argvs[i])
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Explanation is what the gate concludes about a call from its rules and its
// mode alone, for `amadeus perms check`. Nothing is asked, recorded or run.
type Explanation struct {
	// Decision: block (blocklist), deny, ask or allow (a rule decided), or
	// default (the flow before rules decides: ModeAllows, else a grant or a
	// card).
	Decision string `json:"decision"`
	// Reason is the blocklist's or the deciding rule's reason.
	Reason string `json:"reason,omitempty"`
	// OnceOnly: a card for this call offers no "always".
	OnceOnly bool `json:"once_only"`
	// ModeAllows: the call passes without a card and without any grant -
	// the approval mode lets it through, or it needs no approval at all.
	ModeAllows bool     `json:"mode_allows"`
	Signatures []string `json:"signatures"`
	// Rules lists every rule that matches the call, in table order.
	Rules    []string `json:"rules"`
	Warnings []string `json:"warnings"`
	// Protected lists the protected paths the call reaches (H5.1e), one per
	// row and access.
	Protected []ProtectedUse `json:"protected"`
}

// Explain reports how the gate's rules and mode read call. It consults the
// gate's own grants too, so a caller that wants the rules alone builds the
// gate without an allowlist.
func (g *Gate) Explain(call tools.Call) Explanation {
	snap := g.ruleSnapshot()
	req, rule := g.prepare(snap, call)
	req.gate = g
	ex := Explanation{Decision: "default", Signatures: req.Signatures, Warnings: append([]string(nil), snap.warnings...)}
	var plan *bashPlan
	if tools.CanonicalToolName(req.Tool) == tools.ToolBash && !req.External && req.Risk != RiskBlocked {
		p := planBash(bashCommand(req), req.CommandWorkdir, g.workdir)
		plan = &p
	}
	ex.Rules = snap.matched(snap.view(call, req), req, plan)
	if req.Risk != RiskBlocked {
		ex.Protected = protectedUses(g.protectedHits(call, req))
	}
	ex.OnceOnly = g.onceOnly(req)
	switch {
	case req.Risk == RiskBlocked:
		ex.Decision, ex.Reason = "block", req.Reason
	case rule != nil:
		ex.Decision, ex.Reason = string(rule.Decision), rule.Reason
	case g.automaticMode(req) != "":
		ex.ModeAllows = true
	case !req.NeedsApproval():
		ex.ModeAllows = true
	default:
		if ok, ids := g.permittedBy(req); ok && len(ids) > 0 {
			ex.Decision = "allow"
		}
	}
	return ex
}

// SessionGrants returns the signatures granted for this session, for display.
func (g *Gate) SessionGrants() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.session))
	for s := range g.session {
		out = append(out, s)
	}
	return out
}

// record appends one audit line. Audit failures are logged into nothing and
// deliberately ignored: losing an audit line must never block the tool call
// the user just approved.
func (g *Gate) record(r Record) {
	if g.auditPath == "" {
		return
	}
	// Off writes nothing: a gateway that never turned the sandbox on keeps its
	// audit lines byte for byte (an absent field means off).
	if r.Rule == UnsandboxedRule && r.Decision != DecisionDeny {
		// The person let this one command out of the cage.
		r.Sandbox = "bypassed"
	}
	if r.Sandbox == "" && tools.CanonicalToolName(r.Tool) == tools.ToolBash {
		if state, _ := sandbox.Status(); state != sandbox.StateOff {
			r.Sandbox = string(state)
		}
	}
	AppendAudit(g.auditPath, r)
}

// AppendAudit appends one line to the audit file at path (created 0600). A
// failure is ignored on purpose, as record's: losing an audit line must never
// block what the person just approved. Apart from a gate for the lines no
// session decides (the Bash cage's setting changing, H5.2e).
func AppendAudit(path string, r Record) {
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()

	line, err := json.Marshal(r)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
}

// FormatPrompt renders the question a human answers. Kept here rather than in
// the CLI so the terminal prompt, the dashboard card and the MCP bridge all
// describe a call the same way - the user should not have to learn two
// vocabularies for the same decision.
func FormatPrompt(req Request) string {
	var b strings.Builder
	switch req.Risk {
	case RiskExec:
		b.WriteString("Komut çalıştırılacak:\n  ")
	case RiskWrite:
		b.WriteString("Yazma işlemi:\n  ")
	default:
		b.WriteString("İzin isteniyor:\n  ")
	}
	b.WriteString(req.Summary)
	b.WriteString("\n")
	if len(req.Signatures) > 0 {
		// Showing the signature is what makes "session"/"always" an informed
		// choice: the user is granting the signature, not the command.
		fmt.Fprintf(&b, "\nİzin kapsamı: %s\n", strings.Join(req.Signatures, ", "))
	}
	return b.String()
}
