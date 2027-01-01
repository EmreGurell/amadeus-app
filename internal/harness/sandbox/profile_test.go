package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func mustProfile(t *testing.T, p Policy) string {
	t.Helper()
	got, err := Profile(p)
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	return got
}

func TestProfileDeniesWritesThenAllowsRootsInThatOrder(t *testing.T) {
	root := t.TempDir()
	got := mustProfile(t, Policy{WriteRoots: []string{root}})
	real, _ := filepath.EvalSymlinks(root)

	if !strings.HasPrefix(got, "(version 1)\n(allow default)\n(deny file-write*)\n") {
		t.Fatalf("profile must start allow-default then deny writes:\n%s", got)
	}
	deny := strings.Index(got, "(deny file-write*)")
	allow := strings.Index(got, `(subpath "`+real+`")`)
	if allow < deny || allow < 0 {
		t.Fatalf("root allow must come after the blanket deny (last match wins):\n%s", got)
	}
}

func TestProfileResolvesSymlinksInRoots(t *testing.T) {
	// /tmp is a link to /private/tmp on macOS; the kernel matches the real path.
	if _, err := os.Lstat("/tmp"); err != nil {
		t.Skip("no /tmp")
	}
	real, err := filepath.EvalSymlinks("/tmp")
	if err != nil || real == "/tmp" {
		t.Skip("/tmp is not a symlink on this system")
	}
	got := mustProfile(t, Policy{WriteRoots: []string{"/tmp"}})
	if !strings.Contains(got, `(subpath "`+real+`")`) {
		t.Fatalf("profile lacks the resolved %s:\n%s", real, got)
	}
}

func TestProfileEscapesQuotesBackslashesAndNonASCII(t *testing.T) {
	base := t.TempDir()
	odd := []string{`q"uote`, `back\slash`, "dir with (paren) ve çğıöşü", `semi;colon`}
	var roots []string
	for _, name := range odd {
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, dir)
	}
	got := mustProfile(t, Policy{WriteRoots: roots})
	realBase, _ := filepath.EvalSymlinks(base)
	for _, want := range []string{
		`(subpath "` + realBase + `/q\"uote")`,
		`(subpath "` + realBase + `/back\\slash")`,
		`(subpath "` + realBase + `/dir with (paren) ve çğıöşü")`,
		`(subpath "` + realBase + `/semi;colon")`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile lacks %s:\n%s", want, got)
		}
	}
}

func TestProfileRefusesControlCharactersAndRelativePaths(t *testing.T) {
	for _, bad := range []string{"/tmp/a\nb", "/tmp/a\x00b", "/tmp/a\rb", "/tmp/a\x1bb", "/tmp/a\x7fb", "/tmp/a\u0085b", "relative/dir", ""} {
		if _, err := Profile(Policy{WriteRoots: []string{bad}}); err == nil {
			t.Errorf("write root %q was accepted", bad)
		}
		if _, err := Profile(Policy{Rules: []Rule{{Op: DenyRead, Kind: Subpath, Value: bad}}}); err == nil {
			t.Errorf("rule path %q was accepted", bad)
		}
	}
	if _, err := Profile(Policy{Rules: []Rule{{Op: DenyWrite, Kind: Regex, Value: "a\"b"}}}); err == nil {
		t.Error("a regex with a double quote was accepted")
	}
	if _, err := Profile(Policy{Rules: []Rule{{Op: DenyWrite, Kind: Regex, Value: "a\nb"}}}); err == nil {
		t.Error("a regex with a newline was accepted")
	}
}

