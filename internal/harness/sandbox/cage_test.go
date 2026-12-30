package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H8.4a: the new Policy fields change nothing while they are off. The golden
// file was written by the profile code as it was before the fields existed.
func TestBashProfileIsByteForByteWhatItWas(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent-golden/T/")
	// Run from inside an installed app, the list also closes that app's own
	// directories (installedApp); the golden file is the list without them.
	hidden := HomeHidden
	HomeHidden = hidden[len(installedApp()):]
	t.Cleanup(func() { HomeHidden = hidden })
	p := Policy{
		Home: []string{"/nonexistent-golden/home"}, WriteRoots: []string{"/nonexistent-golden/work"}, Keychain: KeychainDeny,
		Rules: []Rule{
			{Op: DenyWrite, Kind: Subpath, Value: "/nonexistent-golden/work/.git/hooks"},
			{Op: AllowRead, Kind: Regex, Value: `/\.ssh/config$`},
		},
		ProtectWrite: []string{"/nonexistent-golden/cfg"}, ProtectAll: []string{"/nonexistent-golden/sec"},
		Private: "/nonexistent-golden/T/amadeus-gw-1",
	}
	want, err := os.ReadFile(filepath.Join("testdata", "bash_profile_golden.sb"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Profile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("the Bash profile changed:\n%s", got)
	}
}

func TestDenyNetworkComesBeforeTheWriteDeny(t *testing.T) {
	got := mustProfile(t, Policy{WriteRoots: []string{t.TempDir()}, DenyNetwork: true})
	if !strings.HasPrefix(got, "(version 1)\n(allow default)\n(deny network*)\n(deny file-write*)\n") {
		t.Fatalf("network deny missing or misplaced:\n%s", got)
	}
	if strings.Contains(mustProfile(t, Policy{WriteRoots: []string{t.TempDir()}}), "network") {
		t.Fatal("network deny leaked into the default profile")
	}
}

func TestOwnRootsOnlyDropsTheSharedWritePlaces(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent-golden/T/")
	got := mustProfile(t, Policy{WriteRoots: []string{"/nonexistent-golden/own"}, Home: []string{"/nonexistent-golden/home"}, OwnRootsOnly: true})
	for _, bad := range []string{"/private/tmp", "/private/var/tmp", "/nonexistent-golden/T", "Library/Caches", ".npm", "go/pkg"} {
		if strings.Contains(got, bad) {
			t.Errorf("profile still opens %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, `(subpath "/nonexistent-golden/own")`) {
		t.Errorf("own root missing:\n%s", got)
	}
	// Home still feeds the hidden list.
	if !strings.Contains(got, "/nonexistent-golden/home/.claude") {
		t.Errorf("hidden home directories must stay closed:\n%s", got)
	}
}

func TestWrapArgvKeepsArgumentsApartAndNeedsAnAbsoluteProgram(t *testing.T) {
	argv, cleanup, err := WrapArgv(Policy{DenyNetwork: true}, "/bin/echo", "a b; c", "$(x)")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	n := len(argv)
	if argv[0] != execPath || argv[1] != "-p" || argv[n-3] != "/bin/echo" || argv[n-2] != "a b; c" || argv[n-1] != "$(x)" {
		t.Fatalf("argv = %q", argv)
	}
	if _, _, err := WrapArgv(Policy{}, "echo"); err == nil {
		t.Fatal("a relative program must be refused")
	}
	if _, _, err := WrapArgv(Policy{}); err == nil {
		t.Fatal("an empty argv must be refused")
	}
}

func TestAllowMetaOpensOnlyTheMetadataOfOneDirectory(t *testing.T) {
	got := mustProfile(t, Policy{Rules: []Rule{{Op: AllowMeta, Kind: Literal, Value: "/nonexistent-golden/dir"}}})
	if !strings.Contains(got, "\n(allow file-read-metadata (literal \"/nonexistent-golden/dir\"))\n") {
		t.Fatalf("rule missing:\n%s", got)
	}
}

func TestSealedClosesTheWaysOut(t *testing.T) {
	open := mustProfile(t, Policy{WriteRoots: []string{"/nonexistent-golden/own"}})
	if strings.Contains(open, "process-exec") || strings.Contains(open, "(deny mach-lookup)") {
		t.Fatal("sealed without being asked")
	}
	got := mustProfile(t, Policy{WriteRoots: []string{"/nonexistent-golden/own"}, Sealed: true,
		Programs: []string{"/nonexistent-golden/program"}, Peers: []string{"^own[.][0-9]+$"}, Keychain: KeychainAllow})
	for _, want := range []string{
		"(deny mach-lookup)\n(allow mach-lookup (global-name-regex #\"^own[.][0-9]+$\"))\n",
		"(deny process-exec*)\n(allow process-exec* (literal \"/nonexistent-golden/program\"))\n",
		"(deny signal process-info*)\n(allow signal process-info* (target same-sandbox))\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if _, err := Profile(Policy{Sealed: true, Peers: []string{"a\")(allow default"}}); err == nil {
		t.Error("a pattern that ends the string was taken")
	}
	if _, err := Profile(Policy{Sealed: true, Programs: []string{"relative"}}); err == nil {
		t.Error("a program without its whole path was taken")
	}
}
