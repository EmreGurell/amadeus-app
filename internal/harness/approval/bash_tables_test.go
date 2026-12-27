package approval

// Every row of the H5.1b tables (bash_tables.go) has a matching and a
// non-matching example here. Nothing is ever run; commands are only planned.

import (
	"reflect"
	"strings"
	"testing"
)

func planOf(command string) bashPlan { return planBash(command, "", "") }

// mustOnce / mustGrantable check one example; sig, when given, is the
// signature list a grantable example must produce.
func mustOnce(t *testing.T, row, command string) {
	t.Helper()
	if p := planOf(command); !p.once {
		t.Errorf("%s: %q should be once-only (signatures %q)", row, command, p.signatures)
	}
}

func mustGrantable(t *testing.T, row, command string, sig ...string) {
	t.Helper()
	p := planOf(command)
	if p.once {
		t.Errorf("%s: %q should be grantable, once-only because %s", row, command, p.why)
		return
	}
	if len(sig) > 0 && !reflect.DeepEqual(p.signatures, sig) {
		t.Errorf("%s: %q signatures %q, want %q", row, command, p.signatures, sig)
	}
}

func TestWrapperRows(t *testing.T) {
	examples := map[string]struct {
		match   string // opened: the inner command's signature, grantable
		nomatch string // not opened: once-only
	}{
		"env":     {"env X=1 go test ./...", "env -i go test ./..."},
		"command": {"command go test ./...", "command -p go test ./..."},
		"builtin": {"builtin echo hi", "builtin -x echo"},
		"nice":    {"nice -n 10 go test ./...", "nice -x go test ./..."},
		"nohup":   {"nohup go test ./...", "nohup -x go test ./..."},
		// `time` first in a command is a keyword to the parser and stays
		// once-only (as in H5.1a); the row is for time reached as a word.
		"time":    {"nice time -p go test ./...", "nice time -o out go test ./..."},
		"timeout": {"timeout 60 go test ./...", "timeout soon go test ./..."},
		"stdbuf":  {"stdbuf -oL go test ./...", "stdbuf -x go test ./..."},
		"busybox": {"busybox ls", "busybox --list"},
		"toybox":  {"toybox ls", "toybox --help ls"},
	}
	if len(examples) != len(wrapperRules) {
		t.Fatalf("%d examples for %d wrapper rows", len(examples), len(wrapperRules))
	}
	for _, row := range wrapperRules {
		ex, ok := examples[row.name]
		if !ok {
			t.Fatalf("no example for wrapper %q", row.name)
		}
		if row.why == "" {
			t.Errorf("wrapper %q has no reason", row.name)
		}
		want := "go test"
		switch row.name {
		case "builtin":
			want = "echo hi"
		case "busybox", "toybox":
			want = "ls"
		}
		mustGrantable(t, row.name, ex.match, want)
		mustOnce(t, row.name, ex.nomatch)
	}
	// The time keyword wraps a pipeline in the parse tree: once-only.
	mustOnce(t, "time keyword", "time go test ./...")
	// command -v is a query: the signature is command itself.
	mustGrantable(t, "command -v", "command -v go", "command")
	// A wrapper alone is its own command.
	mustGrantable(t, "env alone", "env", "env")
	// timeout's other known flags.
	for _, c := range []string{"timeout -s KILL 5 ls", "timeout --signal=TERM 5s ls", "timeout -k 1 5 ls", "timeout --preserve-status 5 ls"} {
		mustGrantable(t, "timeout", c, "ls")
	}
	mustOnce(t, "timeout", "timeout 5")
	// busybox/toybox: the applet is the command (rm stays once-only), alone
	// or with a non-plain applet it is once-only.
	mustOnce(t, "busybox rm", "busybox rm -rf build")
	for _, c := range []string{"busybox", "busybox ./x", "busybox 'r m'", "toybox"} {
		mustOnce(t, "busybox", c)
	}
}

func TestPrivilegeRows(t *testing.T) {
	examples := map[string]struct{ match, sig, nomatch string }{
		"sudo": {"sudo rm f", "sudo rm", "echo sudo"},
		"doas": {"doas ls", "doas ls", "echo doas"},
		"su":   {"su -c ls", "su", "echo su"},
	}
	if len(examples) != len(privilegeRules) {
		t.Fatalf("%d examples for %d privilege rows", len(examples), len(privilegeRules))
	}
	for _, row := range privilegeRules {
		ex := examples[row.name]
		p := planOf(ex.match)
		if !p.once || !reflect.DeepEqual(p.signatures, []string{ex.sig}) {
			t.Errorf("%s: %q once=%v signatures %q, want once and %q", row.name, ex.match, p.once, p.signatures, ex.sig)
		}
		mustGrantable(t, row.name, ex.nomatch)
		if !Risky(ex.match, t.TempDir()) {
			t.Errorf("%s: %q is not risky", row.name, ex.match)
		}
	}
	// sudo -u root rm: the value is skipped, the inner command still shows.
	if p := planOf("sudo -u root rm f"); !reflect.DeepEqual(p.signatures, []string{"sudo rm"}) {
		t.Errorf("sudo -u root rm f: %q", p.signatures)
	}
}

