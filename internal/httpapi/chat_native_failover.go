package httpapi

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	"amadeus/internal/redact"
	"amadeus/internal/router"
)

// Account failover of a native main chat (H3.2c).
//
// A chat stays on its endpoint (its record's Endpoint) for life: a turn never
// goes to another server. Within it the chat's account may change to another
// one that is compatible (nativeAccountRule): the same brand, the same
// endpoint, enabled, able to drive the native loop, and taking the turn on the
// same model. That happens at two points only:
//
//   - When a turn starts (nativeAccountRule.choose): the chat's own account
//     when it is usable and not cooling down - always, whichever account
//     serves the agent today - otherwise the first compatible one in order
//     (the chat's account, the agent's pin, the account table). When every
//     compatible account is cooling down the turn still runs, on the first
//     of them: a cooldown is a guess, and the turn's own failure is the
//     answer.
//   - Inside a turn, at a request boundary (nativeFailover, given to the
//     loop as harness.WithAccountFailover): a request that failed because its
//     account cannot be used now (harness.FailoverClass) puts that account in
//     cooldown and is sent again, unchanged, on the next compatible account
//     not yet tried in the turn. Nothing that ran runs again.
//
// An account is checked against the rule again right before it is used, on
// its value in the account table then: at a turn's start on the account
// Build assembled the turn with (nativeAccountRule.serves), inside a turn
// before the replacement's provider is made. A change in between (the
// account disabled, removed, given another endpoint or model) is seen. The
// moment between that check and the request going out is not locked against
// an account update: a provider carries its own copy of the account, so a
// change after the check reaches the next request, not that one.
//
// The chat stays on the account that served its last successful turn: its
// record takes the new account only when such a turn ends (clearNativeTurn
// after a Run that returned no error; a compaction once it is saved). A turn
// that fails, is stopped or is cancelled leaves the record's account as it
// was; its next turn starts by choose again. There is no way back to the
// earlier account once it recovers.
//
// Cooldowns are the Router's (accountCooldowns): in memory, gone when the
// gateway restarts, and shown by GET /v1/accounts like a CLI account's. These
// accounts are never the Router's candidates, so its own choices do not
// change.

// accountCooldowns is the shared cooldown record (router.Router).
type accountCooldowns interface {
	AccountCooldown(accountID string) (time.Time, bool)
	MarkAccountCooldown(accountID string, d time.Duration) time.Time
}

// routerCooldowns is r's cooldown record; nil (no interface holding a nil
// pointer) without one.
func routerCooldowns(r *router.Router) accountCooldowns {
	if r == nil {
		return nil
	}
	return r
}

// Cooldown lengths of a native account failure (nativeCooldown).
const (
	// nativeCooldownMaxHint caps a server's Retry-After: a reset hours away
	// is tried again after this, at the cost of one failed request.
	nativeCooldownMaxHint = 2 * time.Hour
	// nativeCooldownHard is a failure no short wait lifts and the server did
	// not say for how long: a spent quota, a payment, a refused key.
	nativeCooldownHard = 30 * time.Minute
)

// nativeCooldown is how long an account that failed with f cools down; 0 is
// the Router's own default (a rate limit without a hint).
func nativeCooldown(f harness.AccountFailure) time.Duration {
	if f.RetryAfter > 0 {
		return min(f.RetryAfter, nativeCooldownMaxHint)
	}
	switch f.Class {
	case harness.FailoverQuotaExhausted, harness.FailoverPaymentRequired, harness.FailoverAuth:
		return nativeCooldownHard
	}
	return 0
}

// nativeAccountRule says which accounts may serve a chat.
type nativeAccountRule struct {
	brand    string
	endpoint string
	// model is the model the chat's turns take; every compatible account
	// gives the same (effectiveModel).
	model string
	// agent and reqModel decide an account's model (engine.Build's rule).
	agent    agents.Agent
	reqModel string
	// order is the preferred accounts, first first: the chat's own, then the
	// agent's pin. The account table's order follows.
	order []string
}

func (r nativeAccountRule) effectiveModel(a accounts.Account) string {
	if r.reqModel != "" {
		return r.reqModel
	}
	return a.NativeModel(r.agent.Brand, r.agent.Model)
}

