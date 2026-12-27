package approval

// K4: reading an environment file (.env, .env.*) inside the session root asks
// once, in every mode, over every grant (protected row project-env, class
// read_ask). No "always", no session grant: each read asks - except that a
// file read once with approval is not asked about again in the same turn
// (the gate's life; ForgetTurnReads for a gate that outlives one). Writing
// stays as it was; secret paths outside the root stay as they were.
//
// Nothing here runs a shell command: every command is only parsed.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func envFixture(t *testing.T) protectedFixture {
	t.Helper()
	f := newProtectedFixture(t)
	for _, name := range []string{".env.local", ".env.example", ".env.sample", ".env.template", ".env.dist", ".env.defaults", "a.txt"} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A Python virtualenv named .env is a directory: its files are not
	// environment files.
	if err := os.MkdirAll(filepath.Join(f.root, "venv", ".env", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "venv", ".env", "lib", "site.py"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, ".env"), filepath.Join(f.root, "envlink")); err != nil {
		t.Fatal(err)
	}
	return f
}

func readCall(t *testing.T, tool, path string) tools.Call {
	return call(t, tool, map[string]any{"path": path})
}

// envCard reports whether call opened a card that the env row decided.
func envCard(t *testing.T, g *Gate, asker *recordingAsker, c tools.Call) (Request, bool) {
	t.Helper()
	before := asker.count()
	g.Evaluate(context.Background(), "s", "ap", c)
	if asker.count() == before {
		return Request{}, false
	}
	asker.mu.Lock()
	defer asker.mu.Unlock()
	req := asker.asked[len(asker.asked)-1]
	return req, req.Rule == protectedRulePrefix+"project-env"
}

// Acceptance 8: Read .env asks in ask and in full_auto; approved passes,
// refused does not.
func TestK4ReadEnvAsksInEveryMode(t *testing.T) {
	f := envFixture(t)
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, tool := range []string{tools.ToolRead, tools.ToolReadMediaFile, "read_file"} {
			for _, path := range []string{".env", ".env.local", filepath.Join(f.root, ".env"), "envlink"} {
				deny := &recordingAsker{decision: DecisionDeny}
				g := NewGate(deny, WithApprovalMode(mode), WithWorkdir(f.root), WithPreApproved([]string{"Read:*"}))
				req, ok := envCard(t, g, deny, readCall(t, tool, path))
				if !ok {
					t.Fatalf("%s %s %s: no env card (%+v)", mode, tool, path, req)
				}
				if !OnceOnly(req) || !strings.HasPrefix(req.Summary, "[korumalı yol project-env") || !strings.Contains(req.Summary, "API anahtarı") {
					t.Fatalf("%s %s: card %+v", tool, path, req)
				}
				if out := g.Evaluate(context.Background(), "s", "ap2", readCall(t, tool, path)); out.Allowed {
					t.Fatalf("%s %s: refused card let the read through", tool, path)
				}
				once := &recordingAsker{decision: DecisionAlways}
				g = NewGate(once, WithApprovalMode(mode), WithWorkdir(f.root))
				if out := g.Evaluate(context.Background(), "s", "ap3", readCall(t, tool, path)); !out.Allowed || once.count() != 1 {
					t.Fatalf("%s %s: approved card: %+v", tool, path, out)
				}
				if len(g.SessionGrants()) != 0 {
					t.Fatalf("an env card left a session grant: %v", g.SessionGrants())
				}
			}
		}
	}
	// Nobody to ask (a sub-agent, a queue run): refused, as a protected card is.
	g := NewGate(DenyAll, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	if out := g.Evaluate(context.Background(), "s", "ap", readCall(t, tools.ToolRead, ".env")); out.Allowed {
		t.Fatal("a headless gate let .env be read")
	}
}

