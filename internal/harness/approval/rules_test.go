package approval

// H5.1c acceptance: permission rules that carry their own tests (deny > ask >
// allow). Nothing here is ever run; the commands are only classified.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// writeRules writes a rules.json holding rules (a JSON array) into dir.
func writeRules(t *testing.T, dir, rules string) string {
	t.Helper()
	path := filepath.Join(dir, RulesFileName)
	body := `{"version": 1, "rules": ` + rules + `}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// logSink collects what a RuleSet logs.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSink) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func ruleSetFrom(t *testing.T, rules string) (*RuleSet, *logSink) {
	t.Helper()
	sink := &logSink{}
	return NewRuleSet(writeRules(t, t.TempDir(), rules), sink.logf), sink
}

func ruleIDs(rules []Rule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.ID)
	}
	return out
}

func joined(lines []string) string { return strings.Join(lines, "\n") }

const denyPublish = `{"id": "no-publish", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny",
	"reason": "paket yayını elle yapılır", "match": ["npm publish"], "not_match": ["npm install"]}`

// Acceptance 1: a rule whose examples do not hold is not loaded and is
// reported; the others load.
func TestRuleWithFailingExamplesIsDroppedOthersLoad(t *testing.T) {
	rs, sink := ruleSetFrom(t, `[`+denyPublish+`,
		{"id": "bad-match", "tool": "Bash", "prefix": ["git", "log"], "decision": "ask", "reason": "x",
		 "match": ["git logout"]},
		{"id": "bad-not-match", "tool": "Bash", "prefix": ["git"], "decision": "ask", "reason": "x",
		 "match": ["git status"], "not_match": ["git push"]}
	]`)
	if got := ruleIDs(rs.Rules()); !reflect.DeepEqual(got, []string{"no-publish"}) {
		t.Fatalf("loaded rules = %q, want only no-publish", got)
	}
	warnings := joined(rs.Warnings())
	for _, want := range []string{"bad-match", "git logout", "bad-not-match", "git push"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings %q do not name %q", warnings, want)
		}
	}
	if strings.Contains(joined(sink.all()), rs.path) {
		t.Fatal("the gateway log names the rules file path")
	}
	if !strings.Contains(joined(sink.all()), "bad-match") {
		t.Fatalf("the log does not carry the dropped rule: %q", sink.all())
	}
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithRules(rs))
	if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); ok {
		t.Fatal("the valid rule next to the broken ones was not applied")
	}
}

func TestBrokenRulesFileLoadsNothingAndTheGateKeepsWorking(t *testing.T) {
	for name, body := range map[string]string{
		"not json":        `{"version": 1, "rules": [`,
		"unknown version": `{"version": 2, "rules": [` + denyPublish + `]}`,
		"no version":      `{"rules": [` + denyPublish + `]}`,
		"rules not array": `{"version": 1, "rules": {}}`,
		"no rules":        `{"version": 1}`,
		"trailing data":   `{"version": 1, "rules": []} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, RulesFileName)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			sink := &logSink{}
			rs := NewRuleSet(path, sink.logf)
			if len(rs.Rules()) != 0 {
				t.Fatalf("rules loaded from a broken file: %q", ruleIDs(rs.Rules()))
			}
			if len(rs.Warnings()) == 0 || len(sink.all()) == 0 {
				t.Fatal("a broken rules file raised no warning")
			}
			if strings.Contains(joined(rs.Warnings())+joined(sink.all()), dir) {
				t.Fatal("a warning names the rules file path")
			}
			asker := &recordingAsker{decision: DecisionOnce}
			g := NewGate(asker, WithRules(rs))
			if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); !ok || asker.count() != 1 {
				t.Fatalf("gate with a broken rules file: ok=%v asked=%d, want the usual card", ok, asker.count())
			}
		})
	}
}

