package approval

// H5.1c review 1: the findings, each pinned with the review's own input.
// Nothing here is ever run; the commands are only classified.

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
)

// Finding 1: an ask rule's card is once-only, so an "always" or "session"
// answer must not leave a folder grant behind: the call gets a grant for
// itself (GrantCallRoot), never a standing one (GrantRoot).
func TestAskRuleNeverLeavesAPathGrant(t *testing.T) {
	for _, decision := range []Decision{DecisionAlways, DecisionSession} {
		t.Run(string(decision), func(t *testing.T) {
			f := newAccessFixture(t)
			rs, _ := ruleSetFrom(t, `[{"id": "ask-write", "tool": "Write", "decision": "ask", "reason": "incele"}]`)
			list, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
			if err != nil {
				t.Fatal(err)
			}
			store := &PathSessions{}
			asker := &recordingAsker{decision: decision}
			g := f.gate(asker, WithRules(rs), WithAllowlist(list), WithAgentID("coder"), WithPathSession(store, "coder/s/work"))
			c := call(t, "Write", map[string]any{"path": f.first, "content": "x"})
			out, res := runAccess(t, g, f, c)
			if !out.Allowed || res.IsError || asker.count() != 1 {
				t.Fatalf("allowed=%v result=%q asked=%d, want the call through after one card", out.Allowed, res.Output, asker.count())
			}
			if out.Request.Rule != "ask-write" {
				t.Fatalf("the card was not the ask rule's: %+v", out.Request)
			}
			if _, err := f.wd.ResolveForCreate(f.first); err == nil {
				t.Fatal("the ask rule's card left a standing folder grant")
			}
			if len(list.List()) != 0 {
				t.Fatalf("the ask rule's card stored %+v", list.List())
			}
			if store.allows("coder/s/work", "fsroot:rw:"+f.repo) {
				t.Fatal("the ask rule's card left a session folder grant")
			}
			if out, _ := runAccess(t, g, f, c); !out.Allowed || asker.count() != 2 {
				t.Fatalf("the same call again: allowed=%v asked=%d, want a second card", out.Allowed, asker.count())
			}
		})
	}
}

// Finding 2: allow is Bash-only in this slice. A Write allow rule would pass
// every Write, wider than any standing permission's signature.
func TestAllowRuleOnOtherToolsIsInvalid(t *testing.T) {
	body := `[{"id": "all-writes", "tool": "Write", "decision": "allow"}]`
	file, err := ParseRules([]byte(`{"version": 1, "rules": ` + body + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Rules) != 0 || len(file.Invalid) != 1 || !strings.Contains(file.Invalid[0].Reason, "Bash dışı") {
		t.Fatalf("rules=%q invalid=%+v, want the Write allow rule refused as not supported", ruleIDs(file.Rules), file.Invalid)
	}
	rs, sink := ruleSetFrom(t, body)
	if len(rs.Rules()) != 0 || !strings.Contains(joined(rs.Warnings()), "all-writes") || len(sink.all()) == 0 {
		t.Fatalf("rules=%q warnings=%q, want none loaded and a warning", ruleIDs(rs.Rules()), rs.Warnings())
	}
	for _, g := range []*Gate{NewGate(DenyAll), NewGate(DenyAll, WithRules(rs))} {
		if _, asks := g.WouldAsk(call(t, "Write", map[string]any{"path": "private/secret.txt", "content": "x"})); !asks {
			t.Fatal("a Write passed without a card")
		}
	}
	// deny and ask still apply to other tools.
	for _, d := range []string{`"deny", "reason": "r"`, `"ask", "reason": "r"`} {
		if file, _ := ParseRules([]byte(`{"version": 1, "rules": [{"id": "w", "tool": "Write", "decision": ` + d + `}]}`)); len(file.Rules) != 1 {
			t.Fatalf("%s on Write refused: %+v", d, file.Invalid)
		}
	}
}

// Finding 3 (the parts every platform has): a directory is ignored with a
// warning, and a file over the size limit is refused before it is read.
func TestRulesFileThatIsNotARegularFileOrTooLarge(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), RulesFileName)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		rs := NewRuleSet(path, nil)
		if len(rs.Rules()) != 0 || !strings.Contains(joined(rs.Warnings()), "normal dosya değil") {
			t.Fatalf("directory: rules=%q warnings=%q", ruleIDs(rs.Rules()), rs.Warnings())
		}
		if _, err := ReadRuleFile(path); err == nil || !strings.Contains(err.Error(), "normal dosya değil") {
			t.Fatalf("validate on a directory: %v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), RulesFileName)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxRulesFileSize + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		// Unreadable too: a check made after reading would report the read
		// error, one made before reports the size.
		if runtime.GOOS != "windows" && os.Getuid() != 0 {
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := ReadRuleFile(path); err == nil || !strings.Contains(err.Error(), "bayttan büyük") {
			t.Fatalf("validate on a large file: %v, want the size refusal", err)
		}
		rs := NewRuleSet(path, nil)
		if !strings.Contains(joined(rs.Warnings()), "bayttan büyük") {
			t.Fatalf("load of a large file: warnings %q", rs.Warnings())
		}
	})
	t.Run("symlink to a regular file", func(t *testing.T) {
		dir := t.TempDir()
		target := writeRules(t, dir, `[`+denyPublish+`]`)
		link := filepath.Join(t.TempDir(), RulesFileName)
		if err := os.Symlink(target, link); err != nil {
			t.Skip("no symlinks:", err)
		}
		if rs := NewRuleSet(link, nil); len(rs.Rules()) != 1 {
			t.Fatalf("symlinked file: rules=%q warnings=%q", ruleIDs(rs.Rules()), rs.Warnings())
		}
		if file, err := ReadRuleFile(link); err != nil || len(file.Rules) != 1 {
			t.Fatalf("validate a symlinked file: %v", err)
		}
	})
}