// Acceptance 9: the example files, and a directory named .env, ask nothing.
func TestK4EnvExamplesAreFree(t *testing.T) {
	f := envFixture(t)
	asker := &recordingAsker{decision: DecisionDeny}
	g, _ := f.fullAutoEverywhere(t, asker)
	for _, name := range []string{".env.example", ".env.sample", ".env.template", ".env.dist", ".env.defaults", ".ENV.Example", "venv/.env/lib/site.py", "a.txt"} {
		if out := g.Evaluate(context.Background(), "s", "ap", readCall(t, tools.ToolRead, name)); !out.Allowed {
			t.Errorf("Read %s: %+v", name, out)
		}
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat "+name)); !out.Allowed {
			t.Errorf("cat %s: %+v", name, out)
		}
	}
	if asker.count() != 0 {
		t.Fatalf("%d cards for files that are not environment files", asker.count())
	}
}

// Acceptance 10: the shell forms that read an env file ask; writes and
// name-only commands do not.
func TestK4ShellReadsOfEnvAsk(t *testing.T) {
	f := envFixture(t)
	for _, command := range []string{
		"cat .env", "source .env", ". .env", "grep KEY .env", "cat < .env", "cat .e*", "head .env.local",
		"cat .env*", "cat ./.env", "cat sub/../.env", "cat envlink", "nice cat .env", "bash -c 'cat .env'",
		"export $(cat .env | xargs)", "while read l; do echo $l; done < .env", "cp .env /tmp/leak",
		"cat $D/.env", "cat .env$X", "cat {.env,a.txt}", "cat */.env", "cat .*", "cat " + filepath.Join(f.root, ".env"),
		"docker run --env-file .env img", "docker run --env-file=.env img", "diff .env .env.example",
		"cd sub && cat ../.env", "cd $X && cat .env",
	} {
		asker := &recordingAsker{decision: DecisionDeny}
		g, _ := f.fullAutoEverywhere(t, asker)
		req, ok := envCard(t, g, asker, bashCall(t, command))
		if !ok {
			t.Errorf("%s: no env card (cards %d, %+v)", command, asker.count(), req)
			continue
		}
		if !OnceOnly(req) || !strings.Contains(req.Summary, command) {
			t.Errorf("%s: card %+v", command, req)
		}
	}
	for _, command := range []string{
		"echo KEY=1 > .env", "echo KEY=1 >> .env.local", "ls -la .env", "ls .env*", "rm .env", "touch .env",
		"mv .env .env.bak", "chmod 600 .env", "tee .env < a.txt", "echo .env", "find . -name .env",
		"test -f .env", "[ -f .env ]", "cat *.txt", "cat .git*", "cat $F", "cat a.txt", "cat .env.example",
		"cp a.txt .env",
	} {
		asker := &recordingAsker{decision: DecisionDeny}
		g, _ := f.fullAutoEverywhere(t, asker)
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command)); !out.Allowed || asker.count() != 0 {
			t.Errorf("%s: outcome %+v, cards %d; want unchanged (no card)", command, out, asker.count())
		}
	}
}

// Acceptance 11: once approved in a turn, the same file is not asked about
// again in that turn (by Read or by the shell); the next turn asks again.
func TestK4ApprovedReadHoldsForTheTurn(t *testing.T) {
	f := envFixture(t)
	asker := &recordingAsker{decision: DecisionOnce}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	ctx := context.Background()
	if out := g.Evaluate(ctx, "s", "a1", readCall(t, tools.ToolRead, ".env")); !out.Allowed || asker.count() != 1 {
		t.Fatalf("first read: %+v, cards %d", out, asker.count())
	}
	for _, c := range []tools.Call{
		readCall(t, tools.ToolRead, ".env"), readCall(t, tools.ToolRead, filepath.Join(f.root, ".env")),
		readCall(t, tools.ToolRead, "envlink"), bashCall(t, "cat .env"), bashCall(t, "grep KEY .env"),
	} {
		if _, ask := g.WouldAsk(c); ask {
			t.Fatalf("%s: asks again in the same turn", c.Input)
		}
		if out := g.Evaluate(ctx, "s", "a2", c); !out.Allowed || asker.count() != 1 {
			t.Fatalf("%s: %+v, cards %d", c.Input, out, asker.count())
		}
	}
	// Another env file still asks.
	if out := g.Evaluate(ctx, "s", "a3", readCall(t, tools.ToolRead, ".env.local")); !out.Allowed || asker.count() != 2 {
		t.Fatalf(".env.local: %+v, cards %d", out, asker.count())
	}
	// A refused card remembers nothing.
	deny := &recordingAsker{decision: DecisionDeny}
	g2 := NewGate(deny, WithWorkdir(f.root))
	g2.Evaluate(ctx, "s", "b1", readCall(t, tools.ToolRead, ".env"))
	g2.Evaluate(ctx, "s", "b2", readCall(t, tools.ToolRead, ".env"))
	if deny.count() != 2 {
		t.Fatalf("a refused read was remembered: %d cards", deny.count())
	}
	// The next turn: a new gate (the gateway builds one per turn), or the
	// same gate told the turn ended.
	g.ForgetTurnReads()
	if out := g.Evaluate(ctx, "s", "a4", readCall(t, tools.ToolRead, ".env")); !out.Allowed || asker.count() != 3 {
		t.Fatalf("next turn: %+v, cards %d; want a new card", out, asker.count())
	}
	g3 := NewGate(asker, WithWorkdir(f.root))
	if _, ask := g3.WouldAsk(readCall(t, tools.ToolRead, ".env")); !ask {
		t.Fatal("a new turn's gate did not ask")
	}
}