// An unknown top-level field is a warning naming the field, not a reason to
// drop the file (that would drop the user's deny rules too). An unknown field
// inside a rule still invalidates that rule alone.
func TestUnknownTopLevelFieldWarnsAndRulesStillLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, RulesFileName)
	body := `{"version": 1, "extra_thing": true, "$schema": "x", "rules": [` + denyPublish + `,
		{"id": "bad-inner", "tool": "Write", "decision": "deny", "reason": "r", "glob": "*"}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sink := &logSink{}
	rs := NewRuleSet(path, sink.logf)
	if got := ruleIDs(rs.Rules()); !reflect.DeepEqual(got, []string{"no-publish"}) {
		t.Fatalf("loaded rules = %q, want no-publish (the rule with its own unknown field is dropped)", got)
	}
	warnings := joined(rs.Warnings())
	for _, want := range []string{"extra_thing", "$schema", "bad-inner"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings %q do not name %q", warnings, want)
		}
	}
	if !strings.Contains(joined(sink.all()), "extra_thing") || strings.Contains(joined(sink.all())+warnings, dir) {
		t.Fatalf("log %q must carry the field name and never the path", sink.all())
	}
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
	if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); ok {
		t.Fatal("the deny rule next to an unknown top-level field was not applied")
	}
	file, err := ParseRules([]byte(body))
	if err != nil || len(file.Rules) != 1 || len(file.Unknown) != 2 {
		t.Fatalf("ParseRules: err=%v rules=%q unknown=%q", err, ruleIDs(file.Rules), file.Unknown)
	}
}

func TestMissingRulesFileIsNoRulesNoWarning(t *testing.T) {
	sink := &logSink{}
	rs := NewRuleSet(filepath.Join(t.TempDir(), RulesFileName), sink.logf)
	if len(rs.Rules()) != 0 || len(rs.Warnings()) != 0 || len(sink.all()) != 0 {
		t.Fatalf("missing file: rules=%q warnings=%q log=%q", ruleIDs(rs.Rules()), rs.Warnings(), sink.all())
	}
}

// Every shape the brief calls invalid is refused with a reason.
func TestInvalidRuleShapes(t *testing.T) {
	cases := map[string]string{
		"no id":                 `{"tool": "Bash", "prefix": ["ls"], "decision": "allow", "match": ["ls"]}`,
		"unknown decision":      `{"id": "x", "tool": "Bash", "prefix": ["ls"], "decision": "maybe", "match": ["ls"]}`,
		"empty prefix":          `{"id": "x", "tool": "Bash", "prefix": [], "decision": "allow", "match": ["ls"]}`,
		"no prefix on Bash":     `{"id": "x", "tool": "Bash", "decision": "allow", "match": ["ls"]}`,
		"blank prefix word":     `{"id": "x", "tool": "Bash", "prefix": ["git", ""], "decision": "allow", "match": ["git"]}`,
		"prefix on Write":       `{"id": "x", "tool": "Write", "prefix": ["a"], "decision": "deny", "reason": "r"}`,
		"deny without reason":   `{"id": "x", "tool": "Bash", "prefix": ["ls"], "decision": "deny", "match": ["ls"]}`,
		"ask without reason":    `{"id": "x", "tool": "Write", "decision": "ask"}`,
		"Bash without examples": `{"id": "x", "tool": "Bash", "prefix": ["ls"], "decision": "allow"}`,
		"unknown field":         `{"id": "x", "tool": "Bash", "prefix": ["ls"], "decision": "allow", "match": ["ls"], "glob": "*"}`,
		"no tool":               `{"id": "x", "decision": "deny", "reason": "r"}`,
		"examples on Write":     `{"id": "x", "tool": "Write", "decision": "deny", "reason": "r", "match": ["a.txt"]}`,
		"bad id":                `{"id": "a b", "tool": "Write", "decision": "deny", "reason": "r"}`,
		// Allow cannot pass what a standing permission cannot (rm is never
		// covered): the rule could never take effect, so its own example fails.
		"ineffective allow rm":  `{"id": "x", "tool": "Bash", "prefix": ["rm"], "decision": "allow", "match": ["rm x"]}`,
		"ineffective allow app": `{"id": "x", "tool": "` + tools.ToolAppChatMoveToProject + `", "decision": "allow"}`,
	}
	for name, rule := range cases {
		t.Run(name, func(t *testing.T) {
			file, err := ParseRules([]byte(`{"version": 1, "rules": [` + rule + `]}`))
			if err != nil {
				t.Fatalf("a bad rule made the whole file unreadable: %v", err)
			}
			if len(file.Rules) != 0 || len(file.Invalid) != 1 || file.Invalid[0].Reason == "" {
				t.Fatalf("rules=%q invalid=%+v, want one invalid rule with a reason", ruleIDs(file.Rules), file.Invalid)
			}
		})
	}
	t.Run("ineffective allow says so", func(t *testing.T) {
		file, _ := ParseRules([]byte(`{"version": 1, "rules": [` + cases["ineffective allow rm"] + `]}`))
		if !strings.Contains(file.Invalid[0].Reason, "etkisiz") {
			t.Fatalf("reason %q does not call the allow rule ineffective", file.Invalid[0].Reason)
		}
	})
	t.Run("duplicate id", func(t *testing.T) {
		file, _ := ParseRules([]byte(`{"version": 1, "rules": [` + denyPublish + `,` + denyPublish + `]}`))
		if len(file.Rules) != 1 || len(file.Invalid) != 1 {
			t.Fatalf("duplicate id: rules=%q invalid=%+v", ruleIDs(file.Rules), file.Invalid)
		}
	})
}

// Acceptance 2: the built-in table is validated as a whole, and a rule with a
// failing example is shown to break that validation.
func TestBuiltinRulesCarryTheirOwnTests(t *testing.T) {
	for _, issue := range validateRules(builtinRules, nil) {
		t.Errorf("built-in rule %q: %s", issue.ID, issue.Reason)
	}
	t.Run("a failing example breaks the table", func(t *testing.T) {
		broken := []Rule{{ID: "broken", Tool: tools.ToolBash, Prefix: []string{"git", "log"},
			Decision: RuleDeny, Reason: "x", Match: []string{"git logout"}}}
		if issues := validateRules(broken, nil); len(issues) != 1 || issues[0].ID != "broken" {
			t.Fatalf("issues = %+v, want the broken rule refused", issues)
		}
		broken[0].Match, broken[0].NotMatch = []string{"git log"}, []string{"git log -1"}
		if issues := validateRules(broken, nil); len(issues) != 1 {
			t.Fatalf("a not_match example that matches was accepted: %+v", issues)
		}
	})
}

// Acceptance 3: deny refuses in full_auto, over a standing permission and over
// a session grant, without a card; the model is told the rule and why.
func TestDenyRuleBeatsModeStandingAndSessionGrants(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[`+denyPublish+`]`)
	list, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := list.Grant("", "Bash:npm publish", "npm publish"); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]Option{
		"full_auto":         {WithApprovalMode(agents.ApprovalModeFullAuto)},
		"inherited":         {WithInheritedFullAuto(agents.ApprovalModeAsk)},
		"always":            {WithAllowlist(list)},
		"pre-approved":      {WithPreApproved([]string{"Bash:npm publish"})},
		"auto_risky+always": {WithApprovalMode(agents.ApprovalModeAutoRisky), WithAllowlist(list)},
		"full_auto+session": {WithApprovalMode(agents.ApprovalModeFullAuto)},
		"ask+session":       nil,
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			audit := filepath.Join(t.TempDir(), "approvals.jsonl")
			g := NewGate(asker, append(opts, WithRules(rs), WithAudit(audit))...)
			if strings.HasSuffix(name, "session") {
				g.grantSession([]string{"Bash:npm publish"})
			}
			if _, asks := g.WouldAsk(bashCall(t, "npm publish")); asks {
				t.Fatal("WouldAsk expects a card for a denied call")
			}
			out := g.Evaluate(context.Background(), "s", "ap-1", bashCall(t, "npm publish"))
			if out.Allowed || out.Decision != DecisionDeny {
				t.Fatalf("outcome = %+v, want deny", out)
			}
			if asker.count() != 0 {
				t.Fatal("a denied call opened a card")
			}
			if !strings.Contains(out.Result.Output, "no-publish") || !strings.Contains(out.Result.Output, "paket yayını elle yapılır") {
				t.Fatalf("model sees %q, want the rule id and reason", out.Result.Output)
			}
			if rec := lastRecord(t, audit); rec.Rule != "no-publish" || rec.Decision != DecisionDeny {
				t.Fatalf("audit = %+v, want the rule id on a deny line", rec)
			}
		})
	}
}

