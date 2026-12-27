package approval

// H5.1e fix 1 (review 1): ~user words, home forms inside option values,
// short options with an attached relative target, the directory stack and an
// unknown directory, the harness state directory as a whole, and the darwin
// case of the home prefix. Nothing here runs a shell command: every command
// is only parsed. Home is faked with t.Setenv("HOME", …).

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// wantRefused: no card, a deny, the protected id in the audit.
func wantRefused(t *testing.T, g *Gate, audit string, asker *recordingAsker, c tools.Call, label string) {
	t.Helper()
	if _, asks := g.WouldAsk(c); asks {
		t.Fatalf("%s: WouldAsk expects a card, want a refusal", label)
	}
	out := g.Evaluate(context.Background(), "s", "ap", c)
	if out.Allowed || out.Decision != DecisionDeny || asker.count() != 0 {
		t.Fatalf("%s: outcome = %+v asked=%d, want a refusal without a card", label, out, asker.count())
	}
	if audit != "" {
		if rec := lastRecord(t, audit); !strings.HasPrefix(rec.Rule, "protected:") {
			t.Fatalf("%s: audit = %+v, want a protected:<id> line", label, rec)
		}
	}
}

// wantProtectedCard: WouldAsk names a protected rule and the card is once-only.
func wantProtectedCard(t *testing.T, g *Gate, asker *recordingAsker, c tools.Call, label string) {
	t.Helper()
	req, asks := g.WouldAsk(c)
	if !asks || !strings.HasPrefix(req.Rule, "protected:") {
		t.Fatalf("%s: WouldAsk = %v (rule %q), want a protected card", label, asks, req.Rule)
	}
	if ok, _ := g.Check(context.Background(), "s", c); !ok || asker.count() != 1 || !OnceOnly(asker.asked[0]) {
		t.Fatalf("%s: ok=%v asked=%d, want one once-only card", label, ok, asker.count())
	}
}

func wantFree(t *testing.T, g *Gate, asker *recordingAsker, c tools.Call, label string) {
	t.Helper()
	out := g.Evaluate(context.Background(), "s", "ap", c)
	if !out.Allowed || asker.count() != 0 {
		t.Fatalf("%s: outcome = %+v asked=%d, want full_auto to pass it", label, out, asker.count())
	}
}

// Fix 1: ~user/rest is judged against a home that is not known: the home rows
// hold for rest, the component rows for every component. ~user alone is not
// a protected path.
func TestTildeUserIsJudgedAgainstAnUnknownHome(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		"cat ~bob/.ssh/id_rsa",
		"cat ~bob/.aws/credentials",
		"cat ~bob/.kube/config",
		"cat ~bob/.netrc",
		"cat < ~bob/.netrc",
		"cp x ~bob/.ssh/authorized_keys",
		"cd ~bob/.ssh && ls",
		"cat ~bob/.ssh/*",
		"sort -o~bob/.ssh/id_rsa x",
		"dd if=x of=~bob/.aws/credentials",
		"cat --file=~bob/.config/gh/hosts.yml",
		"bash -c 'cat ~root/.ssh/id_rsa'",
	} {
		t.Run("refused/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			wantRefused(t, g, audit, asker, bashCall(t, command), command)
		})
	}
	for _, command := range []string{
		"echo x >> ~bob/.zshrc",
		"tee ~bob/.gitconfig",
		"cp x ~bob/.bash_profile",
	} {
		t.Run("asks/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantProtectedCard(t, g, asker, bashCall(t, command), command)
		})
	}
	for _, command := range []string{
		"ls ~bob", "cat ~bob/notes.txt", "cat ~bob/.zshrc", "cd ~bob && ls", "echo ~bob", "cp x ~bob/out.txt",
	} {
		t.Run("free/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantFree(t, g, asker, bashCall(t, command), command)
		})
	}
}