// Finding 4: a script a shell reads from a here-string or a quoted
// here-document is opened for deny and ask rules (and for the blocklist).
func TestDenyRuleSeesShellStdinScripts(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[`+denyPublish+`]`)
	g := NewGate(DenyAll, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
	for _, cmd := range []string{
		"bash <<< 'npm publish'",
		"sh <<'EOF'\nnpm publish\nEOF",
		"nice bash <<< 'npm publish'",
		"bash <<\"EOF\"\nls\nnpm publish\nEOF",
		"bash <<EOF\nnpm publish\nEOF",
		"bash -s <<< 'npm publish'",
		"sudo -u x bash -s arg <<< 'npm publish'",
		"zsh <<-'EOF'\n\tnpm publish\n\tEOF",
		"bash -c 'bash <<< \"npm publish\"'",
		"X=1 bash <<< 'npm publish'",
		// H5.1c fix 2: unterminated here-documents.
		"bash <<'EOF'\nnpm publish\n",
		"bash <<'EOF'\nnpm publish",
		"bash <<-'EOF'\n\tnpm publish\n",
		"bash <<EOF\nnpm publish\n",
		"nice bash <<'EOF'\nls\nnpm publish\n",
	} {
		out := g.Evaluate(context.Background(), "s", "ap", bashCall(t, cmd))
		if out.Allowed || !strings.Contains(out.Result.Output, "no-publish") {
			t.Errorf("%q: allowed=%v result=%q, want the rule's refusal", cmd, out.Allowed, out.Result.Output)
		}
		if plan := planBash(cmd, "", ""); !plan.once {
			t.Errorf("%q: not once-only, the H5.1b plan changed", cmd)
		}
	}
	// Not opened: no shell reads the text, the text depends on an expansion
	// of the outer shell, the shell runs a file or a -c script, or another
	// redirection replaces stdin.
	for _, cmd := range []string{
		"cat <<< 'npm publish'",
		`bash <<< "$X"`,
		"bash <<EOF\nnpm publish $X\nEOF",
		"bash script.sh <<< 'npm publish'",
		"bash <<< 'npm publish' < file",
		"bash 2<<< 'npm publish'",
		"bash -c ls <<< 'npm publish'",
		"bash <<EOF\nnpm publish $X\n",
		"cat <<'EOF'\nnpm publish\n",
	} {
		if ok, res := g.Check(context.Background(), "s", bashCall(t, cmd)); !ok && strings.Contains(res.Output, "no-publish") {
			t.Errorf("%q refused by the rule: %q", cmd, res.Output)
		}
	}
	if reason, blocked := Blocked("bash <<< 'reboot'"); !blocked {
		t.Fatalf("bash <<< 'reboot' not blocked (%q)", reason)
	}
}

// Finding 5: an id taken by an invalid rule is not free for a later one.
func TestDuplicateIDAfterAnInvalidRule(t *testing.T) {
	body := `[
		{"id": "dup", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny", "reason": "r", "match": ["npm install"]},
		{"id": "dup", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny", "reason": "r", "match": ["npm publish"]},
		{"id": "dup", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny", "reason": "r", "match": ["npm publish"], "glob": 1}]`
	file, err := ParseRules([]byte(`{"version": 1, "rules": ` + body + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Rules) != 0 || len(file.Invalid) != 3 {
		t.Fatalf("rules=%q invalid=%+v, want all three refused", ruleIDs(file.Rules), file.Invalid)
	}
	for _, issue := range file.Invalid[1:] {
		if !strings.Contains(issue.Reason, "aynı kimlik") {
			t.Errorf("issue %+v does not name the duplicate id", issue)
		}
	}
}

// Finding 6: what Rules returns shares nothing with the snapshot in force.
func TestRulesReturnsACopy(t *testing.T) {
	rs, _ := ruleSetFrom(t, `[`+denyPublish+`]`)
	g := NewGate(DenyAll, WithRules(rs), WithApprovalMode(agents.ApprovalModeFullAuto))
	got := rs.Rules()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			g.Check(context.Background(), "s", bashCall(t, "npm publish"))
		}
	}()
	got[0].Prefix[0], got[0].Match[0], got[0].NotMatch[0] = "x", "y", "z"
	wg.Wait()
	again := rs.Rules()[0]
	if !reflect.DeepEqual(again.Prefix, []string{"npm", "publish"}) || again.Match[0] != "npm publish" || again.NotMatch[0] != "npm install" {
		t.Fatalf("changing the returned rule changed the loaded one: %+v", again)
	}
	if ok, _ := g.Check(context.Background(), "s", bashCall(t, "npm publish")); ok {
		t.Fatal("the deny rule stopped applying")
	}
}

// Finding 7: a file that only became readable through chmod is read again.
func TestRulesReloadAfterChmod(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("permission bits do not stop this user from reading")
	}
	path := writeRules(t, t.TempDir(), `[`+denyPublish+`]`)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	rs := NewRuleSet(path, nil)
	if len(rs.Rules()) != 0 || len(rs.Warnings()) == 0 {
		t.Fatalf("unreadable file: rules=%q warnings=%q", ruleIDs(rs.Rules()), rs.Warnings())
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	// Same size, same modification time: only the mode changed.
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := ruleIDs(rs.Rules()); !reflect.DeepEqual(got, []string{"no-publish"}) {
		t.Fatalf("after chmod: rules=%q warnings=%q, want the file read again", got, rs.Warnings())
	}
}