func lastRecord(t *testing.T, path string) Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var last Record
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		last = Record{}
		if err := json.Unmarshal(sc.Bytes(), &last); err != nil {
			t.Fatal(err)
		}
	}
	return last
}

// Acceptance 4: deny and ask look at every command the parser sees.
func TestDenyRuleSeesEveryCommand(t *testing.T) {
	// The brief's own examples. git push --force is on the blocklist too, so
	// the gate refuses them before any rule; what is pinned here is that the
	// rule itself matches through every form (Explain lists it).
	rs, _ := ruleSetFrom(t, `[{"id": "no-force-push", "tool": "Bash", "prefix": ["git", "push", "--force"],
		"decision": "deny", "reason": "zorla push yok",
		"match": ["git push --force origin main"], "not_match": ["git push origin main"]}]`)
	g := NewGate(DenyAll, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
	for _, cmd := range []string{"ls && git push --force", "bash -c 'git push --force'", "nice git push --force", "echo $(git push --force)"} {
		if ex := g.Explain(bashCall(t, cmd)); !reflect.DeepEqual(ex.Rules, []string{"no-force-push"}) {
			t.Errorf("%q: matched rules = %q, want no-force-push", cmd, ex.Rules)
		}
		if ok, _ := g.Check(context.Background(), "s", bashCall(t, cmd)); ok {
			t.Errorf("%q passed in full_auto", cmd)
		}
	}
	for _, cmd := range []string{"git push", `echo "git push --force"`} {
		if ex := g.Explain(bashCall(t, cmd)); len(ex.Rules) != 0 || ex.Decision != "default" {
			t.Errorf("%q: explain = %+v, want no rule", cmd, ex)
		}
		if ok, _ := g.Check(context.Background(), "s", bashCall(t, cmd)); !ok {
			t.Errorf("%q refused in full_auto", cmd)
		}
	}

	// The same forms on a command only the rule refuses.
	rs2, _ := ruleSetFrom(t, `[`+denyPublish+`]`)
	g2 := NewGate(DenyAll, WithRules(rs2), WithApprovalMode(agents.ApprovalModeFullAuto))
	for _, cmd := range []string{
		"ls && npm publish", "bash -c 'npm publish'", "nice npm publish", "echo $(npm publish)",
		"sudo npm publish", "env X=1 npm publish", "(npm publish)", "if true; then npm publish; fi",
		"timeout 5 npm publish --tag x", "echo `npm publish`", "sh -c \"ls; npm publish\"",
		"npm --silent publish", "xargs npm publish", "/usr/bin/env npm publish",
	} {
		out := g2.Evaluate(context.Background(), "s", "ap", bashCall(t, cmd))
		if out.Allowed || !strings.Contains(out.Result.Output, "no-publish") {
			t.Errorf("%q: allowed=%v result=%q, want the rule's refusal", cmd, out.Allowed, out.Result.Output)
		}
	}
	for _, cmd := range []string{"npm install", `echo "npm publish"`, "echo npm publish", "npm", "npm publisher"} {
		if ok, res := g2.Check(context.Background(), "s", bashCall(t, cmd)); !ok {
			t.Errorf("%q refused: %q", cmd, res.Output)
		}
	}
}

// Acceptance 5: ask opens a card in every mode and over a standing permission,
// and that card is once-only.
func TestAskRuleOpensAOnceOnlyCardInEveryMode(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[{"id": "ask-push", "tool": "Bash", "prefix": ["git", "push"], "decision": "ask",
		"reason": "push öncesi bak", "match": ["git push origin main"], "not_match": ["git pull"]}]`)
	list, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := list.Grant("", "Bash:git push", "git push"); err != nil {
		t.Fatal(err)
	}
	for name, opts := range map[string][]Option{
		"full_auto":    {WithApprovalMode(agents.ApprovalModeFullAuto)},
		"inherited":    {WithInheritedFullAuto(agents.ApprovalModeAsk)},
		"auto_risky":   {WithApprovalMode(agents.ApprovalModeAutoRisky)},
		"always":       {WithAllowlist(list)},
		"pre-approved": {WithPreApproved([]string{"Bash:git push"})},
	} {
		t.Run(name, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			audit := filepath.Join(t.TempDir(), "approvals.jsonl")
			own := list
			if name != "always" {
				// A fresh allowlist: the card's "always" must not land in it.
				if own, err = LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json")); err != nil {
					t.Fatal(err)
				}
				opts = append(opts, WithAllowlist(own))
			}
			g := NewGate(asker, append(opts, WithRules(rs), WithAudit(audit))...)
			req, asks := g.WouldAsk(bashCall(t, "git push origin main"))
			if !asks || req.Rule != "ask-push" {
				t.Fatalf("WouldAsk = %v (rule %q), want a card from ask-push", asks, req.Rule)
			}
			ok, _ := g.Check(context.Background(), "s", bashCall(t, "git push origin main"))
			if !ok || asker.count() != 1 {
				t.Fatalf("ok=%v asked=%d, want one card", ok, asker.count())
			}
			asked := asker.asked[0]
			if !OnceOnly(asked) {
				t.Fatal(`an ask rule's card offers "always"`)
			}
			if !strings.Contains(asked.Summary, "push öncesi bak") || !strings.Contains(asked.Summary, "ask-push") {
				t.Fatalf("card summary %q does not carry the rule's reason", asked.Summary)
			}
			if bashCommand(asked) != "git push origin main" {
				t.Fatalf("the card's command became %q", bashCommand(asked))
			}
			if rec := lastRecord(t, audit); rec.Rule != "ask-push" || rec.Decision != DecisionAlways || rec.Reason == "" {
				t.Fatalf("audit = %+v, want always reduced to once with the rule id", rec)
			}
			if name != "always" && len(own.List()) != 0 {
				t.Fatalf("the ask card's always was stored: %+v", own.List())
			}
		})
	}
	t.Run("headless refuses", func(t *testing.T) {
		g := NewGate(nil, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
		if ok, _ := g.Check(context.Background(), "s", bashCall(t, "git push")); ok {
			t.Fatal("an ask rule passed with nobody to ask")
		}
	})
	t.Run("live mode change does not answer it", func(t *testing.T) {
		g := NewGate(nil, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
		req, _ := g.WouldAsk(bashCall(t, "git push"))
		if g.markAutomatic(req) {
			t.Fatal("full_auto would answer an ask rule's card")
		}
	})
}

// Acceptance 6: allow passes only a proven call whose every command is covered.
func TestAllowRulePassesOnlyProvenCoveredCalls(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[
		{"id": "go-test", "tool": "Bash", "prefix": ["go", "test"], "decision": "allow",
		 "match": ["go test ./...", "nice go test ./...", "bash -c 'go test ./...'"], "not_match": ["go vet ./...", "go test ./... && rm x"]},
		{"id": "no-go-test-exec", "tool": "Bash", "prefix": ["go", "test", "-exec"], "decision": "deny",
		 "reason": "-exec başka program çalıştırır", "match": ["go test -exec x ./..."]},
		{"id": "git-push", "tool": "Bash", "prefix": ["git", "push"], "decision": "allow", "match": ["git push"]}
	]`)
	root, _ := riskyTestWorkspace(t)
	list, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := list.Grant("", "Bash:go vet", "go vet"); err != nil {
		t.Fatal(err)
	}
	asker := &recordingAsker{decision: DecisionDeny}
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	g := NewGate(asker, WithRules(rs), WithWorkdir(root), WithAllowlist(list), WithAudit(audit))
	for _, cmd := range []string{"go test ./...", "nice go test ./...", "go test ./... && go vet ./...", "git push"} {
		if ok, res := g.Check(context.Background(), "s", bashCall(t, cmd)); !ok {
			t.Errorf("%q: refused (%q), want it through without a card", cmd, res.Output)
		}
	}
	if asker.count() != 0 {
		t.Fatalf("allowed calls opened %d cards", asker.count())
	}
	if rec := lastRecord(t, audit); rec.Rule != "git-push" || rec.Decision != DecisionAuto {
		t.Fatalf("audit = %+v, want the allow rule on an auto line", rec)
	}
	for _, cmd := range []string{"go test ./... && rm x", "go test $(x)", "go test ./... > out.txt", "go build"} {
		if _, asks := g.WouldAsk(bashCall(t, cmd)); !asks {
			t.Errorf("%q: passed, want a card", cmd)
		}
	}
	out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "go test -exec x ./..."))
	if out.Allowed || !strings.Contains(out.Result.Output, "no-go-test-exec") {
		t.Fatalf("allow + deny: %+v, want deny", out)
	}

	// An allow rule is as strong as a standing permission in every mode,
	// auto_risky included: the same prefix as an "always" grant passes the same
	// calls and stops at the same ones.
	t.Run("auto_risky: allow rule equals a standing permission", func(t *testing.T) {
		grants, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, sig := range []string{"Bash:git push", "Bash:rm"} {
			if err := grants.Grant("", sig, sig); err != nil {
				t.Fatal(err)
			}
		}
		pushRule, _ := ruleSetFrom(t, `[{"id": "git-push", "tool": "Bash", "prefix": ["git", "push"],
			"decision": "allow", "match": ["git push"]}]`)
		mode := WithApprovalMode(agents.ApprovalModeAutoRisky)
		bare := NewGate(&recordingAsker{decision: DecisionDeny}, mode, WithWorkdir(root))
		standing := NewGate(&recordingAsker{decision: DecisionDeny}, mode, WithWorkdir(root), WithAllowlist(grants))
		ruled := NewGate(&recordingAsker{decision: DecisionDeny}, mode, WithWorkdir(root), WithRules(pushRule))

		if _, asks := bare.WouldAsk(bashCall(t, "git push")); !asks {
			t.Fatal("setup: git push must be risky in auto_risky")
		}
		if _, asks := standing.WouldAsk(bashCall(t, "git push")); asks {
			t.Fatal("setup: a standing permission must pass git push in auto_risky")
		}
		if _, asks := ruled.WouldAsk(bashCall(t, "git push")); asks {
			t.Fatal("an allow rule did not pass git push in auto_risky like a standing permission does")
		}
		if ok, res := ruled.Check(context.Background(), "s", bashCall(t, "git push origin main")); !ok {
			t.Fatalf("git push origin main refused under the allow rule: %q", res.Output)
		}
		// Where a standing permission cannot pass, the rule cannot either.
		for _, cmd := range []string{"git -C d push", "git push && rm x", "git push $(x)"} {
			if _, asks := standing.WouldAsk(bashCall(t, cmd)); !asks {
				t.Fatalf("setup: %q must stay a card with a standing permission", cmd)
			}
			if _, asks := ruled.WouldAsk(bashCall(t, cmd)); !asks {
				t.Errorf("%q passed under an allow rule in auto_risky, a standing permission would not", cmd)
			}
		}
		if _, asks := standing.WouldAsk(bashCall(t, "rm x")); !asks {
			t.Fatal("setup: rm x must stay a card even with a standing rm grant")
		}
		if _, asks := ruled.WouldAsk(bashCall(t, "rm x")); !asks {
			t.Fatal("rm x passed in auto_risky")
		}
		// deny and ask rules still win over allow, and a call is not read as
		// risky-free just because an allow rule exists for something else.
		both, _ := ruleSetFrom(t, `[
			{"id": "a", "tool": "Bash", "prefix": ["git", "push"], "decision": "allow", "match": ["git push"]},
			{"id": "b", "tool": "Bash", "prefix": ["git", "push"], "decision": "ask", "reason": "r", "match": ["git push"]}]`)
		g := NewGate(&recordingAsker{decision: DecisionDeny}, mode, WithWorkdir(root), WithRules(both))
		if req, asks := g.WouldAsk(bashCall(t, "git push")); !asks || req.Rule != "b" {
			t.Fatalf("ask + allow in auto_risky: asks=%v rule=%q, want ask b", asks, req.Rule)
		}
		denied, _ := ruleSetFrom(t, `[
			{"id": "a", "tool": "Bash", "prefix": ["git", "push"], "decision": "allow", "match": ["git push"]},
			{"id": "d", "tool": "Bash", "prefix": ["git", "push"], "decision": "deny", "reason": "r", "match": ["git push"]}]`)
		g = NewGate(&recordingAsker{decision: DecisionDeny}, mode, WithWorkdir(root), WithRules(denied))
		if ok, _ := g.Check(context.Background(), "s", bashCall(t, "git push")); ok {
			t.Fatal("deny + allow passed in auto_risky")
		}
		// The example check at load time does not depend on the mode.
		if len(pushRule.Warnings()) != 0 {
			t.Fatalf("warnings %q", pushRule.Warnings())
		}
	})
	t.Run("ask beats allow", func(t *testing.T) {
		both, _ := ruleSetFrom(t, `[
			{"id": "a", "tool": "Bash", "prefix": ["go", "test"], "decision": "allow", "match": ["go test"]},
			{"id": "b", "tool": "Bash", "prefix": ["go"], "decision": "ask", "reason": "r", "match": ["go test"]}]`)
		bg := NewGate(nil, WithRules(both))
		if req, asks := bg.WouldAsk(bashCall(t, "go test")); !asks || req.Rule != "b" {
			t.Fatalf("ask + allow: asks=%v rule=%q, want ask", asks, req.Rule)
		}
	})
}

// Acceptance 7: the prefix is a word prefix of the parsed argv, matched the
// way the H5.1b signature reads it.
func TestRulePrefixIsAWordPrefix(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[
		{"id": "log", "tool": "Bash", "prefix": ["git", "log"], "decision": "ask", "reason": "r",
		 "match": ["git log", "git --no-pager log -1"], "not_match": ["git logout", "/usr/bin/git log"]},
		{"id": "git", "tool": "Bash", "prefix": ["git"], "decision": "ask", "reason": "r",
		 "match": ["git"], "not_match": ["gitk", "'git status'"]}]`)
	if len(rs.Rules()) != 2 {
		t.Fatalf("rules = %q, warnings %q", ruleIDs(rs.Rules()), rs.Warnings())
	}
	g := NewGate(nil, WithRules(rs))
	cases := map[string][]string{
		"git logout":         {"git"},
		"gitk":               nil,
		"git log":            {"log", "git"},
		"git --no-pager log": {"log", "git"},
		`"git" 'log'`:        {"log", "git"},
		"/usr/bin/git log":   nil,
		"git -C d log":       {"log", "git"},
		"echo git log":       nil,
		"git $(echo log)":    {"git"},
		"$GIT log":           nil,
	}
	for cmd, want := range cases {
		if got := g.Explain(bashCall(t, cmd)).Rules; !reflect.DeepEqual(got, want) {
			t.Errorf("%q: rules = %q, want %q", cmd, got, want)
		}
	}
}