func TestShellRows(t *testing.T) {
	for name := range reparsedShells {
		mustGrantable(t, name, name+" -c 'go test ./...'", "go test")
		mustOnce(t, name, name+" script.sh")
		mustOnce(t, name, name+" -c 'go test $X'")
	}
	for name := range otherShells {
		mustOnce(t, name, name+" -c 'ls'")
		mustGrantable(t, name, "echo "+name)
	}
}

// H5.1b fix 2: the shell names the second review found missing.
func TestShellNamesFix2(t *testing.T) {
	if !reparsedShells["ash"] {
		t.Errorf("ash is not a re-parsed shell")
	}
	for _, name := range []string{"fish", "csh", "tcsh", "mksh", "hush", "rbash", "rksh", "pwsh", "powershell", "elvish", "nu", "xonsh", "yash", "oksh", "posh"} {
		if !otherShells[name] {
			t.Errorf("%s is not a once-only shell", name)
		}
		mustOnce(t, name, name+" -c 'ls'")
		mustOnce(t, name, "busybox "+name+" -c ls")
		mustGrantable(t, name, "echo "+name)
		if !Risky(name+" -c ls", t.TempDir()) {
			t.Errorf("%s -c ls is not risky", name)
		}
	}
	mustGrantable(t, "ash", "ash -c 'go test ./...'", "go test")
	mustOnce(t, "ash", "ash x.sh")
	mustOnce(t, "ash", "ash -c 'go test $X'")
}

// H5.1b fix 2: a global install acts on the machine, not the project.
func TestGlobalInstallTargets(t *testing.T) {
	for _, c := range []string{
		"npm install --location=global lodash", "npm install --location global lodash", "npm install -g x",
		"npm i --global x", "npm install --glob x", "npm install --loc=global x", "npm --global install x",
		"pnpm add -g x", "pnpm add --global x", "pnpm -g add x",
		"yarn global add x", "yarn --silent global add x", "yarn global remove x",
	} {
		mustOnce(t, "global", c)
	}
	for _, c := range []string{"npm install lodash", "npm install --save-dev x", "pnpm add x", "yarn add x", "echo global"} {
		mustGrantable(t, "local", c)
	}
}

