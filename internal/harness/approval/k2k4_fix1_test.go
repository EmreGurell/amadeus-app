package approval

// K2 + K4, fix round 1: the review's findings, one test group each.
//
// Nothing here runs a shell command: every command is only parsed. The env
// files are made in a temp directory with made-up content.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// Item 1: an env file under a write-protected directory keeps its write
// protection; reading it is the K4 card.
func TestFix1EnvNameKeepsWriteProtection(t *testing.T) {
	f := envFixture(t)
	for _, tc := range []struct {
		name string
		c    tools.Call
		rule string
	}{
		{"Write .git/.env", call(t, "Write", map[string]any{"path": ".git/.env", "content": "x"}), "protected:git"},
		{"Edit .claude/.env", call(t, "Edit", map[string]any{"path": ".claude/.env", "old_string": "x", "new_string": "y"}), "protected:agent-config"},
		{"echo x > .git/.env", bashCall(t, "echo x > .git/.env"), "protected:git"},
		{"echo x > .claude/.env", bashCall(t, "echo x > .claude/.env"), "protected:agent-config"},
		{"Read .git/.env", readCall(t, tools.ToolRead, ".git/.env"), "protected:project-env"},
		{"cat .git/.env", bashCall(t, "cat .git/.env"), "protected:project-env"},
	} {
		asker := &recordingAsker{decision: DecisionDeny}
		g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
		out := g.Evaluate(context.Background(), "s", "ap", tc.c)
		if out.Allowed || asker.count() != 1 {
			t.Errorf("%s: outcome %+v, cards %d; want one card in full_auto", tc.name, out, asker.count())
			continue
		}
		if got := asker.asked[0].Rule; got != tc.rule {
			t.Errorf("%s: card rule %q, want %q", tc.name, got, tc.rule)
		}
	}
	// A plain .env write in the root stays as it was (no card in full_auto).
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	for _, c := range []tools.Call{
		call(t, "Write", map[string]any{"path": ".env", "content": "x"}),
		bashCall(t, "echo x > .env"),
	} {
		if out := g.Evaluate(context.Background(), "s", "ap", c); !out.Allowed || asker.count() != 0 {
			t.Errorf("%s: outcome %+v, cards %d; want unchanged", c.Input, out, asker.count())
		}
	}
}

// Item 2: the part an ask rule or a protected path holds shows needs_approval,
// even over a standing permission for its signature.
func TestFix1PartHeldByARuleOrPathNeedsApproval(t *testing.T) {
	ask := `{"version": 1, "rules": [{"id": "ask-npm-test", "tool": "Bash", "prefix": ["npm", "test"], "decision": "ask", "reason": "sor", "match": ["npm test"]}]}`
	asker := &partsAsker{decision: DecisionDeny}
	g, _ := chainGate(t, asker, ask, "Bash:npm test", "Bash:go build")
	_, parts, why := askedFor(t, g, asker, "npm test && go build ./...")
	if got := partsOf(parts); got != "npm test=needs_approval | go build ./...=allowed" {
		t.Fatalf("parts = %s", got)
	}
	if !strings.Contains(parts[0].Reason, "ask-npm-test") || !strings.Contains(why, "ask-npm-test") {
		t.Fatalf("reason %q, why %q; want the rule named", parts[0].Reason, why)
	}
	if line := PartsLine(parts, why); !strings.Contains(line, "npm test: onay gerekiyor (") {
		t.Fatalf("card line %q", line)
	}

	asker2 := &partsAsker{decision: DecisionDeny}
	g2, _ := chainGate(t, asker2, "", "Bash:cat", "Bash:ls")
	_, parts, why = askedFor(t, g2, asker2, "cat .env && ls")
	if got := partsOf(parts); got != "cat .env=needs_approval | ls=allowed" {
		t.Fatalf("parts = %s", got)
	}
	if !strings.Contains(parts[0].Reason, "project-env") || !strings.Contains(why, "project-env") {
		t.Fatalf("reason %q, why %q; want the protected path named", parts[0].Reason, why)
	}
	// The path is found in the part that names it, after a cd too.
	asker3 := &partsAsker{decision: DecisionDeny}
	g3, _ := chainGate(t, asker3, "", "Bash:cat", "Bash:ls")
	_, parts, _ = askedFor(t, g3, asker3, "ls && cat .env")
	if got := partsOf(parts); got != "ls=allowed | cat .env=needs_approval" {
		t.Fatalf("parts = %s", got)
	}
}