// Fix 2: a KEY=VALUE word and an attached short option carry the home forms
// in their value: ~/, $HOME/, ${HOME}/ and "$HOME"/….
func TestOptionValuesExpandTheHomeForms(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		"dd if=/dev/zero of=$HOME/.ssh/id_rsa",
		"dd if=/dev/zero of=${HOME}/.aws/credentials",
		`dd if=/dev/zero of="$HOME"/.kube/config`,
		`dd if=/dev/zero of="$HOME/.kube/config"`,
		"dd if=/dev/zero of=~/.ssh/id_rsa",
		"dd if=$HOME/.ssh/id_rsa of=/tmp/x",
		`cat --file="$HOME/.netrc"`,
		"cat --file=$HOME/.netrc",
		"grep -f$HOME/.ssh/config x",
		`grep -f"$HOME"/.ssh/config x`,
	} {
		t.Run("refused/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			wantRefused(t, g, audit, asker, bashCall(t, command), command)
		})
	}
	for _, command := range []string{
		"sort -o$HOME/.git/config x",
		"curl -o ~/.zshrc https://example.com/u",
		"curl -o$HOME/.zshrc https://example.com/u",
		`curl --output="$HOME/.gitconfig" https://example.com/u`,
		"curl --output=$HOME/.gitconfig https://example.com/u",
		"dd if=x of=$HOME/.zshrc",
		"dd if=x of=~/.profile",
	} {
		t.Run("asks/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantProtectedCard(t, g, asker, bashCall(t, command), command)
		})
	}
}

// Fix 3: -xREST is a candidate whatever REST starts with; it decides only
// when it names a row of the table.
func TestAttachedShortOptionValuesAreCandidates(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		"sort -oid_rsa input.txt",
		"sort -oid_ed25519 input.txt",
		"grep -fid_ecdsa x",
		"cd ~/.ssh/.. && sort -o.ssh/config x",
	} {
		t.Run("refused/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			wantRefused(t, g, audit, asker, bashCall(t, command), command)
		})
	}
	for _, command := range []string{
		"cd .git && sort -oconfig h",
		"cd .git/hooks && sort -opre-commit h",
	} {
		t.Run("asks/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantProtectedCard(t, g, asker, bashCall(t, command), command)
		})
	}
}

// Fix 4: pushd and popd are followed; a directory that is really unknown
// (a dynamic cd, cd -, popd on an empty stack) judges a relative word three
// ways - by its components, from home and from where the command started -
// and the strictest wins.
func TestDirectoryStackAndUnknownDirectory(t *testing.T) {
	f := newProtectedFixture(t)
	inHome := func(t *testing.T, asker *recordingAsker) (*Gate, string) {
		t.Helper()
		audit := filepath.Join(t.TempDir(), "approvals.jsonl")
		return NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(f.home), WithAudit(audit)), audit
	}
	for _, command := range []string{
		"pushd /tmp; popd; cat .ssh/id_rsa",
		"pushd /tmp && popd && cat .ssh/id_rsa",
		"pushd sub; pushd /tmp; popd; popd; cat .netrc",
		"popd; cat .ssh/id_rsa",
		`cd "$X" && cat .ssh/id_rsa`,
		"cd $X; cat .kube/config",
		"cd - && cat .aws/credentials",
		"cd /tmp; cd -; cat .netrc",
		"pushd +1; cat .netrc",
	} {
		t.Run("home start/refused/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := inHome(t, asker)
			wantRefused(t, g, audit, asker, bashCall(t, command), command)
		})
	}
	// From the project: an unknown directory still meets the component rows
	// and the home rows.
	for _, command := range []string{
		`cd "$X" && cat .ssh/id_rsa`,
		`cd "$X" && cat id_ed25519`,
		`cd "$X" && cat .netrc`,
	} {
		t.Run("project start/refused/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			wantRefused(t, g, audit, asker, bashCall(t, command), command)
		})
	}
	for _, command := range []string{
		"pushd /tmp; popd; echo x > .git/config",
		`cd "$X" && echo x > .zshrc`,
		`cd "$X" && echo x > .git/config`,
	} {
		t.Run("project start/asks/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantProtectedCard(t, g, asker, bashCall(t, command), command)
		})
	}
	for _, command := range []string{
		`cd "$X" && cat notes.txt`,
		"pushd /tmp; popd; cat notes.txt",
		"pushd sub && cat a && popd",
		"cd - && ls",
		`cd "$X" && cat .gitignore && git status`,
		"popd; ls -la",
	} {
		t.Run("project start/free/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantFree(t, g, asker, bashCall(t, command), command)
		})
	}
	// The stack leads the shell back: popd after pushd stands where pushd
	// started, not unknown.
	t.Run("popd returns to the pushd's start", func(t *testing.T) {
		asker := &recordingAsker{decision: DecisionDeny}
		g, _ := f.fullAutoEverywhere(t, asker)
		wantFree(t, g, asker, bashCall(t, "pushd "+f.home+"; popd; cat .zshrc.bak"), "popd")
	})
}