func TestReinterpretRows(t *testing.T) {
	examples := map[string]struct{ match, nomatch string }{
		"eval":        {"eval ls", "echo eval"},
		"exec":        {"exec ls", "echo exec"},
		"source":      {"source x.sh", "echo source"},
		".":           {". x.sh", "echo ."},
		"xargs":       {"xargs rm", "echo xargs"},
		"watch":       {"watch ls", "echo watch"},
		"parallel":    {"parallel rm ::: a", "echo parallel"},
		"ssh":         {"ssh host ls", "scp a b"},
		"runner":      {"setsid ls", "echo setsid"},
		"find":        {"find . -delete", "find . -name x"},
		"rg":          {"rg --pre x foo", "rg --pre-glob x foo"},
		"interpreter": {"python3 -c x", "python3 x.py"},
		"awk":         {`awk 'BEGIN{system("x")}'`, "awk '{print $1}' f"},
		"sed":         {"sed s/a/b/e f", "sed s/e/x/ f"},
		"tar":         {"tar -xf a.tar --to-command=x", "tar -xf a.tar"},
		"git exec":    {"git fetch --upload-pack=x", "git fetch origin"},
		"container":   {"docker run alpine", "docker ps"},
	}
	if len(examples) != len(reinterpretRules) {
		t.Fatalf("%d examples for %d re-interpreter rows", len(examples), len(reinterpretRules))
	}
	root := t.TempDir()
	for _, row := range reinterpretRules {
		ex, ok := examples[row.name]
		if !ok {
			t.Fatalf("no example for %q", row.name)
		}
		if row.why == "" {
			t.Errorf("%q has no reason", row.name)
		}
		args := strings.Fields(strings.NewReplacer("'", "", `"`, "").Replace(ex.match))
		if !row.matches(args) {
			t.Errorf("%s: rule does not match %q", row.name, ex.match)
		}
		if !Risky(ex.match, root) {
			t.Errorf("%s: %q is not risky", row.name, ex.match)
		}
		if _, hit := reinterprets(strings.Fields(strings.NewReplacer("'", "", `"`, "").Replace(ex.nomatch))); hit {
			t.Errorf("%s: %q matches a re-interpreter row", row.name, ex.nomatch)
		}
		// The quoted awk/sed programs are not plain enough to be grantable
		// anyway; the rest must be once-only because of the row.
		if !strings.ContainsAny(ex.match, "{(") {
			mustOnce(t, row.name, ex.match)
		}
	}
	for _, c := range []string{
		"find . -exec rm {} ;", "find . -execdir rm {} +", "find . -ok rm {} ;", "find . -okdir rm {} ;",
		"find . -fprint out", "find . -fprint0 out", "find . -fprintf out x", "find . -fls out",
		"node -e x", "node --eval x", "node -p x", "perl -e x", "perl -E x", "ruby -e x", "php -r x", "osascript -e x",
		"python3", "python3 -", "python -c x", "sed 'e ls' f", "sed '1e ls' f", "sed /x/e f", "sed -e s/a/b/ -e 'e ls' f",
		"sed -f script.sed f", "tar -I x -cf a.tar .", "tar -F x -cf a.tar .", "tar --use-compress-program=x -cf a.tar .",
		"tar --info-script=x -cf a.tar .", "tar --rsh-command=x -cf h:a .", "tar --checkpoint-action=exec=x -cf a.tar .",
		"git push --receive-pack=x", "git clone -u x repo", "git archive --exec=x --remote=r HEAD",
		"docker exec c ls", "docker compose run app ls", "podman run x", "kubectl exec p -- ls", "kubectl run p --image=x",
		"kubectl debug p", "flock f ls", "chroot / ls", "unshare ls", "nsenter -t 1 ls", "ionice ls", "chrt 1 ls",
		"taskset 1 ls", "caffeinate ls", "awk -f prog.awk f", "gawk -f p f",
		"arch -x86_64 ls", "script -q out ls", "sg wheel -c ls", "xcrun swift build",
		// interpreters: anything but harmless flags and a script path (fix 1)
		"python3 -W ignore -c x", "python3 -W ignore x.py", "ruby -I lib -e x", "perl -I lib -e x",
		"php -d auto_prepend_file=p x.php", "node --require ./x.js app.js", "node -r ./x.js app.js",
		"node --inspect app.js", "osascript -l JavaScript x.js", "python3 -m", "php -f",
	} {
		mustOnce(t, "re-interpreter", c)
	}
	for _, c := range []string{
		"node a.js", "perl x.pl", "ruby x.rb", "php x.php", "osascript x.scpt", "python3 -m http.server",
		"sed -n 1,5p f", "sed s/a/b/g f", "tar -czf a.tar src", "git add -u", "kubectl get pods", "docker compose up -d",
		"python3 -u -B x.py", "python3 -u -m pytest", "perl -w x.pl", "ruby -w x.rb", "php -l x.php", "php -f x.php",
	} {
		mustGrantable(t, "not a re-interpreter", c)
	}
}

func TestSedScriptReader(t *testing.T) {
	for script, want := range map[string]bool{
		"s/a/b/": false, "s/e/x/": false, "s|a|b|g": false, "1,5p": false, "/x/d": false, "y/abc/xyz/": false,
		"s/a/b/w out": false, `s/a\/e/b/`: false, "$!N": false, "1~2d": false,
		"e": true, "e ls": true, "1e ls": true, "/x/e": true, "s/a/b/e": true, "s/a/b/ge": true, "s/a/b/;e ls": true,
		"#comment": true, "s/a": true, "k": true,
	} {
		if got := sedScriptExecutes(script); got != want {
			t.Errorf("sedScriptExecutes(%q) = %v, want %v", script, got, want)
		}
	}
}