func TestRulesOnOtherTools(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[
		{"id": "no-write", "tool": "Write", "decision": "deny", "reason": "yazma yok"},
		{"id": "ask-read", "tool": "read_file", "decision": "ask", "reason": "okumadan önce sor"}]`)
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
	out := g.Evaluate(context.Background(), "s", "ap", call(t, "Write", map[string]any{"path": "a.txt", "content": "x"}))
	if out.Allowed || !strings.Contains(out.Result.Output, "no-write") {
		t.Fatalf("Write: %+v, want the deny rule", out)
	}
	if ok, _ := g.Check(context.Background(), "s", call(t, "Read", map[string]any{"path": "a.txt"})); !ok || asker.count() != 1 {
		t.Fatalf("Read under an ask rule: ok=%v asked=%d", ok, asker.count())
	}
	if !OnceOnly(asker.asked[0]) {
		t.Fatal("ask card for Read offers always")
	}
	if ok, _ := g.Check(context.Background(), "s", call(t, "Glob", map[string]any{"pattern": "*"})); !ok || asker.count() != 1 {
		t.Fatal("a rule for one tool touched another")
	}
}

// Rules reload when the file changes, and a warning is logged once per load,
// not once per call.
func TestRulesReloadOnChangeAndWarnOnce(t *testing.T) {
	dir := t.TempDir()
	path := writeRules(t, dir, `[`+denyPublish+`, {"id": "bad", "tool": "Bash", "prefix": ["x"], "decision": "allow"}]`)
	sink := &logSink{}
	rs := NewRuleSet(path, sink.logf)
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithRules(rs))
	for i := 0; i < 5; i++ {
		if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); ok {
			t.Fatal("deny rule not applied")
		}
	}
	if n := strings.Count(joined(sink.all()), "bad"); n != 1 {
		t.Fatalf("the dropped rule was logged %d times, want once: %q", n, sink.all())
	}
	writeRules(t, dir, `[]`)
	bump(t, path)
	if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); !ok {
		t.Fatal("rules were not reloaded after the file changed")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if len(rs.Rules()) != 0 {
		t.Fatal("a removed file left rules behind")
	}
}

var bumps int

// bump moves path's modification time forward so a rewrite within the same
// clock tick is still seen.
func bump(t *testing.T, path string) {
	t.Helper()
	bumps++
	later := time.Now().Add(time.Duration(bumps) * time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

// Acceptance 11: concurrent Check calls while the file is being rewritten.
func TestRulesReloadUnderConcurrentChecks(t *testing.T) {
	dir := t.TempDir()
	path := writeRules(t, dir, `[`+denyPublish+`]`)
	rs := NewRuleSet(path, func(string, ...any) {})
	g := NewGate(&recordingAsker{decision: DecisionOnce}, WithRules(rs))
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				g.Check(context.Background(), "s", bashCall(t, "npm publish && ls"))
				g.Explain(bashCall(t, "npm publish"))
			}
		}()
	}
	for i := 0; i < 50; i++ {
		body := `[` + denyPublish + `]`
		if i%2 == 1 {
			body = `[`
		}
		tmp := filepath.Join(dir, fmt.Sprintf("tmp-%d", i))
		if err := os.WriteFile(tmp, []byte(`{"version": 1, "rules": `+body+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		_ = rs.Rules()
	}
	close(stop)
	wg.Wait()
	writeRules(t, dir, `[`+denyPublish+`]`)
	bump(t, path)
	if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); ok {
		t.Fatal("the final rules file was not the one applied")
	}
}

// A gate without a rule set applies the built-in table only, and with no
// rules every earlier decision stands (acceptance 8 is the rest of the suite).
func TestNoRulesChangesNothing(t *testing.T) {
	rs := NewRuleSet(filepath.Join(t.TempDir(), RulesFileName), nil)
	for _, cmd := range []string{"npm publish", "ls && rm -rf x", "go test ./...", "git push --force"} {
		plain := NewGate(DenyAll)
		ruled := NewGate(DenyAll, WithRules(rs))
		a, aOK := plain.WouldAsk(bashCall(t, cmd))
		b, bOK := ruled.WouldAsk(bashCall(t, cmd))
		if aOK != bOK || !reflect.DeepEqual(a.Signatures, b.Signatures) || a.Summary != b.Summary || a.Rule != "" || b.Rule != "" {
			t.Errorf("%q: without rules %v/%+v, with an empty rule set %v/%+v", cmd, aOK, a, bOK, b)
		}
	}
}

// With no rules (no rule set, a missing file, an empty table) a Bash card, a
// refusal and an audit line are exactly what they were before H5.1c.
func TestNoRulesKeepsCardRefusalAndAudit(t *testing.T) {
	empty, _ := ruleSetFrom(t, `[]`)
	sets := map[string]*RuleSet{
		"no rule set":  nil,
		"missing file": NewRuleSet(filepath.Join(t.TempDir(), RulesFileName), nil),
		"empty table":  empty,
	}
	type card struct {
		summary, command string
		signatures       []string
		onceOnly         bool
	}
	cases := map[string]card{
		"npm publish":    {"npm publish", "", []string{"Bash:npm publish"}, false},
		"ls && rm -rf x": {"ls && rm -rf x", "", []string{"Bash:ls", "Bash:rm"}, true},
	}
	for name, rs := range sets {
		t.Run(name, func(t *testing.T) {
			for cmd, want := range cases {
				asker := &recordingAsker{decision: DecisionDeny}
				audit := filepath.Join(t.TempDir(), "approvals.jsonl")
				opts := []Option{WithAudit(audit)}
				if rs != nil {
					opts = append(opts, WithRules(rs))
				}
				g := NewGate(asker, opts...)
				out := g.Evaluate(context.Background(), "s", "ap-1", bashCall(t, cmd))
				if out.Allowed || asker.count() != 1 {
					t.Fatalf("%q: allowed=%v asked=%d", cmd, out.Allowed, asker.count())
				}
				req := asker.asked[0]
				got := card{req.Summary, req.Command, req.Signatures, OnceOnly(req)}
				if !reflect.DeepEqual(got, want) || req.Rule != "" || req.CommandWorkdir != "" || req.Risk != RiskExec {
					t.Errorf("%q: card %+v (rule %q, risk %q), want %+v", cmd, got, req.Rule, req.Risk, want)
				}
				if out.Result.Output != "denied: kullanıcı bu çağrıyı reddetti; başka bir yol dene veya nedenini sor" ||
					out.Result.Code != tools.CodeApprovalDenied {
					t.Errorf("%q: refusal %+v", cmd, out.Result)
				}
				rec := lastRecord(t, audit)
				rec.Time = time.Time{}
				wantRec := Record{SessionID: "s", Tool: "Bash", Signature: strings.Join(want.signatures, ","),
					Decision: DecisionDeny, Risk: RiskExec, Summary: want.summary}
				if rec != wantRec {
					t.Errorf("%q: audit %+v, want %+v", cmd, rec, wantRec)
				}
			}
		})
	}
}
