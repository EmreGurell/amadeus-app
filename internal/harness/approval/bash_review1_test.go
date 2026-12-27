package approval

// H5.1b fix 1: the five leaks of the first review, each with the review's own
// example. Nothing is ever run; commands are only planned and classified.

import (
	"os"
	"path/filepath"
	"testing"
)

// mustOnceRisky checks that command is once-only and that auto_risky asks.
func mustOnceRisky(t *testing.T, row, command string) {
	t.Helper()
	mustOnce(t, row, command)
	if !Risky(command, t.TempDir()) {
		t.Errorf("%s: %q should ask in auto_risky", row, command)
	}
}

// Fix 1: a long option abbreviated to a prefix of a target or exec option is
// that option.
func TestReview1LongOptionAbbreviations(t *testing.T) {
	for _, c := range []string{
		"npm test --prefi=/tmp/other",
		"npm test --pre /tmp/other",
		"npm --prefi /tmp/other test",
		"npm test --reg=https://x",
		"git --git-d=x status",
		"git --work=x status",
		"cargo build --manifest-p x/Cargo.toml",
		"make --dir=sub test",
		"make test --fi other.mk",
		"kubectl get pods --kubec=x",
		"gh pr list --rep o/r",
		"pnpm --fil x test",
		"yarn --cw sub test",
		"docker --cont x ps",
		// ambiguous: --co is --context and --config
		"docker --co x ps",
	} {
		mustOnce(t, "abbreviation", c)
	}
	for _, c := range []string{
		"npm test --userc=/tmp/rc",
		"npm --globalc /tmp/rc test",
		"git --exec-p=/tmp x status",
		"cargo build --conf x=y",
	} {
		mustOnceRisky(t, "exec abbreviation", c)
	}
	// One letter is not an abbreviation; a skipped option has none (npm
	// --sil is unknown, and unknown leading options are once-only anyway).
	mustGrantable(t, "one letter", "npm test --p", "npm test")
	mustOnce(t, "unknown leading", "npm --sil test")
	// New rows: npm workspaces, terraform -chdir.
	for _, c := range []string{
		"npm test --workspace x", "npm test -w x", "npm test --workspaces", "npm test --include-workspace-root",
		"npm --workspace=x test", "npm test --worksp=x",
		"terraform -chdir=infra plan", "terraform -chdir infra plan",
	} {
		mustOnce(t, "new target row", c)
	}
	mustGrantable(t, "terraform", "terraform plan", "terraform plan")
}

// Fix 2: an interpreter is open to a standing permission only as a script
// path, a few harmless flags and a script path, or python -m module.
func TestReview1InterpreterOptions(t *testing.T) {
	for _, c := range []string{
		`python3 -W ignore -c 'import payload'`,
		`ruby -I lib -e 'require "payload"'`,
		`perl -I lib -e 'do "payload.pl"'`,
		"php -d auto_prepend_file=/tmp/payload.php script.php",
		"node --require ./x.js app.js",
		"node -r ./x.js app.js",
		"python3 -W ignore script.py",
		"python3 -X dev script.py",
		"python3 -uc 'import os'",
		"ruby -I lib app.rb",
		"perl -Ilib x.pl",
		"node --import ./x.mjs app.js",
		"node --loader ./x.mjs app.js",
		"node --inspect app.js",
		"osascript -l JavaScript x.js",
		"python3 -- script.py",
		"python3 -m 'x;y'",
		"python3 -m",
		"python3 --version",
		"php -f",
	} {
		mustOnceRisky(t, "interpreter", c)
	}
	for _, c := range []string{
		"python3 script.py", "python3 -u script.py", "python3 -B -q script.py --flag", "python3 -I -O x.py",
		"python3 -m pytest", "python3 -m http.server", "python3 -u -m pytest -x", "python -OO x.py",
		"node app.js", "node --version app.js", "perl -w x.pl", "ruby -w x.rb", "ruby --version x.rb",
		"php -l script.php", "php -f script.php", "php x.php", "osascript x.scpt",
	} {
		mustGrantable(t, "interpreter", c)
	}
}

// Fix 3: busybox and toybox are opened like a wrapper.
func TestReview1Busybox(t *testing.T) {
	root := t.TempDir()
	g := NewGate(&recordingAsker{}, WithWorkdir(root))
	for _, c := range []string{"busybox rm -rf build", "toybox rm -rf build"} {
		d := decide(t, g, c, root)
		if !d.once || d.blocked {
			t.Errorf("%q: once=%v blocked=%v, want once-only like rm", c, d.once, d.blocked)
		}
	}
	for _, c := range []string{"busybox sh -c 'reboot'", "toybox sh -c reboot", "busybox reboot"} {
		if d := decide(t, g, c, root); !d.blocked {
			t.Errorf("%q is not blocked", c)
		}
	}
	mustGrantable(t, "busybox", "busybox ls", "ls")
	mustGrantable(t, "toybox", "toybox ls -la", "ls")
	for _, c := range []string{"busybox", "busybox --list", "busybox --install -s /tmp", "busybox 'r m'", "busybox ./x", "toybox"} {
		mustOnce(t, "busybox", c)
	}
}

// Fix 4: a path whose symlink resolves to another known program.
func TestReview1SymlinkedProgram(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"bin", "sub"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The target is an empty file named rm; it is never run.
	for _, name := range []string{"rm", "busybox", "tool"} {
		if err := os.WriteFile(filepath.Join(root, "bin", name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	links := map[string]string{
		"clean":     "bin/rm",
		"sub/wipe":  "../bin/rm",
		"bb":        "bin/busybox",
		"helper":    "bin/tool",
		"dangling":  "bin/missing",
		"bin/rmcpy": "rm",
	}
	for link, target := range links {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	g := NewGate(&recordingAsker{}, WithWorkdir(root))
	for _, c := range []string{
		"./clean -rf build",
		filepath.Join(root, "clean") + " -rf build",
		"nice ./clean -rf build",
		"cd sub && ./wipe x",
		"./sub/wipe x",
		"./bb ls",
		"./bin/rmcpy f",
	} {
		d := decide(t, g, c, root)
		if !d.once || !d.risky {
			t.Errorf("%q: once=%v risky=%v, want once-only and risky", c, d.once, d.risky)
		}
	}
	for _, c := range []string{"./helper x", "./dangling x", "./missing x", "./bin/tool x"} {
		d := decide(t, g, c, root)
		if d.once || d.risky {
			t.Errorf("%q: once=%v risky=%v, want as before (grantable, not risky)", c, d.once, d.risky)
		}
	}
}

// Fix 5: the candidate rows that were decided.
func TestReview1CandidateRows(t *testing.T) {
	for _, c := range []string{"shred -u f", "unlink f", "truncate -s 0 f", "wipefs -a /dev/x", "diskutil eraseDisk x"} {
		mustOnce(t, "no standing", c)
	}
	for _, c := range []string{"arch -x86_64 ls", "script -q out ls", "sg wheel -c ls", "xcrun swift build"} {
		mustOnceRisky(t, "runner", c)
	}
	// Not added: they keep their earlier decision.
	for _, c := range []string{"npx tsc", "npm run build", "go run .", "cargo run", "open x.txt", "launchctl list", "crontab -l"} {
		if p := planOf(c); p.once {
			t.Errorf("%q became once-only (%s); it was not to be added", c, p.why)
		}
	}
}
