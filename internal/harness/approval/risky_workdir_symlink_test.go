package approval

import (
	"os"
	"path/filepath"
	"testing"
)

// symlinkStartWorkspace builds root/x/link -> root. Bash's workdir "x/link"
// therefore runs the command in root itself, whose parent is outside the
// write root (riskyTestWorkspace keeps it out of the temp-dir allowance).
func symlinkStartWorkspace(t *testing.T) string {
	t.Helper()
	root, _ := riskyTestWorkspace(t)
	if err := os.MkdirAll(filepath.Join(root, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(root, "x", "link")); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestRiskyInJudgesTheResolvedStartDirectory: the risk check starts where the
// command really runs (tools.ExecDirPath, the same resolution Bash uses), not
// at the lexical x/link. Lexically `cd ..` from x/link is x/ (inside); really
// it is root's parent (outside).
func TestRiskyInJudgesTheResolvedStartDirectory(t *testing.T) {
	root := symlinkStartWorkspace(t)
	for _, command := range []string{
		"cd .. && echo x > victim",
		"cd .. && mv a b",
		"cd .. && cp a b",
		"echo x > ../victim",
		"mv ../victim ../v2",
	} {
		if !RiskyIn(command, root, "x/link") {
			t.Errorf("RiskyIn(%q, x/link) = false: the command runs in root, so .. is outside", command)
		}
	}
	// Inside stays automatic, through the link as well.
	for _, command := range []string{"echo x > sub/file", "cd sub && echo x > file", "go test ./..."} {
		if RiskyIn(command, root, "x/link") {
			t.Errorf("RiskyIn(%q, x/link) = true, want false", command)
		}
	}
	// An unresolvable start directory asks (the tool refuses it anyway).
	if err := os.Symlink(filepath.Join(root, "yok"), filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"dangling", "missing", "file", "x/link/missing"} {
		if !RiskyIn("go test ./...", root, dir) {
			t.Errorf("start dir %q does not resolve to a directory and should ask", dir)
		}
	}

	gate := NewGate(nil, WithApprovalMode("auto_risky"), WithWorkdir(root))
	if _, asks := gate.WouldAsk(bashArgsCall(t, map[string]string{"command": "cd .. && echo x > victim", "workdir": "x/link"})); !asks {
		t.Fatal("auto_risky let a write outside the root through a symlinked workdir")
	}
	if _, asks := gate.WouldAsk(bashArgsCall(t, map[string]string{"command": "echo x > sub/file", "workdir": "x/link"})); asks {
		t.Fatal("auto_risky should run an inside write through a symlinked workdir")
	}
}

// TestRiskyCdChainThroughSymlinkIsJudgedPhysically closes N11 (H5.1b; it
// was TestRiskyCdChainThroughSymlinkStillJudgedLexically_PreexistingGap and
// asserted the gap). A `cd` is followed under both readings of where the
// shell stands: lexically `cd x/link && cd ..` lands in x/, physically (cd -P,
// or a relative path opened after it) in root's parent, which is outside. The
// chain asks in auto_risky, and no standing permission covers it.
func TestRiskyCdChainThroughSymlinkIsJudgedPhysically(t *testing.T) {
	root := symlinkStartWorkspace(t)
	command := "cd x/link && cd .. && echo x > victim"
	if !Risky(command, root) {
		t.Fatal("auto_risky let a cd chain through a symlink out of the root")
	}
	if !Risky("cd x/link && cd .. && ls", root) {
		t.Fatal("the cd itself leaves the root and must ask, whatever follows")
	}
	if Risky("cd x/link && ls", root) {
		t.Fatal("a cd through a symlink that stays inside must not ask")
	}
	g := NewGate(nil, WithWorkdir(root))
	if !g.onceOnly(Request{Tool: "Bash", Summary: "cd x/link && cd .. && ls"}) {
		t.Fatal("a cd chain out of the root must be once-only")
	}
	if g.onceOnly(Request{Tool: "Bash", Summary: "cd x/link && ls"}) {
		t.Fatal("a cd through a symlink that stays inside must stay grantable")
	}
}
