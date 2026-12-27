package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H6.2f: the invite copies what .worktreeinclude lists, tells the worker what is
// ready and the inviting agent what stayed behind.
func TestIsolatedInviteCopiesTheIncludeList(t *testing.T) {
	repo := testRepo(t)
	writeT(t, filepath.Join(repo, ".gitignore"), "node_modules/\n.env\n")
	gitT(t, repo, "add", ".gitignore")
	gitT(t, repo, "commit", "-q", "-m", "ignore")
	writeT(t, filepath.Join(repo, ".worktreeinclude"), "node_modules/\n.env\n")
	if err := os.MkdirAll(filepath.Join(repo, "node_modules", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(repo, "node_modules", "p", "i.js"), "js")
	writeT(t, filepath.Join(repo, ".env"), "KEY=geheim")
	f := newIsoFixture(t, repo, "coder")
	res := f.inviteIso("coder")
	if res.IsError {
		t.Fatal(res.Output)
	}
	dir := f.workspace("coder").WorktreeRoot
	if got := readT(t, filepath.Join(dir, "node_modules", "p", "i.js")); got != "js" {
		t.Errorf("node_modules = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".env")); err == nil {
		t.Error(".env was copied")
	}
	if !strings.Contains(res.Output, "gizli dosyalar kopyalanmadı (.env)") || strings.Contains(res.Output, "geheim") {
		t.Errorf("the inviting agent is not told: %s", res.Output)
	}
	if len(f.dispatcher.calls) != 1 || !strings.Contains(f.dispatcher.calls[0].prompt, "hazır geldi: node_modules;") {
		t.Errorf("the worker is not told: %+v", f.dispatcher.calls)
	}
}
