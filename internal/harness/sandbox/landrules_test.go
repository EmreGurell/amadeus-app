//go:build !windows

package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

// opened answers what the grants give p, the way the kernel adds them up.
func opened(grants []landGrant, p string) (read, write bool) {
	for _, g := range grants {
		if under(p, g.Path) {
			read, write = read || g.Read, write || g.Write
		}
	}
	return read, write
}

func TestLandGrants(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(rel string) string { return filepath.Join(base, rel) }
	for _, f := range []string{"state/accounts/key", "state/harness/chats.db", "state/harness/work/mine/a.txt", "state/harness/work/other/b.txt", "project/src/main.go", "project/protected/conf", "home/.amadeus/secrets/k", "home/.amadeus/ws/f", "home/.cache/x", "home/notes"} {
		if err := os.MkdirAll(filepath.Dir(at(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(at("state/accounts"), at("project/link")); err != nil {
		t.Fatal(err)
	}
	spec, err := landlockSpec(Policy{
		Home:       []string{at("home")},
		WriteRoots: []string{at("project"), at("home/.amadeus/ws"), at("state/harness/work/mine")},
		Rules: []Rule{
			{DenyWrite, Subpath, at("state/harness")}, {DenyRead, Subpath, at("state/harness")},
			{AllowWrite, Subpath, at("state/harness/work/mine")}, {AllowRead, Subpath, at("state/harness/work/mine")},
			{DenyWrite, Regex, `/[.]git/hooks`}, {DenyWrite, Literal, at("project")},
		},
		ProtectWrite: []string{at("project/protected")},
		ProtectAll:   []string{at("state/accounts")},
	})
	if err != nil {
		t.Fatal(err)
	}
	grants := landGrants(spec.Rules)
	for rel, want := range map[string][2]bool{
		"state/accounts/key":             {false, false},
		"project/link":                   {true, false}, // the link's own place gives nothing of its target
		"state/harness/chats.db":         {false, false},
		"state/harness/work/mine/new":    {true, true},
		"state/harness/work/other/b.txt": {false, false},
		"project/src/new.go":             {true, true},
		"project/protected/conf":         {true, false},
		"home/.amadeus/secrets/k":        {false, false},
		"home/.amadeus/ws/f":             {true, true},
		"home/.cache/x":                  {true, true},
		"home/notes":                     {true, false},
	} {
		if r, w := opened(grants, at(rel)); r != want[0] || w != want[1] {
			t.Errorf("%s: read %v write %v, want %v", rel, r, w, want)
		}
	}
	for _, g := range grants {
		if g.Path == at("project/link") {
			t.Error("a link was granted")
		}
	}
	if r, w := opened(grants, "/usr/bin/env"); !r || w {
		t.Errorf("/usr/bin/env: read %v write %v", r, w)
	}
}

func TestLandlockSpecRefuses(t *testing.T) {
	if _, err := landlockSpec(Policy{DenyNetwork: true, LocalNetwork: true}); err == nil {
		t.Error("a list of sites was accepted")
	}
	if _, err := landlockSpec(Policy{WriteRoots: []string{"relative"}}); err == nil {
		t.Error("a relative root was accepted")
	}
}