func (r nativeAccountRule) compatible(a accounts.Account) bool {
	return a.Active && a.Brand == r.brand && a.SupportsNativeEngine() && a.EndpointDigest() == r.endpoint &&
		r.effectiveModel(a) == r.model
}

// serves reports whether built - a turn Build assembled on the account
// chosen by this rule - is still what the rule chose: that account, on its
// value Build read (enabled, native, the same endpoint) and the rule's model.
func (r nativeAccountRule) serves(built engine.Built, chosen string) bool {
	return built.Account.ID == chosen && r.compatible(built.Account) && built.Model == r.model
}

// withFirst is r with id first in its order.
func (r nativeAccountRule) withFirst(id string) nativeAccountRule {
	r.order = append([]string{id}, r.order...)
	return r
}

// candidates are the compatible accounts in order.
func (r nativeAccountRule) candidates(table *accounts.Table) []accounts.Account {
	seen := map[string]bool{}
	var out []accounts.Account
	add := func(a accounts.Account) {
		if seen[a.ID] || !r.compatible(a) {
			return
		}
		seen[a.ID] = true
		out = append(out, a)
	}
	for _, id := range r.order {
		if a, ok := table.Resolve(id); ok && id != "" {
			add(a)
		}
	}
	for _, a := range table.List() {
		add(a)
	}
	return out
}

// choose is the account a turn starts on: the first candidate not cooling
// down, else the first candidate. ok false: no account is compatible.
func (r nativeAccountRule) choose(table *accounts.Table, cooldowns accountCooldowns) (accounts.Account, bool) {
	candidates := r.candidates(table)
	for _, a := range candidates {
		if !coolingDown(cooldowns, a.ID) {
			return a, true
		}
	}
	if len(candidates) > 0 {
		return candidates[0], true
	}
	return accounts.Account{}, false
}

func coolingDown(cooldowns accountCooldowns, id string) bool {
	if cooldowns == nil {
		return false
	}
	_, ok := cooldowns.AccountCooldown(id)
	return ok
}

// nativeRuleFor is the rule of an account anchor serves a chat from: its
// brand, its endpoint and the model it takes the turn on.
func nativeRuleFor(agent agents.Agent, reqModel string, anchor accounts.Account, order ...string) nativeAccountRule {
	r := nativeAccountRule{brand: anchor.Brand, endpoint: anchor.EndpointDigest(), agent: agent, reqModel: reqModel, order: order}
	r.model = r.effectiveModel(anchor)
	return r
}

// newChatAccount is the account a new chat starts on: the one that serves
// the agent today (engine.Resolve: its pin, else its brand's first enabled
// account) when it is not cooling down, else a compatible one. A pin that is
// disabled still names the endpoint and model the chat takes; one that does
// not exist, or an agent with no account at all, is Resolve's error.
func (d chatStreamDeps) newChatAccount(body chatStreamRequest) (accounts.Account, nativeAccountRule, error) {
	eng := d.harness.Engine
	agent, err := eng.ResolveAgent(body.nativeAgentID())
	if err != nil {
		return accounts.Account{}, nativeAccountRule{}, nativeBuildError{err: err}
	}
	var anchor accounts.Account
	if pin := strings.TrimSpace(cmp.Or(engineRequest(body).AccountID, agent.AccountID)); pin != "" {
		a, ok := eng.Accounts.Resolve(pin)
		if !ok {
			_, _, _, err := eng.Resolve(engineRequest(body))
			return accounts.Account{}, nativeAccountRule{}, nativeBuildError{err: err}
		}
		anchor = a
	} else {
		_, a, _, err := eng.Resolve(engineRequest(body))
		if err != nil {
			return accounts.Account{}, nativeAccountRule{}, nativeBuildError{err: err}
		}
		anchor = a
	}
	rule := nativeRuleFor(agent, body.Model, anchor, anchor.ID)
	if account, ok := rule.choose(eng.Accounts, d.cooldowns); ok {
		return account, rule, nil
	}
	// Nothing compatible: the anchor's own refusal (a disabled pin).
	_, _, _, err = eng.Resolve(engineRequest(body))
	if err == nil {
		err = fmt.Errorf("engine: %s hesabı kullanılamıyor", anchor.ID)
	}
	return accounts.Account{}, nativeAccountRule{}, nativeBuildError{err: err}
}

