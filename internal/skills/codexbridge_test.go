package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func writeBridgeSkill(t *testing.T, elems ...string) string {
	t.Helper()
	path := filepath.Join(append(elems, "SKILL.md")...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: x\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func testBridgeSkillArgs(provisionedHome string, otherHomes []string, userHome string, allowed ...string) ([]string, error) {
	return codexBridgeSkillArgs(provisionedHome, otherHomes, CodexAllowed{SkillNames: allowed}, func() (string, error) { return userHome, nil })
}

func TestCodexBridgeSkillArgsDisablesEverythingUnassigned(t *testing.T) {
	home, agentHome, accountHome := t.TempDir(), t.TempDir(), t.TempDir()
	writeBridgeSkill(t, agentHome, "skills", "mine")
	writeBridgeSkill(t, agentHome, "skills", ".system", "bundled")
	// Assigned in the provisioned home only: a namesake in the account's home or
	// the user's own root is not the skill Amadeus wrote.
	want := []string{
		writeBridgeSkill(t, agentHome, "skills", "mine", "nested"),
		writeBridgeSkill(t, agentHome, "skills", "theirs"),
		writeBridgeSkill(t, accountHome, "skills", "mine"),
		writeBridgeSkill(t, accountHome, "skills", "old"),
		writeBridgeSkill(t, home, ".agents", "skills", "group", "deep"),
		writeBridgeSkill(t, home, ".agents", "skills", "mine"),
	}
	if err := os.MkdirAll(filepath.Join(home, ".agents", "skills", "no-skill-file"), 0o755); err != nil {
		t.Fatal(err)
	}
	args, err := testBridgeSkillArgs(agentHome, []string{accountHome}, home, "mine")
	if err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, path := range want {
		rules = append(rules, `{path="`+path+`",enabled=false}`)
	}
	if len(args) != 2 || args[0] != "-c" || args[1] != "skills.config=["+strings.Join(rules, ",")+"]" {
		t.Fatalf("args = %q, want exactly %q", args, rules)
	}
}

// Codex follows directory symlinks below a user root (read in 0.160.1), so a
// linked personal skill has to be listed although the profile skips it.
func TestCodexBridgeSkillArgsFollowsDirectorySymlinks(t *testing.T) {
	home, codexHome, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	writeBridgeSkill(t, elsewhere, "linked")
	mine := writeBridgeSkill(t, codexHome, "skills", "mine")
	theirs := writeBridgeSkill(t, codexHome, "skills", "theirs")
	root := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(filepath.Join(root, "file-link"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		filepath.Join(root, "linked"):                filepath.Join(elsewhere, "linked"),
		filepath.Join(root, "linked-again"):          filepath.Join(elsewhere, "linked"),
		filepath.Join(root, "loop"):                  root,
		filepath.Join(root, "dangling"):              filepath.Join(elsewhere, "gone"),
		filepath.Join(root, "alias-of-mine"):         filepath.Dir(mine),
		filepath.Join(root, "alias-of-theirs"):       filepath.Dir(theirs),
		filepath.Join(root, "file-link", "SKILL.md"): filepath.Join(elsewhere, "linked", "SKILL.md"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	args, err := testBridgeSkillArgs(codexHome, nil, home, "mine")
	if err != nil {
		t.Fatal(err)
	}
	want := `skills.config=[{path="` + theirs + `",enabled=false},{path="` + filepath.Join(root, "linked", "SKILL.md") + `",enabled=false}]`
	if len(args) != 2 || args[1] != want {
		t.Fatalf("args = %q, want %q (no alias of an assigned skill, no loop, no duplicate)", args, want)
	}
}

// What stays on is the provisioned file, however another root reaches it; a
// namesake that is a file of its own is closed, a hard link included.
func TestCodexBridgeSkillArgsAllowsTheProvisionedFileNotItsName(t *testing.T) {
	agentHome, accountHome, home := t.TempDir(), t.TempDir(), t.TempDir()
	mine := writeBridgeSkill(t, agentHome, "skills", "mine")
	writeBridgeSkill(t, agentHome, "skills", "also-mine")
	copied := writeBridgeSkill(t, accountHome, "skills", "mine")
	if err := os.Symlink(filepath.Join(agentHome, "skills", "also-mine"), filepath.Join(accountHome, "skills", "also-mine")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Dir(mine), filepath.Join(accountHome, "skills", "alias")); err != nil {
		t.Fatal(err)
	}
	// Listed before the directory it points at, in the provisioned root itself.
	if err := os.Symlink(filepath.Dir(mine), filepath.Join(agentHome, "skills", "a-link")); err != nil {
		t.Fatal(err)
	}
	hardLink := filepath.Join(home, ".agents", "skills", "mine", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(hardLink), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(mine, hardLink); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	args, err := testBridgeSkillArgs(agentHome, []string{accountHome}, home, "mine", "also-mine")
	if err != nil {
		t.Fatal(err)
	}
	want := `skills.config=[{path="` + copied + `",enabled=false},{path="` + hardLink + `",enabled=false}]`
	if len(args) != 2 || args[1] != want {
		t.Fatalf("args = %q, want %q", args, want)
	}
}

// Names allow nothing when nothing was provisioned.
func TestCodexBridgeSkillArgsWithoutProvisionedHomeAllowsNothing(t *testing.T) {
	accountHome := t.TempDir()
	path := writeBridgeSkill(t, accountHome, "skills", "mine")
	args, err := testBridgeSkillArgs("", []string{accountHome}, t.TempDir(), "mine")
	if err != nil || len(args) != 2 || args[1] != `skills.config=[{path="`+path+`",enabled=false}]` {
		t.Fatalf("args = %q, err = %v; want %s disabled", args, err, path)
	}
}

// The errors reach the gateway log: they say which kind of root failed and how,
// never where it is.
func TestCodexBridgeSkillArgsErrorsCarryNoPath(t *testing.T) {
	// A file where the root should be: unreadable on every platform and for root.
	broken := func(elems ...string) string {
		dir := t.TempDir()
		path := filepath.Join(append([]string{dir}, elems...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	brokenAgent, brokenAccount, brokenUser := broken("skills"), broken("skills"), broken(".agents", "skills")
	control := t.TempDir()
	writeBridgeSkill(t, control, "skills", "bad\x01name")
	for name, c := range map[string]struct {
		agent    string
		accounts []string
		user     string
		secret   string
		want     string
	}{
		"agent":   {brokenAgent, []string{t.TempDir()}, t.TempDir(), brokenAgent, "scan agent skills: "},
		"account": {t.TempDir(), []string{brokenAccount}, t.TempDir(), brokenAccount, "scan account skills: "},
		"user":    {t.TempDir(), []string{t.TempDir()}, brokenUser, brokenUser, "scan user skills: "},
		"control": {"", []string{control}, t.TempDir(), control, "control character"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := testBridgeSkillArgs(c.agent, c.accounts, c.user)
			if !errors.Is(err, ErrCodexProfile) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want ErrCodexProfile with %q", err, c.want)
			}
			if strings.Contains(err.Error(), c.secret) || strings.ContainsAny(err.Error(), `/\`) {
				t.Fatalf("err = %v, carries a path", err)
			}
		})
	}
	// The operating system's own reason survives.
	root := filepath.Join(t.TempDir(), "skills")
	if err := os.WriteFile(root, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var errno syscall.Errno
	if _, err := testBridgeSkillArgs("", []string{filepath.Dir(root)}, t.TempDir()); !errors.As(err, &errno) {
		t.Fatalf("err = %v, want the operating system's error class", err)
	}
}

func TestCodexBridgeSkillArgsEmptyInventoryAddsNothing(t *testing.T) {
	args, err := testBridgeSkillArgs("", []string{t.TempDir()}, t.TempDir())
	if err != nil || len(args) != 0 {
		t.Fatalf("args = %q, err = %v; want no argument", args, err)
	}
}

// A list that cannot be complete is refused: a skill left out is left on.
func TestCodexBridgeSkillArgsFailsClosed(t *testing.T) {
	if _, err := codexBridgeSkillArgs("", nil, CodexAllowed{}, func() (string, error) { return "", errors.New("no home") }); !errors.Is(err, ErrCodexProfile) {
		t.Fatalf("unresolvable home: err = %v, want ErrCodexProfile", err)
	}

	home := t.TempDir()
	count := codexSkillsConfigArgLimit()/(len(home)+200) + 1
	for i := 0; i < count; i++ {
		writeBridgeSkill(t, home, ".agents", "skills", strings.Repeat("s", 190)+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)))
	}
	if _, err := testBridgeSkillArgs("", nil, home); !errors.Is(err, ErrCodexProfile) || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("oversized list: err = %v, want ErrCodexProfile naming the limit", err)
	}

	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	codexHome := t.TempDir()
	root := filepath.Join(codexHome, "skills")
	if err := os.MkdirAll(root, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if _, err := testBridgeSkillArgs("", []string{codexHome}, t.TempDir()); !errors.Is(err, ErrCodexProfile) {
		t.Fatalf("unreadable root: err = %v, want ErrCodexProfile", err)
	}
}

// The profile keeps its own, shallower listing: the shared inventory must not
// change what it writes.
func TestCodexProfileListsOnlyDirectSkillDirectories(t *testing.T) {
	home, codexHome, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	account := writeBridgeSkill(t, codexHome, "skills", "theirs")
	writeBridgeSkill(t, codexHome, "skills", "group", "deep")
	personal := writeBridgeSkill(t, home, ".agents", "skills", "personal")
	writeBridgeSkill(t, elsewhere, "linked")
	if err := os.Symlink(filepath.Join(elsewhere, "linked"), filepath.Join(home, ".agents", "skills", "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := writeCodexProfile("hera", nil, codexHome, CodexAllowed{}, func() (string, error) { return home, nil }); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, "hera.config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want := "[[skills.config]]\npath = \"" + account + "\"\nenabled = false\n\n" +
		"[[skills.config]]\npath = \"" + personal + "\"\nenabled = false\n\n"
	if string(content) != want {
		t.Fatalf("profile = %q, want %q", content, want)
	}
}
