package approval

import (
	"os"
	"path/filepath"
	"testing"
)

// Keep the outside fixture out of the independently allowed temporary roots.
func riskyTestWorkspace(t *testing.T) (string, string) {
	t.Helper()
	parent, err := os.MkdirTemp(".", ".risky-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	parent, err = filepath.Abs(parent)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "workspace")
	for _, dir := range []string{filepath.Join(root, "sub", "nested"), filepath.Join(parent, "outside")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root, filepath.Join(parent, "outside")
}

func TestRiskyShellDirectoryScopes(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	cases := []struct {
		command string
		risky   bool
	}{
		{`echo "$(cd sub)" > ../outside`, true},
		{`echo $(cd sub) > ../outside`, true},
		{`cd sub | cat; echo data > ../outside`, true},
		{`cat | cd sub; echo data > ../outside`, true},
		{`cd sub | echo data > ../outside`, true},
		{`(cd sub); echo data > ../outside`, true},
		{"echo `cd sub` > ../outside", true},
		{`cd sub && echo x > out.txt`, false},
		{`cd sub; echo x > out.txt`, false},
		{`cd .. && echo x > f`, true},
		{`echo "$(cd sub)" > out.txt; echo x > root.txt`, false},
		{`echo "$(cd sub; echo x > out.txt)" > root.txt`, false},
		{`echo "$(cd sub; echo x > ../../outside)"`, true},
		{`(cd sub && echo x > out.txt); echo x > root.txt`, false},
		{`(cd sub && echo x > ../../outside); echo x > root.txt`, true},
		{`cd sub && (cd nested; echo x > out.txt); echo x > ../root.txt`, false},
		{`cd sub | cat; echo x > root.txt`, false},
		{`cd sub | cd sub; echo x > root.txt`, false},
		{"cd sub |\ncat; echo x > root.txt", false},
		{"cd sub |\ncat; echo x > ../outside", true},
		{"cd sub &&\necho x > out.txt", false},
		{"echo `cd sub; echo x > out.txt` > root.txt", false},
		{`cat <<EOF > root.txt
$(cd sub; echo x > out.txt)
EOF
echo x > ../outside`, true},
		{`cd -; echo x > out.txt`, true},
		{`cd "$NEXT"; echo x > out.txt`, true},
		{`cd $(pwd); echo x > out.txt`, true},
		{`cd ''`, true},
		{`cd '$NEXT/..'`, true},
		{`cd '*/..'`, true},
		{`cd missing && echo x > out.txt`, true},
		{`cd sub > log; echo x > out.txt`, true},
		{`cd`, true},
		{`pushd sub; echo x > out.txt`, true},
		{`popd; echo x > out.txt`, true},
		{`cd sub & echo x > out.txt`, true},
	}
	for _, test := range cases {
		t.Run(test.command, func(t *testing.T) {
			if got := Risky(test.command, root); got != test.risky {
				t.Errorf("Risky = %v, want %v", got, test.risky)
			}
		})
	}
}

func TestRiskyShellMultilineBlocklist(t *testing.T) {
	if _, blocked := Blocked("echo \"$(printf ok &&\n reboot)\""); !blocked {
		t.Error("multiline command substitution must preserve executable blocklist checks")
	}
}

func TestRiskySymlinkWriteTargets(t *testing.T) {
	root, outside := riskyTestWorkspace(t)
	outsideFile := filepath.Join(outside, "existing.txt")
	if err := os.WriteFile(outsideFile, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"escape":   outside,
		"inside":   filepath.Join(root, "sub"),
		"existing": outsideFile,
		"dangling": filepath.Join(outside, "missing.txt"),
		"loop":     filepath.Join(root, "loop"),
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		command string
		risky   bool
	}{
		{`echo data > escape/file`, true},
		{`cp local escape/file`, true},
		{`echo data > escape/new/deep/file`, true},
		{`echo data > escape/../file`, true},
		{`cp local escape/new/deep/file`, true},
		{`echo data > existing`, true},
		{`echo data > dangling`, true},
		{`echo data > loop/file`, true},
		{`echo data > file/child`, true},
		{`echo data > inside/file`, false},
		{`cp local inside/new/deep/file`, false},
		{`echo data > new/deep/file`, false},
	}
	for _, test := range cases {
		t.Run(test.command, func(t *testing.T) {
			if got := Risky(test.command, root); got != test.risky {
				t.Errorf("Risky = %v, want %v", got, test.risky)
			}
		})
	}
	alias := filepath.Join(filepath.Dir(root), "workspace-link")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if Risky(`echo data > inside/file`, alias) {
		t.Error("a symlink-resolved workdir must remain writable")
	}
}

func TestRiskyUnresolvableWriteTarget(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	if _, err := os.Stat(filepath.Join(locked, "file")); !os.IsPermission(err) {
		t.Skip("this platform does not enforce directory permissions for the test user")
	}
	if !Risky(`echo data > locked/file`, root) {
		t.Error("unresolvable targets must ask")
	}
}

func TestRiskyResolvedTemporaryRoots(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	tmp, err := os.MkdirTemp("/tmp", "risky-approved-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	realTmp, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{tmp, realTmp, t.TempDir()} {
		if Risky(`echo data > "`+filepath.Join(dir, "new", "file")+`"`, root) {
			t.Errorf("temporary root alias must be writable: %q", dir)
		}
	}
}

func TestRiskyMoveSources(t *testing.T) {
	root, outside := riskyTestWorkspace(t)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		command string
		risky   bool
	}{
		{`mv ../outside.txt ./inside.txt`, true},
		{`mv local ../outside.txt ./dest`, true},
		{`mv -t ./dest ../outside.txt`, true},
		{`mv --target-directory=./dest ../outside.txt`, true},
		{`mv -- ../outside.txt ./inside.txt`, true},
		{`mv escape/file ./inside.txt`, true},
		{`mv *.txt ./dest`, true},
		{`mv '$VAR' ./dest`, true},
		{`mv local ./inside.txt`, false},
		{`mv -n local ./inside.txt`, false},
		{`mv -- local ./inside.txt`, false},
		{`mv -t ./dest local other`, false},
		{`mv --target-directory=./dest local other`, false},
		{`cp ../outside.txt ./inside.txt`, false},
		{`cp *.txt ./dest`, false},
		{`cp escape/file ./inside.txt`, false},
	}
	for _, test := range cases {
		t.Run(test.command, func(t *testing.T) {
			if got := Risky(test.command, root); got != test.risky {
				t.Errorf("Risky = %v, want %v", got, test.risky)
			}
		})
	}
	if Risky(`mv "`+filepath.Join(t.TempDir(), "source")+`" ./inside.txt`, root) {
		t.Error("moving from an allowed temporary root must automate")
	}
}