func TestProfileRulesKeepTheirOrderAfterTheFixedAllows(t *testing.T) {
	root := t.TempDir()
	rules := []Rule{
		{Op: DenyWrite, Kind: Subpath, Value: filepath.Join(root, "state")},
		{Op: AllowWrite, Kind: Subpath, Value: filepath.Join(root, "state", "scratch")},
		{Op: DenyWrite, Kind: Regex, Value: `/\.git/(hooks(/|$)|config$)`},
		{Op: DenyRead, Kind: Literal, Value: filepath.Join(root, "secret.db")},
		{Op: AllowRead, Kind: Regex, Value: `\.pub$`},
	}
	got := mustProfile(t, Policy{WriteRoots: []string{root}, Rules: rules})
	last := -1
	for _, want := range []string{
		`(deny file-write* (subpath "`,
		`(allow file-write* (subpath "`,
		`(deny file-write* (regex #"/\.git/(hooks(/|$)|config$)"))`,
		`(deny file-read* (literal "`,
		`(allow file-read* (regex #"\.pub$"))`,
	} {
		i := strings.Index(got[maxInt(last, 0):], want)
		if i < 0 {
			t.Fatalf("missing %q after offset %d:\n%s", want, last, got)
		}
		last = maxInt(last, 0) + i + len(want)
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func TestProfileDenyRulesCoverBothSpellingsOfASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	got := mustProfile(t, Policy{Rules: []Rule{{Op: DenyWrite, Kind: Literal, Value: link}}})
	realTarget, _ := filepath.EvalSymlinks(target)
	realLink := filepath.Join(filepath.Dir(realTarget), "link")
	for _, want := range []string{`(literal "` + realTarget + `")`, `(literal "` + realLink + `")`} {
		if !strings.Contains(got, want) {
			t.Errorf("profile lacks %s:\n%s", want, got)
		}
	}
}

func TestProfileIncludesTempCachesAndDevices(t *testing.T) {
	home := t.TempDir()
	got := mustProfile(t, Policy{Home: []string{home}})
	realHome, _ := filepath.EvalSymlinks(home)
	for _, want := range []string{
		`(subpath "/private/tmp")`, `(subpath "/private/var/tmp")`,
		`(literal "/dev/null")`, `(literal "/dev/ptmx")`, `(subpath "/dev/fd")`,
		`(subpath "` + realHome + `/Library/Caches")`, `(subpath "` + realHome + `/.cache")`,
		`(subpath "` + realHome + `/go/pkg")`, `(subpath "` + realHome + `/.npm")`,
		`(subpath "` + realHome + `/.cargo/registry")`, `(subpath "` + realHome + `/.cargo/git")`,
		`(subpath "` + realHome + `/.rustup/downloads")`, `(subpath "` + realHome + `/.rustup/tmp")`,
		`(subpath "` + realHome + `/Library/Developer/Xcode/DerivedData")`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile lacks %s", want)
		}
	}
	// Review round 1, finding 6: roots a command could leave code in that runs
	// later, outside the cage, are not writable as a whole.
	for _, notWant := range []string{
		`(subpath "` + realHome + `/go")`, `(subpath "` + realHome + `/.cargo")`, `(subpath "` + realHome + `/.rustup")`,
		`(subpath "` + realHome + `/.local/share")`, `(subpath "` + realHome + `/.local/state")`,
		`(subpath "` + realHome + `/Library/Developer")`,
	} {
		if strings.Contains(got, notWant) {
			t.Errorf("profile still allows writing %s", notWant)
		}
	}
	tmp, _ := filepath.EvalSymlinks(os.TempDir())
	if !strings.Contains(got, `(subpath "`+tmp+`")`) {
		t.Errorf("profile lacks the real $TMPDIR %s", tmp)
	}
}

func TestProfileKeychainDenyAddsReadAndMachRules(t *testing.T) {
	home := t.TempDir()
	deny := mustProfile(t, Policy{Home: []string{home}, Keychain: KeychainDeny})
	for _, want := range []string{`com.apple.SecurityServer`, `/Library/Keychains")`, `(deny mach-lookup`} {
		if !strings.Contains(deny, want) {
			t.Errorf("deny profile lacks %s:\n%s", want, deny)
		}
	}
	allow := mustProfile(t, Policy{Home: []string{home}, Keychain: KeychainAllow})
	if strings.Contains(allow, "SecurityServer") || strings.Contains(allow, "Keychains") || strings.Contains(allow, "mach-lookup") {
		t.Errorf("allow profile mentions the keychain:\n%s", allow)
	}
	// The zero value is the safe one.
	if zero := mustProfile(t, Policy{Home: []string{home}}); !strings.Contains(zero, "SecurityServer") {
		t.Error("zero Keychain must deny")
	}
}