// Acceptance 13: writing an env file is decided as before. Edit, whose diff
// shows the file, asks for the read since fix round 1
// (TestFix1EditEnvNeedsTheReadApproval).
func TestK4EnvWritesUnchanged(t *testing.T) {
	f := envFixture(t)
	for _, c := range []tools.Call{
		call(t, "Write", map[string]any{"path": ".env", "content": "x"}),
		bashCall(t, "echo x > .env"),
	} {
		asker := &recordingAsker{decision: DecisionDeny}
		g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
		if out := g.Evaluate(context.Background(), "s", "ap", c); !out.Allowed || asker.count() != 0 {
			t.Errorf("full_auto %s: %+v, cards %d", c.Input, out, asker.count())
		}
		asker = &recordingAsker{decision: DecisionDeny}
		g = NewGate(asker, WithApprovalMode(agents.ApprovalModeAsk), WithWorkdir(f.root))
		g.Evaluate(context.Background(), "s", "ap", c)
		// The ordinary card: no rule (a write redirection is once-only by
		// itself, as before - H5.1b).
		if asker.count() != 1 || asker.asked[0].Rule != "" || strings.HasPrefix(asker.asked[0].Summary, "[") {
			t.Errorf("ask %s: cards %+v; want the ordinary write card", c.Input, asker.asked)
		}
	}
}

// Acceptance 14: secret paths outside the root are decided as before.
func TestK4EnvOutsideTheRootUnchanged(t *testing.T) {
	f := envFixture(t)
	asker := &recordingAsker{decision: DecisionOnce}
	g, _ := f.fullAutoEverywhere(t, asker)
	for _, command := range []string{"cat ../other/.env", "cat " + filepath.Join(f.base, "other", ".env")} {
		out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
		if out.Allowed || asker.count() != 0 || !strings.Contains(out.Result.Output, "project-secret") {
			t.Errorf("%s: %+v; want the project-secret refusal", command, out)
		}
	}
	// The Read tool outside the root is refused by the tool itself, as before:
	// the gate adds no card.
	if out := g.Evaluate(context.Background(), "s", "ap", readCall(t, tools.ToolRead, filepath.Join(f.base, "other", ".env"))); !out.Allowed || asker.count() != 0 {
		t.Errorf("Read outside: %+v, cards %d", out, asker.count())
	}
}

// Acceptance 15 (gate side): Explain reports the new class.
func TestK4ExplainShowsReadAsk(t *testing.T) {
	f := envFixture(t)
	g := NewGate(DenyAll, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	for _, c := range []tools.Call{bashCall(t, "cat .env"), readCall(t, tools.ToolRead, ".env")} {
		ex := g.Explain(c)
		if ex.Decision != "ask" || !ex.OnceOnly || len(ex.Protected) != 1 ||
			ex.Protected[0] != (ProtectedUse{ID: "project-env", Class: "read_ask", Access: "read"}) {
			t.Fatalf("%s: explain = %+v", c.Input, ex)
		}
	}
	if ex := g.Explain(bashCall(t, "echo x > .env")); ex.Decision != "default" || len(ex.Protected) != 0 {
		t.Fatalf("write: explain = %+v", ex)
	}
}