// chatRule is the rule of an existing chat (rec: its record, or a branch's
// parent): its endpoint, and its account's model. When that account no
// longer exists the model is known only if it does not depend on the
// account (the request's, or the agent's on a brand whose accounts serve
// every model); otherwise ok is false.
func (d chatStreamDeps) chatRule(body chatStreamRequest, rec chatMetadata) (nativeAccountRule, bool) {
	eng := d.harness.Engine
	agent, err := eng.ResolveAgent(body.nativeAgentID())
	if err != nil {
		return nativeAccountRule{}, false
	}
	if accounts.LocalServerBrand(body.Brand) {
		// An account here is one model of the server, so the chat follows the
		// one its target names now (the model picked in the chat, or the
		// agent's), and its record's only when the target names none.
		req := engineRequest(body)
		if req.AccountID = cmp.Or(req.AccountID, agent.AccountID); req.AccountID == "" {
			if a, ok := eng.Accounts.Resolve(rec.AccountID); ok && a.Active {
				req.AccountID = a.ID
			}
		}
		_, anchor, mode, err := eng.Resolve(req)
		if err != nil || mode != agents.EngineNative || anchor.EndpointDigest() != rec.Endpoint {
			return nativeAccountRule{}, false
		}
		return nativeRuleFor(agent, body.Model, anchor, anchor.ID), true
	}
	order := []string{rec.AccountID, agent.AccountID}
	if anchor, ok := eng.Accounts.Resolve(rec.AccountID); ok && anchor.EndpointDigest() == rec.Endpoint {
		return nativeRuleFor(agent, body.Model, anchor, order...), true
	}
	r := nativeAccountRule{brand: body.Brand, endpoint: rec.Endpoint, agent: agent, reqModel: body.Model, order: order}
	switch {
	case body.Model != "":
		r.model = body.Model
	case agent.Model != "" && accounts.NativeOnlyBrand(agent.Brand) && strings.EqualFold(agent.Brand, body.Brand):
		r.model = agent.Model
	default:
		return nativeAccountRule{}, false
	}
	return r, true
}

// resumedChatAccount is the account a resumed chat's turn starts on (choose)
// and the rule it was chosen by; a chat no compatible account can serve any
// more is errNativeChatAccountChanged.
func (d chatStreamDeps) resumedChatAccount(body chatStreamRequest, rec chatMetadata) (accounts.Account, nativeAccountRule, error) {
	rule, ok := d.chatRule(body, rec)
	if !ok {
		return accounts.Account{}, nativeAccountRule{}, errNativeChatAccountChanged
	}
	account, ok := rule.choose(d.harness.Engine.Accounts, d.cooldowns)
	if !ok {
		return accounts.Account{}, nativeAccountRule{}, errNativeChatAccountChanged
	}
	return account, rule, nil
}

// engineRequest names the chat's target to the engine. An account only on a
// chat without an agent: an agent's is its own (prepare refuses both too).
func engineRequest(body chatStreamRequest) engine.Request {
	req := engine.Request{AgentID: body.nativeAgentID()}
	if body.AgentID == "" {
		req.AccountID = body.AccountID
	}
	return req
}

// nativeFailover is a turn's harness.AccountFailover, and what the turn knows
// of its accounts afterwards: the one that served it last (current), and why
// the last one failed when none was left (class, retryAt).
type nativeFailover struct {
	table     *accounts.Table
	cooldowns accountCooldowns
	provider  func(accounts.Account) (harness.Provider, error)
	rule      nativeAccountRule
	// listed is a test's hook: it runs once the candidates are listed,
	// before any of them is checked again and used.
	listed func()

	mu      sync.Mutex
	tried   map[string]bool
	current string
	class   string
	retryAt time.Time
	// retrySource says where retryAt came from (router.RetrySource*, L1):
	// a server's Retry-After, or the cooldown's own estimate.
	retrySource string
	// hinted is when each account that failed with a Retry-After in this
	// turn said it is back (its cooldown is capped; the hint is not).
	hinted map[string]time.Time
}