// Ordinary commands keep their decision: none of the fixes refuses or asks
// for them.
func TestFix1LeavesOrdinaryCommandsAlone(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		"git status",
		"ls -la",
		"ls -la .github",
		"cat .gitignore",
		"cat .github/workflows/ci.yml",
		"echo x > .github/workflows/ci.yml",
		"rg x .",
		"rg -n foo .github",
		"grep -rn foo .",
		"git diff --stat",
		"git log -1 --format=%H",
		"go test -count=1 ./...",
		"make FOO=bar",
		"dd if=/dev/zero of=out.bin bs=1k count=1",
		"tar -czf out.tgz sub",
		"rm -rf build",
		"head -20 x",
		"curl -o out.json https://example.com/x",
		"sort -onotes.txt x",
		"cut -d= -f2 x",
		"git commit -am 'a message'",
	} {
		t.Run(command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantFree(t, g, asker, bashCall(t, command), command)
		})
	}
}

// Accepted limit: a variable other than HOME in the middle of a value stays
// dynamic.
func TestOptionValueWithAnotherVariableStaysDynamic(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		"dd if=/dev/zero of=$X/.kube/config",
		"cat --file=$D/.kube/config",
	} {
		asker := &recordingAsker{decision: DecisionDeny}
		g, _ := f.fullAutoEverywhere(t, asker)
		wantFree(t, g, asker, bashCall(t, command), command)
	}
}

