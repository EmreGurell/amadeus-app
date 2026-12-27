package approval

// K2: a chain's card stays one card but shows each part's state (CardParts):
// allowed (a standing permission, a session grant or pre-approval, an allow
// rule), needs_approval (asks, may carry a standing permission), once_only
// (asks, never carries one: rm and the like, re-interpreters, an unprovable
// part). "Always" is offered only when no part is once_only, and then writes
// the needs_approval parts alone.
//
// Nothing here runs a shell command: every command is only parsed.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
)

// partsAsker answers every card with decision and keeps what the card showed
// at the moment it was asked (CardParts reads the gate's grants, which the
// answer then changes).
type partsAsker struct {
	mu       sync.Mutex
	decision Decision
	asked    []Request
	parts    [][]Part
	whys     []string
}

func (a *partsAsker) Ask(_ context.Context, req Request) (Decision, error) {
	parts, why := CardParts(req)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked, a.parts, a.whys = append(a.asked, req), append(a.parts, parts), append(a.whys, why)
	return a.decision, nil
}

// chainGate is an ask-mode gate rooted at a temp directory with a standing
// permission for each of granted (summary "eski: <sig>") and the given rules.
func chainGate(t *testing.T, asker Asker, rules string, granted ...string) (*Gate, *Allowlist) {
	t.Helper()
	root := t.TempDir()
	state := t.TempDir()
	list, err := LoadAllowlist(filepath.Join(state, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range granted {
		if err := list.Grant("", s, "eski: "+s); err != nil {
			t.Fatal(err)
		}
	}
	rulesPath := filepath.Join(state, RulesFileName)
	if rules != "" {
		if err := os.WriteFile(rulesPath, []byte(rules), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return NewGate(asker, WithApprovalMode(agents.ApprovalModeAsk), WithWorkdir(root), WithAllowlist(list),
		WithRules(NewRuleSet(rulesPath, nil))), list
}

// askedFor evaluates command and returns the card's request (bound to the
// gate, as the broker sees it) with its parts as the card showed them.
func askedFor(t *testing.T, g *Gate, asker *partsAsker, command string) (Request, []Part, string) {
	t.Helper()
	asker.mu.Lock()
	before := len(asker.asked)
	asker.mu.Unlock()
	g.Evaluate(context.Background(), "s", "ap-"+command, bashCall(t, command))
	asker.mu.Lock()
	defer asker.mu.Unlock()
	if len(asker.asked) != before+1 {
		t.Fatalf("%s: no card opened", command)
	}
	n := len(asker.asked) - 1
	return asker.asked[n], asker.parts[n], asker.whys[n]
}

func partsOf(parts []Part) string {
	var b []string
	for _, p := range parts {
		b = append(b, p.Command+"="+string(p.Status))
	}
	return strings.Join(b, " | ")
}

func allowlistHas(list *Allowlist, signature string) (Entry, bool) {
	for _, e := range list.List() {
		if e.Signature == signature {
			return e, true
		}
	}
	return Entry{}, false
}

// Acceptance 1: `ls && rm -rf x` is one card; ls is allowed, rm is once only
// with a reason; no "always", and why.
func TestK2ChainWithRmShowsEachPartAndNoAlways(t *testing.T) {
	asker := &partsAsker{decision: DecisionDeny}
	g, _ := chainGate(t, asker, "", "Bash:ls")
	req, parts, why := askedFor(t, g, asker, "ls && rm -rf x")
	if !OnceOnly(req) {
		t.Fatal("a chain holding rm must stay once-only")
	}
	if got := partsOf(parts); got != "ls=allowed | rm -rf x=once_only" {
		t.Fatalf("parts = %s", got)
	}
	if parts[0].Reason != "" || !strings.Contains(parts[1].Reason, "silme komutu kalıcı izin almaz") {
		t.Fatalf("reasons = %+v", parts)
	}
	if !strings.Contains(why, "rm -rf x") || !strings.Contains(why, "silme komutu kalıcı izin almaz") {
		t.Fatalf("always_unavailable_reason = %q", why)
	}
	line := PartsLine(parts, why)
	for _, want := range []string{"ls: izinli", "rm -rf x: yalnız bu sefer (silme komutu kalıcı izin almaz)", "Her zaman sunulmuyor"} {
		if !strings.Contains(line, want) {
			t.Fatalf("card line %q lacks %q", line, want)
		}
	}
	// Read back from disk (no gate): no grant is known, the parts still are.
	if parts, why := CardParts(Request{Tool: req.Tool, Summary: req.Summary, Signatures: req.Signatures}); partsOf(parts) != "ls=needs_approval | rm -rf x=once_only" || why == "" {
		t.Fatalf("gateless parts = %s, why %q", partsOf(parts), why)
	}

	// Without the standing permission ls needs approval; still no "always".
	asker2 := &partsAsker{decision: DecisionDeny}
	g2, _ := chainGate(t, asker2, "")
	_, parts, why = askedFor(t, g2, asker2, "ls && rm -rf x")
	if got := partsOf(parts); got != "ls=needs_approval | rm -rf x=once_only" || why == "" {
		t.Fatalf("parts = %s, why %q", got, why)
	}
}

// Acceptance 2: `ls && npm test` with ls allowed: "always" is offered and
// writes npm test only; ls (an allow rule here, a standing permission in the
// second gate) is not written again.
func TestK2AlwaysWritesOnlyThePartsThatAsked(t *testing.T) {
	allowLs := `{"version": 1, "rules": [{"id": "allow-ls", "tool": "Bash", "prefix": ["ls"], "decision": "allow", "match": ["ls"]}]}`
	asker := &partsAsker{decision: DecisionAlways}
	g, list := chainGate(t, asker, allowLs)
	req, parts, why := askedFor(t, g, asker, "ls && npm test")
	if OnceOnly(req) {
		t.Fatal("ls && npm test must offer always")
	}
	if got := partsOf(parts); got != "ls=allowed | npm test=needs_approval" || why != "" {
		t.Fatalf("parts = %s, why %q", got, why)
	}
	if _, ok := allowlistHas(list, "Bash:npm test"); !ok {
		t.Fatal("always did not write Bash:npm test")
	}
	if _, ok := allowlistHas(list, "Bash:ls"); ok {
		t.Fatal("always wrote Bash:ls, which an allow rule already covers")
	}

	asker2 := &partsAsker{decision: DecisionAlways}
	g2, list2 := chainGate(t, asker2, "", "Bash:ls")
	askedFor(t, g2, asker2, "ls && npm test")
	if e, ok := allowlistHas(list2, "Bash:ls"); !ok || e.Summary != "eski: Bash:ls" {
		t.Fatalf("the standing Bash:ls was rewritten: %+v", e)
	}
	if _, ok := allowlistHas(list2, "Bash:npm test"); !ok {
		t.Fatal("always did not write Bash:npm test")
	}
	// The next call needs no card.
	if _, ask := g2.WouldAsk(bashCall(t, "ls && npm test")); ask {
		t.Fatal("ls && npm test still asks after always")
	}
}

// Acceptance 3: both parts ask, "always" writes both.
func TestK2AlwaysWritesEveryAskingPart(t *testing.T) {
	asker := &partsAsker{decision: DecisionAlways}
	g, list := chainGate(t, asker, "")
	_, parts, _ := askedFor(t, g, asker, "npm test && go build ./...")
	if got := partsOf(parts); got != "npm test=needs_approval | go build ./...=needs_approval" {
		t.Fatalf("parts = %s", got)
	}
	for _, s := range []string{"Bash:npm test", "Bash:go build"} {
		if _, ok := allowlistHas(list, s); !ok {
			t.Fatalf("always did not write %s: %+v", s, list.List())
		}
	}
}

// Acceptance 4: a single command has no parts (the event stays as it was).
func TestK2SingleCommandHasNoParts(t *testing.T) {
	asker := &partsAsker{decision: DecisionDeny}
	g, _ := chainGate(t, asker, "")
	for _, command := range []string{"npm test", "rm -rf x", "(ls && pwd)", "bash -c 'ls && rm x'"} {
		req, parts, why := askedFor(t, g, asker, command)
		if parts != nil || why != "" || len(req.Signatures) != 1 {
			t.Fatalf("%s: parts %+v, why %q, signatures %v; want none", command, parts, why, req.Signatures)
		}
	}
	if parts, why := CardParts(Request{Tool: "Write", Signatures: []string{"Write:*"}}); parts != nil || why != "" {
		t.Fatalf("Write: parts %+v, why %q", parts, why)
	}
}

// Acceptance 5: a part a deny rule names refuses the whole chain, no card.
func TestK2DenyRulePartRefusesTheChain(t *testing.T) {
	deny := `{"version": 1, "rules": [{"id": "no-publish", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny", "reason": "elle", "match": ["npm publish"]}]}`
	asker := &partsAsker{decision: DecisionOnce}
	g, _ := chainGate(t, asker, deny, "Bash:ls")
	out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "ls && npm publish"))
	if out.Allowed || len(asker.asked) != 0 || !strings.Contains(out.Result.Output, "no-publish") {
		t.Fatalf("outcome %+v, cards %d; want a refusal without a card", out, len(asker.asked))
	}
}

// Acceptance 6: a part the parser cannot prove is once only.
func TestK2UnprovablePartIsOnceOnly(t *testing.T) {
	asker := &partsAsker{decision: DecisionDeny}
	g, _ := chainGate(t, asker, "", "Bash:ls")
	req, parts, why := askedFor(t, g, asker, "ls && echo $(date)")
	if got := partsOf(parts); got != "ls=allowed | echo $(date)=once_only" {
		t.Fatalf("parts = %s", got)
	}
	if !strings.Contains(parts[1].Reason, "kanıtlanamayan") || why == "" || !OnceOnly(req) {
		t.Fatalf("parts %+v, why %q", parts, why)
	}
}

// Acceptance 7: the parts are the H5.1b split: one per signature, in order.
// (A `bash -c` script holding a chain is one part: the H5.1b planner opens
// only a plain-text script, and && in quotes is not plain - see
// TestK2SingleCommandHasNoParts.)
func TestK2PartsFollowTheSignatureSplit(t *testing.T) {
	asker := &partsAsker{decision: DecisionDeny}
	g, _ := chainGate(t, asker, "")
	for command, want := range map[string]string{
		"ls | wc -l":                      "ls=needs_approval | wc -l=needs_approval",
		"ls; pwd":                         "ls=needs_approval | pwd=needs_approval",
		"ls || pwd":                       "ls=needs_approval | pwd=needs_approval",
		"bash -c 'go test ./...' && rm x": "bash -c 'go test ./...'=needs_approval | rm x=once_only",
		"nice go test ./... && rm -f x":   "nice go test ./...=needs_approval | rm -f x=once_only",
		"ls && (pwd)":                     "ls=needs_approval | (pwd)=once_only",
		"sudo rm x && ls":                 "sudo rm x=once_only | ls=needs_approval",
		"cd /etc && ls":                   "cd /etc=once_only | ls=needs_approval",
	} {
		req, parts, _ := askedFor(t, g, asker, command)
		if got := partsOf(parts); got != want {
			t.Errorf("%s: parts = %s, want %s", command, got, want)
		}
		if len(parts) != len(req.Signatures) {
			t.Errorf("%s: %d parts for %d signatures %v", command, len(parts), len(req.Signatures), req.Signatures)
		}
	}
}

// A rule's or a protected path's card is once only; its parts say why.
func TestK2RuleCardSaysWhyNoAlways(t *testing.T) {
	ask := `{"version": 1, "rules": [{"id": "ask-date", "tool": "Bash", "prefix": ["date"], "decision": "ask", "reason": "sor", "match": ["date"]}]}`
	asker := &partsAsker{decision: DecisionDeny}
	g, _ := chainGate(t, asker, ask)
	_, _, why := askedFor(t, g, asker, "ls && date")
	if !strings.Contains(why, "ask-date") {
		t.Fatalf("always_unavailable_reason = %q, want the rule named", why)
	}
}