// session is the chat session's id: the provider of the account moved to
// serves it (an Ollama server's num_ctx stays the session's, K1/K5 fix 3).
func newNativeFailover(d chatStreamDeps, rule nativeAccountRule, start, effort, session string) *nativeFailover {
	eng := d.harness.Engine
	return &nativeFailover{
		table: eng.Accounts, cooldowns: d.cooldowns, rule: rule, current: start, tried: map[string]bool{}, hinted: map[string]time.Time{},
		provider: func(a accounts.Account) (harness.Provider, error) { return eng.ProviderFor(a, effort, session) },
		listed:   d.sessions.nativeFailoverListed,
	}
}

// next is the harness.AccountFailover.
func (f *nativeFailover) next(_ context.Context, failure harness.AccountFailure) (harness.AccountTarget, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tried[failure.AccountID] = true
	f.class = failure.Class
	if failure.RetryAfter > 0 {
		f.hinted[failure.AccountID] = time.Now().Add(failure.RetryAfter)
	}
	if f.cooldowns != nil {
		f.cooldowns.MarkAccountCooldown(failure.AccountID, nativeCooldown(failure))
	}
	candidates := f.rule.candidates(f.table)
	if f.listed != nil {
		f.listed()
	}
	for _, listed := range candidates {
		if f.tried[listed.ID] || coolingDown(f.cooldowns, listed.ID) {
			continue
		}
		// The account as it is now, right before its provider is made: one
		// disabled, removed or changed since it was listed is not used.
		a, ok := f.table.Resolve(listed.ID)
		if !ok || !f.rule.compatible(a) {
			continue
		}
		prov, err := f.provider(a)
		if err != nil {
			// Its key or setup is missing: not this turn's account.
			f.tried[a.ID] = true
			log.Printf("chat: yedek hesap %s kurulamadı, atlanıyor: %v", a.ID, redact.Text(err.Error()))
			continue
		}
		f.current = a.ID
		return harness.AccountTarget{AccountID: a.ID, Provider: prov}, true
	}
	// None left: when the earliest of them is expected back.
	f.retryAt, f.retrySource = time.Time{}, ""
	consider := func(at time.Time, source string) {
		if !at.IsZero() && (f.retryAt.IsZero() || at.Before(f.retryAt)) {
			f.retryAt, f.retrySource = at, source
		}
	}
	if f.cooldowns == nil && failure.RetryAfter > 0 {
		consider(f.hinted[failure.AccountID], router.RetrySourceRetryAfter)
	}
	if f.cooldowns != nil {
		for _, a := range candidates {
			until, ok := f.cooldowns.AccountCooldown(a.ID)
			if !ok {
				continue
			}
			// An account this turn heard a Retry-After from is back when
			// the server said; any other one when its cooldown ends, which
			// is Amadeus's guess.
			if hint, hinted := f.hinted[a.ID]; hinted {
				consider(hint, router.RetrySourceRetryAfter)
				continue
			}
			consider(until, router.RetrySourceEstimate)
		}
	}
	return harness.AccountTarget{}, false
}

// account is the account that served the turn last.
func (f *nativeFailover) account() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current
}

// exhausted is when an account is expected back after the turn ran out of
// them, and where that time came from (zero and "": unknown, or the turn did
// not).
func (f *nativeFailover) exhausted() (time.Time, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.retryAt, f.retrySource
}

// nativeUsageLimit marks a native main chat's last error as a usage limit
// (L1) when no account was left for a rate or quota reason: the same contract
// as a bridged turn's (router.CodeUsageLimit). A payment or auth failure keeps
// its class and account but is not a usage limit. No account was left, so the
// chat has no fallback.
func nativeUsageLimit(ev *router.StreamEvent, brand string) {
	switch ev.ErrorClass {
	case harness.FailoverRateLimited, harness.FailoverQuotaExhausted:
	default:
		return
	}
	ev.Code, ev.Brand = router.CodeUsageLimit, brand
	none := false
	ev.HasFallback = &none
	if ev.RetryAt.Year() <= 1 {
		ev.RetrySource = ""
	}
}