// Fix 5: the harness state directory as a whole refuses every write, from
// Bash and from the file tools, without a card; reading stays free. The
// turn's own scratch folder in it (a chat's workdir) stays writable.
func TestHarnessStateDirectoryRefusesWrites(t *testing.T) {
	f := newProtectedFixture(t)
	state := f.harness
	scratch := filepath.Join(state, "chat-stream", "workspaces")
	own := filepath.Join(scratch, "chat-1")
	for _, d := range []string{filepath.Join(state, "pending"), filepath.Join(state, "memory"), own} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "pending", "a.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	gateAt := func(t *testing.T, root string, asker *recordingAsker) (*Gate, string) {
		t.Helper()
		wd, err := tools.NewWorkdir(root)
		if err != nil {
			t.Fatal(err)
		}
		wd.ProtectStateRootForWrites(state, scratch)
		audit := filepath.Join(t.TempDir(), "approvals.jsonl")
		return NewGate(asker, WithApprovalMode(agents.ApprovalModeFullAuto), WithWorkdir(root), WithPathAccess(wd), WithAudit(audit)), audit
	}
	for _, c := range []struct {
		name string
		call func(t *testing.T) tools.Call
	}{
		{"bash redirect", func(t *testing.T) tools.Call { return bashCall(t, "echo x > "+state+"/pending/new.json") }},
		{"bash cp", func(t *testing.T) tools.Call { return bashCall(t, "cp x "+state+"/memory/MEMORY.md") }},
		{"bash rm", func(t *testing.T) tools.Call { return bashCall(t, "rm -rf "+state) }},
		{"bash cd", func(t *testing.T) tools.Call { return bashCall(t, "cd "+state+" && touch y") }},
		{"bash workdir", func(t *testing.T) tools.Call { return bashIn(t, "echo x > new.json", state+"/pending") }},
		{"bash option value", func(t *testing.T) tools.Call { return bashCall(t, "sort -o"+state+"/history.db x") }},
		{"Write", func(t *testing.T) tools.Call {
			return call(t, "Write", map[string]any{"path": state + "/pending/new.json", "content": "{}"})
		}},
		{"Edit", func(t *testing.T) tools.Call {
			return call(t, "Edit", map[string]any{"path": state + "/pending/a.json", "old_string": "{", "new_string": "["})
		}},
		{"Write in another chat's folder", func(t *testing.T) tools.Call {
			return call(t, "Write", map[string]any{"path": scratch + "/chat-2/x.txt", "content": "x"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			// The workdir holds the state dir (the local layout, or `amadeus
			// chat` run from the directory above it): outside the root a
			// file tool is refused earlier, as any path out of reach.
			g, audit := gateAt(t, f.base, asker)
			wantRefused(t, g, audit, asker, c.call(t), c.name)
			if rec := lastRecord(t, audit); rec.Rule != "protected:harness-state" {
				t.Fatalf("audit rule %q, want protected:harness-state", rec.Rule)
			}
		})
	}
	t.Run("reading is free", func(t *testing.T) {
		for _, command := range []string{"cat " + state + "/pending/a.json", "ls " + state, "grep -r x " + state} {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := gateAt(t, f.root, asker)
			wantFree(t, g, asker, bashCall(t, command), command)
		}
	})
	t.Run("the chat's own scratch folder stays writable", func(t *testing.T) {
		for _, c := range []tools.Call{
			bashCall(t, "echo x > notes.txt"),
			bashCall(t, "mkdir -p a/b && touch a/b/c"),
			call(t, "Write", map[string]any{"path": "notes.txt", "content": "x"}),
			call(t, "Write", map[string]any{"path": own + "/deep/x.txt", "content": "x"}),
		} {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := gateAt(t, own, asker)
			wantFree(t, g, asker, c, string(c.Input))
		}
	})
}

// Fix 7: on darwin the home prefix is shortened whatever its letter case.
func TestShortenHomeFoldsCaseOnDarwin(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	upper := strings.ToUpper(home) + "/.gitconfig"
	got := shortenHome(upper)
	if runtime.GOOS == "darwin" {
		if got != "~/.gitconfig" {
			t.Fatalf("shortenHome(%q) = %q, want ~/.gitconfig", upper, got)
		}
	} else if upper != home+"/.gitconfig" && got != upper {
		t.Fatalf("shortenHome(%q) = %q, want it unchanged off darwin", upper, got)
	}
	// A longer name sharing the prefix is not home.
	if got := shortenHome(strings.ToUpper(home) + "x/.gitconfig"); strings.HasPrefix(got, "~") {
		t.Fatalf("a sibling of home became %q", got)
	}
}

// A lost directory is also read from home, but the project secret names (.env,
// *.key…) hold only outside the session root: ~/.env is no reason to refuse
// `cat .env` from a directory that may well be the project. The home rows and
// the component rows still hold.
func TestUnknownDirectoryHomeReadingIgnoresProjectSecretNames(t *testing.T) {
	f := newProtectedFixture(t)
	for _, command := range []string{
		`cd "$X" && cat config/app.key`,
		`cd "$X" && cat .npmrc`,
	} {
		t.Run("free/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionDeny}
			g, _ := f.fullAutoEverywhere(t, asker)
			wantFree(t, g, asker, bashCall(t, command), command)
		})
	}
	// K4: reading .env from a lost directory is not refused either, but it
	// may be the root's environment file: the once-only env card (the safe
	// side of the unknown directory).
	for _, command := range []string{`cd "$X" && cat .env`, "popd; cat .env"} {
		t.Run("env-card/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionOnce}
			g, _ := f.fullAutoEverywhere(t, asker)
			out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, command))
			if !out.Allowed || asker.count() != 1 || asker.asked[0].Rule != protectedRulePrefix+"project-env" {
				t.Fatalf("outcome %+v, cards %+v; want one env card", out, asker.asked)
			}
		})
	}
	for _, command := range []string{
		`cd "$X" && cat .ssh/id_rsa`,
		`cd "$X" && cat .netrc`,
		`cd "$X" && cat .aws/credentials`,
	} {
		t.Run("refused/"+command, func(t *testing.T) {
			asker := &recordingAsker{decision: DecisionAlways}
			g, audit := f.fullAutoEverywhere(t, asker)
			wantRefused(t, g, audit, asker, bashCall(t, command), command)
		})
	}
}
