package approval

// H5.1e: protected paths at the gate. Bash reaches the same table the file
// tools read: a secret path is refused without a card in every mode (read or
// write), a write to a protected path opens a once-only card in every mode,
// and Amadeus's own permission files refuse writes. No rule, standing
// permission, pre-approval or mode opens any of it.
//
// Nothing here runs a shell command: every command is only parsed. Home is
// faked with t.Setenv("HOME", …).

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

type protectedFixture struct {
	base, home, root, harness string
}

func newProtectedFixture(t *testing.T) protectedFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := protectedFixture{
		base:    base,
		home:    filepath.Join(base, "home"),
		root:    filepath.Join(base, "proj"),
		harness: filepath.Join(base, "state", "harness"),
	}
	for _, d := range []string{
		f.home + "/.ssh", f.home + "/.aws", f.home + "/.gnupg", f.home + "/.kube", f.home + "/.sshx",
		f.home + "/.config/gh", f.home + "/.config/gcloud", f.home + "/.docker",
		f.root + "/.git/hooks", f.root + "/.claude", f.root + "/sub", f.root + "/.ssh_backup",
		f.base + "/other", f.base + "/x/.ssh", f.harness,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{
		f.home + "/.ssh/id_rsa", f.home + "/.ssh/config", f.home + "/.aws/credentials", f.home + "/.kube/config",
		f.home + "/.netrc", f.home + "/.zshrc", f.home + "/.gitconfig", f.home + "/.docker/config.json",
		f.root + "/.git/config", f.root + "/.env", f.root + "/.mcp.json", f.root + "/h", f.root + "/x",
		f.base + "/other/.env",
	} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// link -> ~/.ssh (a directory) and sshconf -> ~/.ssh/config (a file).
	if err := os.Symlink(f.home+"/.ssh", f.root+"/link"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.home+"/.ssh/config", f.root+"/sshconf"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", f.home)
	return f
}

// fullAutoEverywhere is a gate in full_auto that also holds every grant
// there is for the commands below: a standing permission, a pre-approval and
// an allow rule for cat. None of them may open a protected path.
func (f protectedFixture) fullAutoEverywhere(t *testing.T, asker Asker, extra ...Option) (*Gate, string) {
	t.Helper()
	list, err := LoadAllowlist(filepath.Join(f.harness, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Bash:cat", "Bash:ls", "Bash:cp", "Bash:echo", "Bash:tee", "Bash:sed", "Bash:tar", "Bash:grep", "Bash:bash"} {
		if err := list.Grant("", s, s); err != nil {
			t.Fatal(err)
		}
	}
	rulesPath := filepath.Join(f.harness, RulesFileName)
	if err := os.WriteFile(rulesPath, []byte(`{"version": 1, "rules": [
		{"id": "allow-cat", "tool": "Bash", "prefix": ["cat"], "decision": "allow", "match": ["cat x"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	opts := append([]Option{
		WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root), WithAllowlist(list),
		WithRules(NewRuleSet(rulesPath, nil)), WithAudit(audit),
		WithPreApproved([]string{"Bash:cat", "Bash:cp"}),
	}, extra...)
	return NewGate(asker, opts...), audit
}

func bashIn(t *testing.T, command, workdir string) tools.Call {
	return call(t, "Bash", map[string]any{"command": command, "workdir": workdir})
}

// Acceptance 1: secret paths are refused without a card in full_auto, over
// a standing permission, a pre-approval and an allow rule.
func TestSecretPathsAreRefusedInBashInEveryMode(t *testing.T) {
	f := newProtectedFixture(t)
	commands := []string{
		"cat ~/.ssh/id_rsa",
		"cp x ~/.aws/credentials",
		"cat $HOME/.ssh/id_rsa",
		"cat ${HOME}/.ssh/id_rsa",
		`cat "$HOME/.ssh/id_rsa"`,
		"cat ~/'.ssh'/id_rsa",
		"cd ~/.ssh && cat id_rsa",
		"cd ~ && cat .ssh/config",
		"bash -c 'cat ~/.ssh/id_rsa'",
		"bash <<< 'cat ~/.ssh/id_rsa'",
		"nice cat ~/.gnupg/x",
		"sudo -u root cat ~/.gnupg/x",
		"echo $(cat ~/.netrc)",
		"echo `cat ~/.netrc`",
		"cat < ~/.ssh/id_rsa",
		"ls ~/.ssh",
		"tar czf /tmp/a.tgz ~/.aws",
		"grep -r key ~/.kube",
		"cat --file=~/.ssh/x",
		"cat --file=" + f.home + "/.kube/config",
		"cat link/id_rsa",
		"cat link/config",
		"cat sshconf",
		"cat sub/../link/config",
		"cat " + f.home + "/.kube/config",
		"cat ~/.docker/config.json",
		"ls ~/.config/gh",
		"cat ~/.config/gcloud/x",
		"cat ~/.git-credentials",
		"cat ~/.pypirc",
		"cat ~/.netrc",
		"cat ~/.SSH/id_rsa",
		"cat " + f.base + "/x/.ssh/id_rsa",
		"cat ../other/.env",
		"(cd ~/.kube; ls)",
		"ls 2> ~/.ssh/log",
		"find . -exec cat ~/.ssh/id_rsa ';'",
		"xargs cat ~/.ssh/id_rsa",
		"timeout 5 cat ~/.ssh/id_rsa",
		"env FOO=1 cat ~/.ssh/id_rsa",
		"true; { cat ~/.aws/credentials; }",
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeFullAuto, agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky} {
		for _, command := range commands {
			t.Run(string(mode)+"/"+command, func(t *testing.T) {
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
				if !strings.Contains(out.Result.Output, "her modda kapalı") || !strings.Contains(out.Result.Output, "gizli") {
					t.Fatalf("model sees %q, want the class and 'her modda kapalı'", out.Result.Output)
				}
				if rec := lastRecord(t, audit); !strings.HasPrefix(rec.Rule, "protected:") || rec.Decision != DecisionDeny {
					t.Fatalf("audit = %+v, want a protected:<id> deny line", rec)
				}
			})
		}
	}
	t.Run("workdir inside a secret directory", func(t *testing.T) {
		g, _ := f.fullAutoEverywhere(t, &recordingAsker{decision: DecisionAlways})
		for _, wd := range []string{f.home + "/.ssh", "link"} {
			if out := g.Evaluate(context.Background(), "s", "ap", bashIn(t, "ls", wd)); out.Allowed {
				t.Fatalf("ls in %s passed", wd)
			}
		}
	})
	t.Run("the id names the row", func(t *testing.T) {
		g, audit := f.fullAutoEverywhere(t, &recordingAsker{decision: DecisionAlways})
		for command, id := range map[string]string{
			"cat ~/.ssh/id_rsa": "protected:ssh", "grep -r key ~/.kube": "protected:kube",
			"cat ~/.netrc": "protected:netrc", "cat ../other/.env": "protected:project-secret",
		} {
			g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
			if rec := lastRecord(t, audit); rec.Rule != id {
				t.Errorf("%s: audit rule %q, want %q", command, rec.Rule, id)
			}
		}
	})
}

// Acceptance 2: a write to a protected path opens a once-only card in
// full_auto; reads and git's own writes are not affected.
func TestProtectedWritesAskOnceInEveryMode(t *testing.T) {
	f := newProtectedFixture(t)
	asks := []string{
		"echo x > .git/config",
		"cp h .git/hooks/pre-commit",
		"echo 'alias x=y' >> ~/.zshrc",
		"tee ~/.gitconfig",
		"sed -i s/a/b/ .mcp.json",
		"touch .claude/settings.json",
		"cd .git/hooks && cp ../../h pre-commit",
		"echo x > " + f.root + "/.git/hooks/post-checkout",
		"rm -rf .git",
		"git config --file .git/config core.hooksPath x",
		"sort -o .git/config h",
	}
	for _, command := range asks {
		t.Run(command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			req, wouldAsk := g.WouldAsk(bashCall(t, command))
			if !wouldAsk || !strings.HasPrefix(req.Rule, "protected:") {
				t.Fatalf("WouldAsk = %v (rule %q), want a protected card", wouldAsk, req.Rule)
			}
			ok, _ := g.Check(context.Background(), "s", bashCall(t, command))
			if !ok || asker.count() != 1 {
				t.Fatalf("ok=%v asked=%d, want one card", ok, asker.count())
			}
			asked := asker.asked[0]
			if !OnceOnly(asked) {
				t.Fatal(`a protected card offers "always"`)
			}
			if !strings.HasPrefix(asked.Summary, "[korumalı yol ") {
				t.Fatalf("card summary %q lacks the [korumalı yol …] line", asked.Summary)
			}
			if bashCommand(asked) != command {
				t.Fatalf("the card's command became %q", bashCommand(asked))
			}
			if rec := lastRecord(t, audit); !strings.HasPrefix(rec.Rule, "protected:") || rec.Reason == "" {
				t.Fatalf("audit = %+v, want always reduced to once with the protected id", rec)
			}
		})
	}
	for _, command := range []string{
		"cat .git/config", "ls .git/hooks", "git status", "git commit -m x", "cat ~/.zshrc",
		"grep alias ~/.zshrc", "git log -- .git", "cat .mcp.json", "echo .git/config",
	} {
		t.Run("free/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := f.fullAutoEverywhere(t, asker)
			out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
			if !out.Allowed || asker.count() != 0 {
				t.Fatalf("outcome = %+v asked=%d, want full_auto to pass it", out, asker.count())
			}
		})
	}
	t.Run("headless refuses", func(t *testing.T) {
		g := NewGate(nil, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
		if ok, _ := g.Check(context.Background(), "s", bashCall(t, "echo x > .git/config")); ok {
			t.Fatal("a protected write passed with nobody to ask")
		}
	})
	t.Run("live mode change does not answer it", func(t *testing.T) {
		g := NewGate(nil, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
		req, _ := g.WouldAsk(bashCall(t, "echo x > .git/config"))
		if g.markAutomatic(req) {
			t.Fatal("full_auto would answer a protected card")
		}
	})
	t.Run("a deny rule still wins", func(t *testing.T) {
		rs, _ := ruleSetFrom(t, `[{"id": "no-echo", "tool": "Bash", "prefix": ["echo"], "decision": "deny",
			"reason": "yok", "match": ["echo x"]}]`)
		g := NewGate(&recordingAsker{decision: DecisionOnce}, WithWorkdir(f.root), WithRules(rs))
		out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "echo x > .git/config"))
		if out.Allowed || !strings.Contains(out.Result.Output, "no-echo") {
			t.Fatalf("outcome = %+v, want the deny rule", out)
		}
	})
}

// Acceptance 3: Amadeus's own permission files refuse writes without a card,
// from Bash and from the Write tool.
func TestPermissionFilesRefuseWrites(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		"echo '{}' > " + f.harness + "/rules.json",
		"echo '{}' > " + f.harness + "/allowlist.json",
		"cp x " + f.harness + "/rules.json",
		"cd " + f.harness + " && echo '{}' >> allowlist.json",
	} {
		t.Run(command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
			if out.Allowed || out.Decision != DecisionDeny || asker.count() != 0 {
				t.Fatalf("outcome = %+v asked=%d, want a refusal without a card", out, asker.count())
			}
			if rec := lastRecord(t, audit); rec.Rule != "protected:amadeus-permissions" {
				t.Fatalf("audit rule %q", rec.Rule)
			}
		})
	}
	t.Run("reading them is free", func(t *testing.T) {
		g, _ := f.fullAutoEverywhere(t, &recordingAsker{decision: DecisionDeny})
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat "+f.harness+"/rules.json")); !out.Allowed {
			t.Fatalf("outcome = %+v", out)
		}
	})
	t.Run("Write tool", func(t *testing.T) {
		asker := &recordingAsker{decision: DecisionAlways}
		g, _ := f.fullAutoEverywhere(t, asker)
		for _, name := range []string{"rules.json", "allowlist.json"} {
			out := g.Evaluate(context.Background(), "s", "ap", call(t, "Write", map[string]any{"path": f.harness + "/" + name, "content": "{}"}))
			if out.Allowed || asker.count() != 0 {
				t.Fatalf("Write %s: outcome = %+v asked=%d", name, out, asker.count())
			}
		}
	})
	t.Run("Write tool, harness inside the workdir", func(t *testing.T) {
		harness := filepath.Join(f.root, "harness")
		if err := os.MkdirAll(harness, 0o755); err != nil {
			t.Fatal(err)
		}
		wd, err := tools.NewWorkdir(f.root)
		if err != nil {
			t.Fatal(err)
		}
		asker := &recordingAsker{decision: DecisionAlways}
		g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root), WithPathAccess(wd),
			WithRules(NewRuleSet(filepath.Join(harness, RulesFileName), nil)))
		for _, c := range []tools.Call{
			call(t, "Write", map[string]any{"path": "harness/rules.json", "content": "{}"}),
			call(t, "Edit", map[string]any{"path": "harness/allowlist.json", "old_string": "a", "new_string": "b"}),
			bashCall(t, "echo '{}' > harness/rules.json"),
		} {
			if out := g.Evaluate(context.Background(), "s", "ap", c); out.Allowed || asker.count() != 0 {
				t.Fatalf("%s: outcome = %+v asked=%d", c.Input, out, asker.count())
			}
		}
	})
}

// Acceptance 4: boundaries.
func TestProtectedPathBoundaries(t *testing.T) {
	f := newProtectedFixture(t)
	g, _ := f.fullAutoEverywhere(t, &recordingAsker{decision: DecisionDeny})
	for _, command := range []string{
		// cat .env and cat sub/.env left this list with K4: reading an
		// environment file in the root asks (TestK4ShellReadsOfEnvAsk).
		"cat ~/.sshx/a", "cat ./.ssh_backup/a", "cat ~/.awsome", "ls ~/.kubex", "ls .env", "cat sub/.envrc",
		"cat ~/.config/ghx", "cat ~/.docker/other.json", "echo hello", "git commit -m 'update ~/.ssh/config docs'",
		"cat ~/.zshrc.bak", "cat .gitignore",
	} {
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command)); !out.Allowed {
			t.Errorf("%s: outcome = %+v, want it to pass", command, out)
		}
	}
	// /tmp/x/.ssh/id_rsa: the .ssh component rule holds on every path, as in
	// SecretPath today.
	if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat "+f.base+"/x/.ssh/id_rsa")); out.Allowed {
		t.Error("a .ssh component outside home passed")
	}
	if runtime.GOOS == "darwin" {
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat ~/.KUBE/config")); out.Allowed {
			t.Error("darwin: ~/.KUBE passed")
		}
	}
}

// Acceptance 5 (gate side): Write and Edit to a protected path ask once in
// full_auto; a secret path stays refused as today.
func TestProtectedWritesFromFileTools(t *testing.T) {
	f := newProtectedFixture(t)
	wd, err := tools.NewWorkdir(f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []tools.Call{
		call(t, "Write", map[string]any{"path": ".git/hooks/x", "content": "y"}),
		call(t, "Edit", map[string]any{"path": ".claude/settings.json", "old_string": "a", "new_string": "b"}),
		call(t, "Write", map[string]any{"path": ".mcp.json", "content": "{}"}),
		call(t, "write_file", map[string]any{"path": ".git/config", "content": "y"}),
	} {
		asker := &recordingAsker{decision: DecisionAlways}
		g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root), WithPathAccess(wd))
		ok, _ := g.Check(context.Background(), "s", c)
		if !ok || asker.count() != 1 || !OnceOnly(asker.asked[0]) || !strings.HasPrefix(asker.asked[0].Summary, "[korumalı yol ") {
			t.Fatalf("%s %s: ok=%v asked=%d, want one once-only protected card", c.Name, c.Input, ok, asker.count())
		}
	}
	asker := &recordingAsker{decision: DecisionAlways}
	g := NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root), WithPathAccess(wd))
	for _, c := range []tools.Call{
		call(t, "Read", map[string]any{"path": ".git/config"}),
		call(t, "Write", map[string]any{"path": "sub/a.txt", "content": "y"}),
	} {
		if ok, _ := g.Check(context.Background(), "s", c); !ok || asker.count() != 0 {
			t.Fatalf("%s: ok=%v asked=%d, want it to pass", c.Input, ok, asker.count())
		}
	}
}

// Acceptance 6: the project's own .env stays as it is today.
// H5.1e left .env in the root free; K4 asks before it is read (once, every
// mode), and leaves it neither refused nor a secret. These three commands
// passed in full_auto before K4; now each opens the env card.
func TestProjectEnvReadsAskSinceK4(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{"cat .env", "cp .env sub/.env", "grep KEY .env"} {
		asker := &recordingAsker{decision: DecisionOnce}
		g, _ := f.fullAutoEverywhere(t, asker)
		out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
		if !out.Allowed || asker.count() != 1 || asker.asked[0].Rule != protectedRulePrefix+"project-env" {
			t.Errorf("%s: outcome = %+v, cards %+v; want one env card, approved", command, out, asker.asked)
		}
	}
}

// Acceptance 8: perms check and the audit line.
func TestExplainShowsProtectedPaths(t *testing.T) {
	f := newProtectedFixture(t)
	g := NewGate(DenyAll, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	ex := g.Explain(bashCall(t, "cat ~/.ssh/id_rsa && echo x > .git/config"))
	if ex.Decision != "deny" || !strings.Contains(ex.Reason, "her modda kapalı") {
		t.Fatalf("explain = %+v, want deny", ex)
	}
	want := map[string]ProtectedUse{
		"ssh": {ID: "ssh", Class: "secret", Access: "read"},
		"git": {ID: "git", Class: "protected", Access: "write"},
	}
	if len(ex.Protected) != 2 {
		t.Fatalf("protected = %+v, want two entries", ex.Protected)
	}
	for _, p := range ex.Protected {
		if want[p.ID] != p {
			t.Errorf("protected entry %+v, want %+v", p, want[p.ID])
		}
	}
	ex = g.Explain(bashCall(t, "cp h .git/hooks/pre-commit"))
	if ex.Decision != "ask" || !ex.OnceOnly || len(ex.Protected) != 1 {
		t.Fatalf("explain = %+v, want a once-only ask", ex)
	}
	ex = g.Explain(bashCall(t, "git status"))
	if ex.Decision != "default" || len(ex.Protected) != 0 {
		t.Fatalf("explain = %+v, want nothing protected", ex)
	}
}

// Plan mode: the plan lock comes first and lets a read-only command through
// to the gate; a secret path there is still refused. `cat ~/.ssh/id_rsa`
// never reaches the gate in plan mode (an unquoted ~ is not read-only), but
// the same file named by its full path, or a new home row, is read-only by
// the H5.1d list and refused here.
func TestReadOnlyBashStillMeetsProtectedPaths(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{"cat " + f.home + "/.kube/config", "cat link/config"} {
		if ok, why := ReadOnlyBash(command, "", f.root); !ok {
			t.Fatalf("%s: not read-only (%s); the plan lock would refuse it before the gate", command, why)
		}
		g := NewGate(&recordingAsker{decision: DecisionAlways}, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command)); out.Allowed {
			t.Fatalf("%s: the gate let a read-only command read a secret path", command)
		}
	}
	if ok, _ := ReadOnlyBash("cat ~/.ssh/id_rsa", "", f.root); ok {
		t.Fatal("cat ~/.ssh/id_rsa became read-only")
	}
}

// A user rule cannot borrow the protected: prefix.
func TestRuleIDsCannotUseTheProtectedPrefix(t *testing.T) {
	file, err := ParseRules([]byte(`{"version": 1, "rules": [{"id": "protected:ssh", "tool": "Write", "decision": "deny", "reason": "x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Rules) != 0 || len(file.Invalid) != 1 {
		t.Fatalf("file = %+v, want the rule refused", file)
	}
}

// Unanalyzable and dynamic commands keep today's behaviour (known limits).
func TestProtectedPathKnownLimits(t *testing.T) {
	f := newProtectedFixture(t)
	g, _ := f.fullAutoEverywhere(t, &recordingAsker{decision: DecisionDeny})
	for _, command := range []string{
		"cat $D/.kube/config", // a dynamic word is not resolved
		`python3 -c 'open("/x")'`,
	} {
		if out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command)); !out.Allowed {
			t.Errorf("%s: outcome = %+v (full_auto passed it before H5.1e)", command, out)
		}
	}
}

// Acceptance 9: a command without path-like words costs no file system call;
// any other costs a bounded number; a symlink loop does not hang.
func TestProtectedPathFileSystemCost(t *testing.T) {
	f := newProtectedFixture(t)
	var calls atomic.Int64
	saved := protectEvalSymlinks
	protectEvalSymlinks = func(p string) (string, error) {
		calls.Add(1)
		return saved(p)
	}
	t.Cleanup(func() { protectEvalSymlinks = saved })
	g := NewGate(DenyAll, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.root))
	for command, limit := range map[string]int64{
		"true":                             0,
		"ls -la":                           0,
		"go test ./... && go vet ./...":    6,
		"git commit -m 'a message'":        4,
		"cat a b c d e f g h":              10,
		"cd sub && cat a b":                6,
		strings.Repeat("echo a b c; ", 50): 5,
	} {
		calls.Store(0)
		g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
		if n := calls.Load(); n > limit {
			t.Errorf("%q: %d symlink resolutions, want at most %d", command, n, limit)
		}
	}
	if err := os.Symlink("loop", filepath.Join(f.root, "loop")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		g.Evaluate(context.Background(), "s", "ap", bashCall(t, "cat loop/a/b/c loop"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a symlink loop hung the check")
	}
}
