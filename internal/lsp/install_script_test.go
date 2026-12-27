//go:build unix

package lsp

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// installEnv runs deploy/local/install-lsp.sh against a temporary target with a
// fake go, npm and node (no network, no real install).
type installEnv struct {
	t      *testing.T
	script string
	bin    string
	top    string // holds target and everything around it
	target string
}

func newInstallEnv(t *testing.T) *installEnv {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(file), "..", "..", "deploy", "local", "install-lsp.sh")
	if _, err := os.Stat(script); err != nil {
		t.Skip("no install script here")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &installEnv{t: t, script: script, top: top, bin: filepath.Join(top, "bin"), target: filepath.Join(top, "lsp")}
	put := func(path, body string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// go and node live in versioned directories; PATH holds links to them, the
	// way Homebrew does it.
	put(filepath.Join(top, "cellar", "go-1.2.3", "go"), "#!/bin/sh\nmkdir -p \"$GOBIN\"\nprintf '#!/bin/sh\\n' > \"$GOBIN/gopls\"\nchmod +x \"$GOBIN/gopls\"\n")
	put(filepath.Join(top, "cellar", "node-9.9.9", "node"), "#!/bin/sh\n")
	put(filepath.Join(e.bin, "npm"), `#!/bin/sh
prefix=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then prefix="$2"; shift; fi
  shift
done
mkdir -p "$prefix/node_modules/typescript-language-server/lib" "$prefix/node_modules/typescript/lib"
: > "$prefix/node_modules/typescript-language-server/lib/cli.mjs"
: > "$prefix/node_modules/typescript/lib/tsserver.js"
`)
	for name, to := range map[string]string{"go": "../cellar/go-1.2.3/go", "node": "../cellar/node-9.9.9/node"} {
		if err := os.Symlink(to, filepath.Join(e.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *installEnv) run() (string, error) {
	cmd := exec.Command("/bin/sh", e.script, e.target)
	cmd.Env = []string{"PATH=" + e.bin + ":/usr/bin:/bin", "HOME=" + e.top, "TMPDIR=" + e.top}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *installEnv) mkdir(rel string) string {
	e.t.Helper()
	p := filepath.Join(e.top, rel)
	if err := os.MkdirAll(p, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestInstallWritesTheLinkOfGoAndNodeNotWhatItPointsTo(t *testing.T) {
	e := newInstallEnv(t)
	if out, err := e.run(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(e.target, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	if m.Go.Go != filepath.Join(e.bin, "go") || m.TypeScript.Node != filepath.Join(e.bin, "node") {
		t.Fatalf("the manifest holds a resolved path (an upgrade would remove it): %s", data)
	}
	for _, p := range []string{m.Go.Gopls, m.TypeScript.Server, m.TypeScript.Tsserver} {
		if _, err := os.Stat(p); err != nil || !strings.HasPrefix(p, filepath.Join(e.target, "versions")) {
			t.Errorf("%s: %v", p, err)
		}
	}
	kids, _ := os.ReadDir(e.target)
	for _, k := range kids {
		if strings.HasPrefix(k.Name(), ".manifest") {
			t.Errorf("a temporary file was left: %s", k.Name())
		}
	}
}

func TestInstallRefusesLinksInTheTarget(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(e *installEnv) (victim string)
	}{
		{"target", func(e *installEnv) string {
			v := e.mkdir("elsewhere")
			_ = os.Symlink(v, e.target)
			return v
		}},
		{"versions", func(e *installEnv) string {
			v := e.mkdir("elsewhere")
			e.mkdir("lsp")
			_ = os.Symlink(v, filepath.Join(e.target, "versions"))
			return v
		}},
		{"manifest.json", func(e *installEnv) string {
			e.mkdir("lsp")
			v := filepath.Join(e.top, "victim.json")
			_ = os.WriteFile(v, []byte("KEEP"), 0o644)
			_ = os.Symlink(v, filepath.Join(e.target, "manifest.json"))
			return v
		}},
		{".manifest.json.new", func(e *installEnv) string {
			e.mkdir("lsp")
			v := filepath.Join(e.top, "victim.json")
			_ = os.WriteFile(v, []byte("KEEP"), 0o644)
			_ = os.Symlink(v, filepath.Join(e.target, ".manifest.json.new"))
			return v
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newInstallEnv(t)
			victim := c.setup(e)
			out, err := e.run()
			if err == nil || !strings.Contains(out, "sembolik bağ") {
				t.Fatalf("a link was accepted: %v\n%s", err, out)
			}
			if st, err := os.Stat(victim); err == nil && st.IsDir() {
				if kids, _ := os.ReadDir(victim); len(kids) != 0 {
					t.Fatalf("the install wrote through the link into %s", victim)
				}
			} else if data, _ := os.ReadFile(victim); string(data) != "KEEP" {
				t.Fatalf("the file behind the link was changed: %q", data)
			}
		})
	}
}

func TestInstallOnlyPrunesRealStampDirectories(t *testing.T) {
	e := newInstallEnv(t)
	versions := e.mkdir("lsp/versions")
	for _, name := range []string{"20200101000001", "20200101000002", "20200101000003"} {
		if err := os.MkdirAll(filepath.Join(versions, name, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside := e.mkdir("outside")
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Not 14 digits, not digits, a link with a stamp's name, a file with one.
	e.mkdir("lsp/versions/notes")
	e.mkdir("lsp/versions/2020010100000")
	e.mkdir("lsp/versions/20200101000000x")
	if err := os.Symlink(outside, filepath.Join(versions, "20190101000000")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(versions, "20180101000000"), []byte("f"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := e.run(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	exists := func(name string) bool {
		_, err := os.Lstat(filepath.Join(versions, name))
		return err == nil
	}
	for _, name := range []string{"notes", "2020010100000", "20200101000000x", "20190101000000", "20180101000000"} {
		if !exists(name) {
			t.Errorf("%s is not a stamp directory and was removed", name)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("the pruning followed a link: %v", err)
	}
	for _, name := range []string{"20200101000001", "20200101000002"} {
		if exists(name) {
			t.Errorf("%s is old and should be pruned", name)
		}
	}
	if !exists("20200101000003") {
		t.Error("the previous install must stay")
	}
}
