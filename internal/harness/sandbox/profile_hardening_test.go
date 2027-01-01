package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"amadeus/internal/gwtemp"
)

// Review round 1 (H5.2b): what the profile adds on top of the path rules the
// caller derives.

func realHome(t *testing.T) (home, real string) {
	t.Helper()
	home = t.TempDir()
	real, _ = filepath.EvalSymlinks(home)
	return home, real
}

// lineWith returns the index of the first profile line holding every part.
func lineWith(profile string, parts ...string) int {
	for i, line := range strings.Split(profile, "\n") {
		ok := true
		for _, p := range parts {
			if !strings.Contains(line, p) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func TestProfileHidesHomeCredentialStoresFromReadsAndWrites(t *testing.T) {
	home, real := realHome(t)
	got := mustProfile(t, Policy{Home: []string{home}})
	for _, h := range HomeHidden {
		if h.Why == "" {
			t.Errorf("hidden path %q has no reason", h.Rel)
		}
		want := `(subpath "` + filepath.Join(real, filepath.FromSlash(h.Rel)) + `")`
		if lineWith(got, "(deny file-read* file-write*", want) < 0 && (lineWith(got, "(deny file-read*", want) < 0 || lineWith(got, "(deny file-write*", want) < 0) {
			t.Errorf("%s is not closed to reads and writes", h.Rel)
		}
	}
	for _, rel := range []string{
		".claude", ".codex", ".gemini", ".config/git/credentials", ".amadeus",
		"Library/Cookies", "Library/Safari", "Library/Mail", "Library/Messages",
		"Library/Application Support/Google", "Library/Application Support/Chromium",
		"Library/Application Support/BraveSoftware", "Library/Application Support/Microsoft Edge",
		"Library/Application Support/Firefox", "Library/Application Support/Arc",
		"Library/Application Support/com.operasoftware.Opera", "Library/Application Support/Vivaldi",
		"Library/Application Support/@amadeus", "Library/Application Support/app.amadeus.dev",
		"Library/Group Containers", "Library/Containers",
	} {
		found := false
		for _, h := range HomeHidden {
			found = found || h.Rel == rel
		}
		if !found {
			t.Errorf("HomeHidden lacks %s", rel)
		}
	}
}

func TestProfileHiddenPathsComeBeforeTheRulesSoARuleCanReopenOne(t *testing.T) {
	home, real := realHome(t)
	spill := filepath.Join(home, ".amadeus", "harness", "spill")
	got := mustProfile(t, Policy{Home: []string{home}, Rules: []Rule{{Op: AllowRead, Kind: Subpath, Value: spill}}})
	hidden := lineWith(got, `(subpath "`+filepath.Join(real, ".amadeus")+`")`)
	reopen := lineWith(got, "(allow file-read*", filepath.Join(real, ".amadeus", "harness", "spill"))
	if hidden < 0 || reopen < 0 || reopen < hidden {
		t.Fatalf("hide at line %d, reopen at %d (the later line wins):\n%s", hidden, reopen, got)
	}
}

func TestProfileWriteRootInsideTheAmadeusDirectoryStaysUsable(t *testing.T) {
	home, real := realHome(t)
	root := filepath.Join(home, ".amadeus", "harness", "workspaces", "w1")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	got := mustProfile(t, Policy{Home: []string{home}, WriteRoots: []string{root}})
	hidden := lineWith(got, `(deny file-read*`, `(subpath "`+filepath.Join(real, ".amadeus")+`")`)
	reopen := lineWith(got, "(allow file-read* file-write*", filepath.Join(real, ".amadeus", "harness", "workspaces", "w1"))
	if hidden < 0 || reopen < hidden {
		t.Fatalf("a session root under ~/.amadeus is not reopened after the hiding (hide %d, reopen %d):\n%s", hidden, reopen, got)
	}
	// ~/.claude has no such exception.
	if lineWith(got, "(allow file-read* file-write*", ".claude") >= 0 {
		t.Error("only ~/.amadeus reopens a root inside it")
	}
}

func TestProfileProtectedGatewayPathsAreDeniedAfterEveryRule(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "accounts.yaml")
	dbs := filepath.Join(root, "accounts")
	got := mustProfile(t, Policy{
		WriteRoots:   []string{root},
		Rules:        []Rule{{Op: AllowWrite, Kind: Subpath, Value: root}},
		ProtectWrite: []string{cfg},
		ProtectAll:   []string{dbs},
	})
	realRoot, _ := filepath.EvalSymlinks(root)
	lastAllow := strings.LastIndex(got, "(allow file-write* (subpath \""+realRoot+"\")")
	w := lineWith(got, "(deny file-write*", filepath.Join(realRoot, "accounts.yaml"))
	r := lineWith(got, "(deny file-read*", filepath.Join(realRoot, "accounts"))
	rw := lineWith(got, "(deny file-write*", filepath.Join(realRoot, "accounts"))
	if lastAllow < 0 || w < 0 || r < 0 || rw < 0 {
		t.Fatalf("missing rules (write %d, read %d, all-write %d):\n%s", w, r, rw, got)
	}
	if lineWith(got, "(deny file-read*", filepath.Join(realRoot, "accounts.yaml")) >= 0 {
		t.Error("a write-protected file must stay readable")
	}
	// Both come after the last allow line (the ruled allow).
	if idx := strings.Index(got, "(deny file-write* (literal \""+filepath.Join(realRoot, "accounts.yaml")); idx < lastAllow && !strings.Contains(got[lastAllow:], "accounts.yaml") {
		t.Errorf("the protection is not after the last allow:\n%s", got)
	}
}

func TestProfileClosesTheGatewaysPrivateTempDirectory(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Cleanup(gwtemp.Cleanup)
	dir, err := gwtemp.Dir()
	if err != nil {
		t.Fatal(err)
	}
	got := mustProfile(t, Policy{Private: dir})
	real, _ := filepath.EvalSymlinks(dir)
	allowTemp := strings.Index(got, "(allow file-write*")
	deny := lineWith(got, "(deny file-read*", `(subpath "`+real+`")`)
	denyW := lineWith(got, "(deny file-write*", `(subpath "`+real+`")`)
	if deny < 0 || denyW < 0 || allowTemp < 0 {
		t.Fatalf("the private temp directory is not closed:\n%s", got)
	}
}

func TestProfileKeychainDenyNamesEverySecurityMachService(t *testing.T) {
	home, _ := realHome(t)
	got := mustProfile(t, Policy{Home: []string{home}})
	for _, name := range []string{"com.apple.SecurityServer", "com.apple.securityd", "com.apple.secd", "com.apple.security.agent"} {
		if !strings.Contains(got, `(global-name "`+name+`")`) {
			t.Errorf("mach service %s is not denied", name)
		}
	}
	// TLS verification goes through trustd; it must stay reachable.
	if strings.Contains(got, "trustd") {
		t.Error("trustd must stay open (TLS certificate verification)")
	}
}

func TestWrapPutsAnOversizedProfileInTheGatewaysPrivateDirectory(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux cage takes no profile")
	}
	t.Setenv("TMPDIR", t.TempDir())
	t.Cleanup(gwtemp.Cleanup)
	root := t.TempDir()
	var rules []Rule
	for i := 0; i < 3000; i++ {
		rules = append(rules, Rule{Op: DenyRead, Kind: Subpath, Value: filepath.Join(root, strings.Repeat("d", 40), "x"+string(rune('a'+i%26)), strings.Repeat("n", 10), "i"+itoa(i))})
	}
	argv, cleanup, err := Wrap(Policy{WriteRoots: []string{root}, Rules: rules}, "/bin/sh", "true")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	private, _ := gwtemp.Dir()
	if argv[1] != "-f" || filepath.Dir(argv[2]) != private {
		t.Fatalf("profile file %q is not in the private directory %q", argv[2], private)
	}
}

// The backend's secret hand-over directory (~/.amadeus/run/secret-env) stays
// closed even when the write root is ~/.amadeus itself.
func TestProfileKeepsTheSecretHandOverDirectoryClosedUnderAnAmadeusWriteRoot(t *testing.T) {
	home, real := realHome(t)
	root := filepath.Join(home, ".amadeus")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	got := mustProfile(t, Policy{Home: []string{home}, WriteRoots: []string{root}})
	reopen := lineWith(got, "(allow file-read* file-write*", filepath.Join(real, ".amadeus"))
	deny := lineWith(got, "(deny file-read* file-write*", `(subpath "`+filepath.Join(real, ".amadeus", "run")+`")`)
	if reopen < 0 || deny < reopen {
		t.Fatalf("run/ is not closed again after the reopening (reopen %d, deny %d):\n%s", reopen, deny, got)
	}
}