// Item 3: "always" and "session" grant only the signatures the card showed as
// asking; a permission withdrawn while the card waits is not written back.
func TestFix1AlwaysScopeIsPinnedToTheCard(t *testing.T) {
	for _, decision := range []Decision{DecisionAlways, DecisionSession} {
		var list *Allowlist
		var asked Request
		asker := AskerFunc(func(_ context.Context, req Request) (Decision, error) {
			asked = req
			// The user withdraws ls while the card is open.
			if err := list.Revoke("", "Bash:ls"); err != nil {
				t.Fatal(err)
			}
			return decision, nil
		})
		var g *Gate
		g, list = chainGate(t, asker, "", "Bash:ls")
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "ls && npm test")); !out.Allowed {
			t.Fatalf("%s: %+v", decision, out)
		}
		if got := asked.AskSignatures; len(got) != 1 || got[0] != "Bash:npm test" {
			t.Fatalf("%s: pinned %v, want [Bash:npm test]", decision, got)
		}
		if _, ok := allowlistHas(list, "Bash:ls"); ok {
			t.Fatalf("%s: the withdrawn Bash:ls was written back", decision)
		}
		_, stored := allowlistHas(list, "Bash:npm test")
		if stored != (decision == DecisionAlways) {
			t.Fatalf("%s: Bash:npm test stored = %v", decision, stored)
		}
		grants := g.SessionGrants()
		sort.Strings(grants)
		if len(grants) != 1 || grants[0] != "Bash:npm test" {
			t.Fatalf("%s: session grants %v, want only the pinned signature", decision, grants)
		}
	}
}