func TestProfileIsDeterministic(t *testing.T) {
	root := t.TempDir()
	p := Policy{Home: []string{t.TempDir()}, WriteRoots: []string{root, filepath.Join(root, "b")}}
	if mustProfile(t, p) != mustProfile(t, p) {
		t.Fatal("same policy, different profile")
	}
}

func TestWrapUsesInlineProfileForSmallPolicies(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux cage takes no profile")
	}
	root := t.TempDir()
	argv, cleanup, err := Wrap(Policy{WriteRoots: []string{root}}, "/bin/sh", "echo hi")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(argv) != 6 || argv[0] != "/usr/bin/sandbox-exec" || argv[1] != "-p" || argv[3] != "/bin/sh" || argv[4] != "-c" || argv[5] != "echo hi" {
		t.Fatalf("argv = %q", argv)
	}
	if !strings.HasPrefix(argv[2], "(version 1)") {
		t.Fatalf("argv[2] is not a profile: %.40q", argv[2])
	}
}

func TestWrapSpillsAHugeProfileToAPrivateFileAndCleansUp(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux cage takes no profile")
	}
	root := t.TempDir()
	var rules []Rule
	for i := 0; i < 3000; i++ {
		rules = append(rules, Rule{Op: DenyRead, Kind: Subpath, Value: filepath.Join(root, strings.Repeat("d", 40), "x"+string(rune('a'+i%26)), strings.Repeat("n", 10), "i"+itoa(i))})
	}
	argv, cleanup, err := Wrap(Policy{WriteRoots: []string{root}, Rules: rules}, "/bin/sh", "true")
	if err != nil {
		t.Fatal(err)
	}
	if len(argv) != 6 || argv[1] != "-f" {
		t.Fatalf("a huge profile must go through -f, argv[:2] = %q", argv[:2])
	}
	path := argv[2]
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("profile file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("profile file mode = %v, want 0600", info.Mode().Perm())
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s behind (%v)", path, err)
	}
	cleanup() // idempotent
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func TestParseModeAndKeychain(t *testing.T) {
	for in, want := range map[string]Mode{"": Off, "off": Off, "auto": Auto, "strict": Strict, " Strict ": Strict} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseMode("on"); err == nil {
		t.Error(`ParseMode("on") must fail`)
	}
	for in, want := range map[string]Keychain{"": KeychainDeny, "deny": KeychainDeny, "allow": KeychainAllow} {
		got, err := ParseKeychain(in)
		if err != nil || got != want {
			t.Errorf("ParseKeychain(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseKeychain("maybe"); err == nil {
		t.Error(`ParseKeychain("maybe") must fail`)
	}
}

func TestStatusFollowsModeAndProbe(t *testing.T) {
	t.Cleanup(func() { Configure(Config{}) })
	restore := SetProbeForTest(func() (bool, string) { return false, "no sandbox-exec here" })
	defer restore()

	Configure(Config{Mode: Off})
	if st, _ := Status(); st != StateOff {
		t.Errorf("off: state = %q", st)
	}
	Configure(Config{Mode: Auto})
	if st, why := Status(); st != StateUnavailable || why != "no sandbox-exec here" {
		t.Errorf("auto+unavailable: %q %q", st, why)
	}
	Configure(Config{Mode: Strict})
	if st, _ := Status(); st != StateUnavailable {
		t.Errorf("strict+unavailable: %q", st)
	}
	restore()
	defer SetProbeForTest(func() (bool, string) { return true, "" })()
	Configure(Config{Mode: Auto})
	if st, _ := Status(); st != StateOn {
		t.Errorf("auto+available: %q", st)
	}
}
