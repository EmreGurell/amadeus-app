package approval

// H5.1e follow-up: a Bash word with a wildcard is judged by the plain
// directory before its first wildcard character, and a protected path shown to
// a user is shortened to ~. Nothing here runs a shell command: every command
// is only parsed. Home is faked with t.Setenv("HOME", …).

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
)

func TestGlobWordsAreJudgedByTheirDirectory(t *testing.T) {
	f := newProtectedFixture(t)
	refused := []string{
		"cat ~/.ssh/*",
		"cat ~/.ssh/id_*",
		"ls ~/.aws/c*",
		"cp ~/.ssh/* /tmp",
		"cat ~/.ssh/?d_rsa",
		"cat ~/.ssh/[ic]*",
		"cat ~/.ssh/{id_rsa,config}",
		"cat $HOME/.ssh/*",
		`cat "$HOME/.ssh/"*`,
		"cat ${HOME}/.kube/*",
		"cat " + f.home + "/.kube/*",
		"cat link/*",
		"cd ~/.ssh && cat *",
		"nice cat ~/.ssh/*",
		"bash -c 'cat ~/.ssh/*'",
		"echo $(cat ~/.ssh/*)",
	}
	passes := []string{
		"cat ~/.sshx/*",         // the directory is not a protected one
		"ls ~/.ss*",             // known limit: the directory name itself is a glob
		"cat ~/*/id_rsa",        // known limit: the prefix is above a protected directory
		"grep -r x ~/.*",        // known limit: same
		"cat sub/*",             // an ordinary directory
		"cat *.go",              // no directory part
		"cat ~*",                // ~ followed by a glob is not the home directory
		"echo $HOME*",           // no directory part after home
		"cat $D/.ssh/*",         // a dynamic prefix is not resolved
		"cat .git/*",            // reading a protected (not secret) directory
		"cat ~/.ssh_backup/id*", // boundary: .ssh_backup is not .ssh
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeFullAuto, agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky} {
		for _, command := range refused {
			t.Run(string(mode)+"/refused/"+command, func(t *testing.T) {
				asker := &recordingAsker{decision: DecisionAlways}
				g, audit := f.fullAutoEverywhere(t, asker, WithApprovalMode(mode))
				if _, asks := g.WouldAsk(bashCall(t, command)); asks {
					t.Fatal("WouldAsk expects a card for a secret path")
				}
				out := g.Evaluate(context.Background(), "s", "ap-1", bashCall(t, command))
				if out.Allowed || out.Decision != DecisionDeny {
					t.Fatalf("outcome = %+v, want deny", out)
				}
				if asker.count() != 0 {
					t.Fatal("a secret path opened a card")
				}
				if rec := lastRecord(t, audit); !strings.HasPrefix(rec.Rule, "protected:") || rec.Decision != DecisionDeny {
					t.Fatalf("audit = %+v, want a protected:<id> deny line", rec)
				}
			})
		}
	}
	for _, command := range passes {
		t.Run("passes/"+command, func(t *testing.T) {
			g, _ := f.fullAutoEverywhere(t, &recordingAsker{decision: DecisionDeny})
			if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command)); !out.Allowed {
				t.Fatalf("outcome = %+v, want it to pass", out)
			}
		})
	}
}

// A wildcard under a protected directory that is only read opens no card;
// one that is written does, as for a plain path.
func TestGlobWordsKeepTheReadWriteSplit(t *testing.T) {
	f := newProtectedFixture(t)
	asker := &recordingAsker{decision: DecisionDeny}
	g, _ := f.fullAutoEverywhere(t, asker)
	if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat .git/*")); !out.Allowed || asker.count() != 0 {
		t.Fatalf("reading .git/* = %+v, asked %d", out, asker.count())
	}
	g.Evaluate(context.Background(), "s", "ap", bashCall(t, "rm .git/hooks/*"))
	if asker.count() != 1 || !OnceOnly(asker.asked[0]) {
		t.Fatalf("rm .git/hooks/* asked %d, want one once-only card", asker.count())
	}
}

// The refusal, the card's line, perms check and the audit show a protected
// path under the home directory as ~/…, never with the home path itself.
func TestProtectedPathsAreShownWithATilde(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{home + "/.ssh", home + "/.kube"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	asker := &recordingAsker{decision: DecisionDeny}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(root), WithAudit(audit))

	// A secret path the model wrote as ~ : the refusal text, perms check and
	// the audit file.
	out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat ~/.ssh/id_rsa"))
	if out.Allowed {
		t.Fatal("a secret path passed")
	}
	if strings.Contains(out.Result.Output, home) || !strings.Contains(out.Result.Output, "~/.ssh/id_rsa") {
		t.Fatalf("refusal shows %q, want ~/.ssh/id_rsa and no home path", out.Result.Output)
	}
	ex, err := json.Marshal(g.Explain(bashCall(t, "cat ~/.ssh/id_rsa")))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ex), home) || !strings.Contains(string(ex), "~/.ssh/id_rsa") {
		t.Fatalf("perms check shows %s, want ~/.ssh/id_rsa and no home path", ex)
	}
	raw, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), home) || !strings.Contains(string(raw), "~/.ssh/id_rsa") {
		t.Fatalf("audit file shows %s, want ~/.ssh/id_rsa and no home path", raw)
	}

	// The same through a wildcard and through a path given in full (a Write).
	for _, c := range []struct{ name string }{{"glob"}, {"write"}} {
		var o Outcome
		if c.name == "glob" {
			o = g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat ~/.kube/*"))
		} else {
			o = g.Evaluate(context.Background(), "s", "ap", call(t, "Write", map[string]any{"path": home + "/.kube/config", "content": "x"}))
		}
		if o.Allowed || strings.Contains(o.Result.Output, home) || !strings.Contains(o.Result.Output, "~/.kube") {
			t.Fatalf("%s: refusal shows %q, want ~/.kube and no home path", c.name, o.Result.Output)
		}
	}
	if rec := lastRecord(t, audit); strings.Contains(rec.Reason, home) || !strings.Contains(rec.Reason, "~/.kube/config") {
		t.Fatalf("audit reason %q, want ~/.kube/config and no home path", rec.Reason)
	}

	// The card of a protected write: the line before the command.
	g.Evaluate(context.Background(), "s", "ap", bashCall(t, "echo x > ~/.zshrc"))
	if asker.count() != 1 {
		t.Fatalf("asked %d cards, want 1", asker.count())
	}
	line, _, _ := strings.Cut(asker.asked[0].Summary, "] ")
	if strings.Contains(line, home) || !strings.Contains(line, "~/.zshrc") {
		t.Fatalf("card line %q, want ~/.zshrc and no home path", line)
	}

	// A path outside home is shown as it is.
	o := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat "+root+"/x/.ssh/id_rsa"))
	if o.Allowed || !strings.Contains(o.Result.Output, root+"/x/.ssh/id_rsa") {
		t.Fatalf("outside home: %+v", o)
	}
}