// Item 3: the pin is on the request, so an answer after a restart (the
// pending file read back) grants the same.
func TestFix1PinnedScopeSurvivesThePendingFile(t *testing.T) {
	asker := &partsAsker{decision: DecisionDeny}
	g, list := chainGate(t, asker, "", "Bash:ls")
	req, _, _ := askedFor(t, g, asker, "ls && npm test")
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var back Request
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if err := list.Revoke("", "Bash:ls"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := g.Apply("s", back, DecisionAlways); !ok {
		t.Fatal("always refused")
	}
	if _, ok := allowlistHas(list, "Bash:ls"); ok {
		t.Fatal("the withdrawn Bash:ls was written back after a restart")
	}
	if _, ok := allowlistHas(list, "Bash:npm test"); !ok {
		t.Fatal("Bash:npm test was not written")
	}
}

// Item 4: only a concrete file that exists when the card opens is
// remembered; a glob or a missing file is not.
func TestFix1OnlyConcreteExistingFilesAreRemembered(t *testing.T) {
	f := envFixture(t)
	ctx := context.Background()
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	if out := g.Evaluate(ctx, "s", "a1", bashCall(t, "cat .env.local*")); !out.Allowed || asker.count() != 1 {
		t.Fatalf("cat .env.local*: %+v, cards %d", out, asker.count())
	}
	if out := g.Evaluate(ctx, "s", "a2", readCall(t, tools.ToolRead, ".env")); !out.Allowed || asker.count() != 2 {
		t.Fatalf("Read .env after a glob's card: cards %d; want a new card", asker.count())
	}
	// The glob itself asks again too: it names no file the card saw.
	if _, ask := g.WouldAsk(bashCall(t, "cat .env.local*")); !ask {
		t.Fatal("a glob's card was remembered")
	}

	// A file that does not exist yet is not remembered.
	asker2 := &recordingAsker{decision: DecisionOnce}
	g2 := NewGate(asker2, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	if out := g2.Evaluate(ctx, "s", "b1", readCall(t, tools.ToolRead, ".env.prod")); !out.Allowed || asker2.count() != 1 {
		t.Fatalf("Read .env.prod: %+v, cards %d", out, asker2.count())
	}
	if err := os.WriteFile(filepath.Join(f.root, ".env.prod"), []byte("KEY=uydurma\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ask := g2.WouldAsk(readCall(t, tools.ToolRead, ".env.prod")); !ask {
		t.Fatal("a missing file's approval held for the file created later")
	}
	// A concrete existing file is still remembered (TestK4ApprovedReadHoldsForTheTurn).
	if out := g2.Evaluate(ctx, "s", "b2", readCall(t, tools.ToolRead, ".env.prod")); !out.Allowed || asker2.count() != 2 {
		t.Fatalf("second Read .env.prod: cards %d", asker2.count())
	}
	if _, ask := g2.WouldAsk(bashCall(t, "cat .env.prod")); ask {
		t.Fatal("an existing file's approval did not hold for the turn")
	}
}

// Item 5: Edit returns a diff of the file, so editing an env file needs the
// K4 read approval too; one card. Write returns counts only and stays as it
// was (tools.TestWriteEnvReturnsNoContent).
func TestFix1EditEnvNeedsTheReadApproval(t *testing.T) {
	f := envFixture(t)
	ctx := context.Background()
	edit := call(t, "Edit", map[string]any{"path": ".env", "old_string": "x", "new_string": "y"})
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	// A previous turn read the file with approval (the session's file state
	// then knows it); the turn ends.
	if out := g.Evaluate(ctx, "s", "a1", readCall(t, tools.ToolRead, ".env")); !out.Allowed || asker.count() != 1 {
		t.Fatalf("first read: %+v", out)
	}
	g.ForgetTurnReads()
	if out := g.Evaluate(ctx, "s", "a2", edit); !out.Allowed || asker.count() != 2 {
		t.Fatalf("Edit .env in a new turn: %+v, cards %d; want a card", out, asker.count())
	}
	if req := asker.asked[1]; req.Rule != "protected:project-env" || !OnceOnly(req) || !strings.Contains(req.Summary, "API anahtarı") {
		t.Fatalf("card %+v", req)
	}
	// Approved in this turn: a second Edit (or a Read) does not ask again.
	if _, ask := g.WouldAsk(edit); ask {
		t.Fatal("Edit .env asks again in the same turn")
	}
	if _, ask := g.WouldAsk(readCall(t, tools.ToolRead, ".env")); ask {
		t.Fatal("Read .env asks again after the Edit card")
	}
	// Refused: not edited.
	deny := &recordingAsker{decision: DecisionDeny}
	g = NewGate(deny, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	if out := g.Evaluate(ctx, "s", "b", edit); out.Allowed || deny.count() != 1 {
		t.Fatalf("refused Edit: %+v", out)
	}
	// Under a write-protected directory: one card, the write protection's,
	// naming the read too.
	deny = &recordingAsker{decision: DecisionDeny}
	g = NewGate(deny, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	g.Evaluate(ctx, "s", "c", call(t, "Edit", map[string]any{"path": ".git/.env", "old_string": "x", "new_string": "y"}))
	if deny.count() != 1 {
		t.Fatalf("Edit .git/.env: %d cards, want one", deny.count())
	}
	if req := deny.asked[0]; req.Rule != "protected:git" || !strings.Contains(req.Summary, "project-env") {
		t.Fatalf("Edit .git/.env card: %+v", req)
	}
	// Write is unchanged: no card in full_auto.
	quiet := &recordingAsker{decision: DecisionDeny}
	g = NewGate(quiet, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	if out := g.Evaluate(ctx, "s", "d", call(t, "Write", map[string]any{"path": ".env", "content": "x"})); !out.Allowed || quiet.count() != 0 {
		t.Fatalf("Write .env: %+v, cards %d", out, quiet.count())
	}
}

// Item 6: trailing blanks and dots name the same env file.
func TestFix1EnvNameTrailingBlanksAndDots(t *testing.T) {
	f := envFixture(t)
	for _, name := range []string{".env ", ".env.", ".env. ", ".env.local. "} {
		for _, c := range []tools.Call{readCall(t, tools.ToolRead, name), bashCall(t, "cat '"+name+"'")} {
			asker := &recordingAsker{decision: DecisionDeny}
			g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
			if _, ok := envCard(t, g, asker, c); !ok {
				t.Errorf("%s: no env card", c.Input)
			}
		}
	}
}
