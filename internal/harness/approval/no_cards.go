package approval

import (
	"slices"
	"strings"
	"time"

	"amadeus/internal/harness/tools"
)

// WithoutCards refuses, instead of opening a card, every call of these tools an
// ask rule would stop (H7.3e-3b): for a tool a turn can do without where nobody
// is there to answer, and where a waiting card would hold more than the call -
// an automation's task. It narrows only: what needs no card runs as before.
func WithoutCards(names ...string) Option {
	return func(g *Gate) { g.noCards = names }
}

// withoutCard is rule as it decides a call of tool: an ask rule's as a refusal
// where the gate opens no card for it.
func (g *Gate) withoutCard(tool string, rule *Rule) *Rule {
	if rule == nil || rule.Decision != RuleAsk {
		return rule
	}
	if g.neverAsk {
		refused := *rule
		refused.Decision = RuleDeny
		refused.Reason += " (" + g.neverAskWho() + " için onay kartı açılmaz)"
		return &refused
	}
	if !slices.Contains(g.noCards, tools.CanonicalToolName(tool)) {
		return rule
	}
	refused := *rule
	refused.Decision = RuleDeny
	refused.Reason += " (bu turda onay verecek kimse yok)"
	return &refused
}

// WithNeverAsk makes a gate that can never produce an ask (H6.3a, the search
// worker's gate): whatever would open a card is refused on the spot, in every
// tool, risk class and approval mode. A mode, a grant or a pre-approval that
// would let a call past a card does not apply, so a protected path is refused,
// not let through. What needs no person (a plain read) runs as before.
func WithNeverAsk() Option {
	return func(g *Gate) { g.neverAsk = true }
}

// WithNeverAskFor names who the never-asking gate is for in its refusals (the
// default is the search worker).
func WithNeverAskFor(who string) Option {
	return func(g *Gate) { g.neverAskFor = who }
}

func (g *Gate) neverAskWho() string {
	if g.neverAskFor == "" {
		return "arama işçisi"
	}
	return g.neverAskFor
}

// neverAskRefusal is the refusal of a call a never-ask gate, or one without
// cards for its tool, would have asked about, audited like any other refusal.
func (g *Gate) neverAskRefusal(req Request, sessionID, rule string) Outcome {
	reason := "bu turda onay verecek kimse yok"
	if g.neverAsk {
		reason = "bu kapı hiçbir çağrı için onay istemez (" + g.neverAskWho() + ")"
	}
	g.record(Record{
		Time: time.Now(), SessionID: sessionID, Tool: req.Tool, Via: req.Via,
		Signature: strings.Join(req.Signatures, ","),
		Decision:  DecisionDeny, Risk: req.Risk, Reason: reason, Summary: req.Summary, Rule: rule,
	})
	return Outcome{Decision: DecisionDeny, Request: req, Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied,
		"onay kartı açılamaz: %s - başka bir yol dene", reason)}
}