func TestNoStandingRows(t *testing.T) {
	examples := map[string]string{
		"rm": "rm f", "rmdir": "rmdir d", "dd": "dd if=a of=b", "mkfs": "mkfs.ext4 x", "chmod": "chmod 644 f",
		"chown": "chown me f", "chgrp": "chgrp g f", "kill": "kill 1", "pkill": "pkill x", "killall": "killall x",
		"shutdown": "shutdown -h now", "reboot": "reboot", "halt": "halt", "poweroff": "poweroff",
		"shred": "shred -u f", "unlink": "unlink f", "truncate": "truncate -s 0 f", "wipefs": "wipefs -a /dev/x",
		"diskutil": "diskutil list",
	}
	if len(examples) != len(noStandingRules) {
		t.Fatalf("%d examples for %d rows", len(examples), len(noStandingRules))
	}
	for _, row := range noStandingRules {
		ex, ok := examples[row.name]
		if !ok {
			t.Fatalf("no example for %q", row.name)
		}
		mustOnce(t, row.name, ex)
		mustGrantable(t, row.name, "echo "+row.name)
	}
	// A path to one of them is once-only too, and keeps its own signature.
	if p := planOf("/bin/rm f"); !p.once || !reflect.DeepEqual(p.signatures, []string{"/bin/rm f"}) {
		t.Errorf("/bin/rm f: %+v", p)
	}
	// A quoted name is judged by its value.
	mustOnce(t, "quoted rm", `"rm" f`)
}

func TestOptionTableRows(t *testing.T) {
	for _, table := range optionTables {
		prog := table.program
		sub := "build"
		mustGrantable(t, prog, prog+" "+sub, prog+" "+sub)
		for _, o := range table.options {
			if o.why == "" {
				t.Errorf("%s %s has no reason", prog, o.name)
			}
			command := prog + " " + o.name
			if o.value {
				command += " v"
			}
			command += " " + sub
			if o.target {
				mustOnce(t, prog+" "+o.name, command)
			} else {
				mustGrantable(t, prog+" "+o.name, command, prog+" "+sub)
			}
			if o.exec && !Risky(command, t.TempDir()) {
				t.Errorf("%s %s injects configuration and must ask in auto_risky", prog, o.name)
			}
		}
		if table.leading {
			mustOnce(t, prog+" unknown option", prog+" --no-such-option "+sub)
		}
		if table.anywhere {
			for _, o := range table.options {
				if !o.target {
					continue
				}
				command := prog + " " + sub + " " + o.name
				if o.value {
					command += " v"
				}
				mustOnce(t, prog+" "+o.name+" after the subcommand", command)
			}
		}
	}
	// Attached and = forms.
	for _, c := range []string{"git --git-dir=x status", "git -Cdir status", "make -Csub test", "npm --prefix=d test", "terraform -chdir=x plan"} {
		mustOnce(t, "attached", c)
	}
	// A long target or exec option abbreviated to two letters or more is the
	// option (an ambiguous prefix too); exec ones ask in auto_risky. Skipped
	// options have no abbreviation.
	for _, table := range optionTables {
		for _, o := range table.options {
			if !(o.target || o.exec) || !strings.HasPrefix(o.name, "--") || len(o.name) < 5 {
				continue
			}
			short := o.name[:len(o.name)-1]
			command := table.program + " " + short + "=v build"
			if !table.leading && !table.anywhere {
				command = table.program + " " + short + " v build"
			}
			mustOnce(t, table.program+" "+short, command)
			if o.exec && !Risky(command, t.TempDir()) {
				t.Errorf("%s: abbreviated exec option must ask in auto_risky", command)
			}
		}
	}
	mustOnce(t, "ambiguous", "docker --co x ps")
	mustGrantable(t, "one letter", "npm test --p", "npm test")
	mustOnce(t, "skipped option has no abbreviation", "npm --sil test")
	// Without a table the second word is the verb, as before.
	mustGrantable(t, "no table", "ls -la", "ls")
	mustGrantable(t, "no table", "cat notes.md", "cat")
}

func TestSteeringVariableRows(t *testing.T) {
	root := t.TempDir()
	for _, v := range steeringVariables {
		name := v.name
		if v.prefix {
			name += "X"
		}
		if v.why == "" {
			t.Errorf("%s has no reason", v.name)
		}
		mustOnce(t, v.name, "env "+name+"=v ls")
		if !Risky(name+"=v ls", root) {
			t.Errorf("%s=v ls is not risky", name)
		}
		mustGrantable(t, v.name, "env SAFE_"+name+"=v ls", "ls")
	}
	mustGrantable(t, "GOFLAGS", "env GOFLAGS=-count=1 go test ./...", "go test")
	mustOnce(t, "GOFLAGS", "env GOFLAGS=-toolexec=x go test ./...")
}

func TestUnwrapDepthLimit(t *testing.T) {
	ok := strings.Repeat("nice ", maxUnwrap) + "ls"
	mustGrantable(t, "depth", ok, "ls")
	mustOnce(t, "depth", strings.Repeat("nice ", maxUnwrap+1)+"ls")
}
