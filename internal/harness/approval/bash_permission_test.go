package approval

// H5.1b acceptance: a standing Bash permission is matched against the program
// and action the command really runs (parsed argv, wrappers unwrapped, `-c`
// scripts re-parsed), and only where that can be proven. Nothing here is ever
// run; the commands are only classified.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// grantedGate is a gate in ask mode whose allowlist holds grants, rooted at
// root (the session's workdir).
func grantedGate(t *testing.T, root string, grants ...string) *Gate {
	t.Helper()
	list, err := LoadAllowlist(filepath.Join(t.TempDir(), "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		if err := list.Grant("", g, g); err != nil {
			t.Fatal(err)
		}
	}
	return NewGate(&recordingAsker{decision: DecisionDeny}, WithAllowlist(list), WithWorkdir(root))
}

func asksWith(t *testing.T, g *Gate, args map[string]string) (Request, bool) {
	t.Helper()
	return g.WouldAsk(bashArgsCall(t, args))
}

// Acceptance 1.
func TestH51bChainNeedsEveryCommandAndNoAlwaysForRm(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	req := Classify(bashCall(t, "ls && rm -rf x"))
	if want := []string{"Bash:ls", "Bash:rm"}; !reflect.DeepEqual(req.Signatures, want) {
		t.Fatalf("signatures = %q, want %q", req.Signatures, want)
	}
	if !OnceOnly(req) {
		t.Fatal(`"always" offered for a chain holding rm: Bash:rm would cover every rm`)
	}
	g := grantedGate(t, root, "Bash:ls")
	if _, asks := asksWith(t, g, map[string]string{"command": "ls"}); asks {
		t.Fatal("setup: Bash:ls does not cover ls")
	}
	if _, asks := asksWith(t, g, map[string]string{"command": "ls && rm -rf x"}); !asks {
		t.Fatal("Bash:ls alone let `ls && rm -rf x` through")
	}
}

// Acceptance 2: none of these is covered by the grants listed with it.
func TestH51bStandingPermissionLeaksAreClosed(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	cases := []struct {
		grants   []string
		commands []string
	}{
		{[]string{"Bash:git", "Bash:git status", "Bash:git push", "Bash:git fetch"}, []string{
			"git -C d push", "git -c core.sshCommand=x fetch", "git --git-dir=x status",
			"git --work-tree=x status", "git --exec-path=x status", "git --config-env=a=b status",
			"git push --receive-pack=x", "git fetch --upload-pack=x",
		}},
		{[]string{"Bash:bash", "Bash:sh", "Bash:rm"}, []string{"bash -c 'rm -rf build'", "sh -c 'rm f'", "bash script.sh"}},
		{[]string{"Bash:env", "Bash:rm"}, []string{"env X=1 rm f", "env -i ls", "env -S 'ls -la'"}},
		{[]string{"Bash:sudo", "Bash:sudo rm", "Bash:rm", "Bash:doas"}, []string{"sudo rm f", "doas rm f", "sudo ls"}},
		{[]string{"Bash:ls", "Bash:xargs", "Bash:xargs rm"}, []string{"ls | xargs rm", "xargs rm"}},
		{[]string{"Bash:find", "Bash:rm"}, []string{"find . -delete", `find . -exec rm {} \;`, "find . -execdir rm {} +", "find . -ok rm {} ;", "find . -fprint out"}},
		{[]string{"Bash:timeout", "Bash:rm"}, []string{"timeout 5 rm f"}},
		{[]string{"Bash:rm", "Bash:/bin/rm"}, []string{"/bin/rm f", "rm f", "rm -rf build", `"rm" f`, `r\m f`}},
		{[]string{"Bash:ls", "Bash:rm"}, []string{"PATH=/x ls", "ls; rm f", "ls $(rm f)", "ls\nrm f", "ls `rm f`", "env PATH=/x ls", "env LD_PRELOAD=x ls"}},
		{[]string{"Bash:python3", "Bash:node", "Bash:perl"}, []string{"python3 -c 'print(1)'", "node -e 'x'", "perl -e 'x'", "ls | python3"}},
		{[]string{"Bash:eval", "Bash:exec", "Bash:source", "Bash:.", "Bash:ls"}, []string{"eval ls", "exec ls", "source x.sh", ". x.sh"}},
		{[]string{"Bash:docker run", "Bash:docker exec", "Bash:kubectl exec"}, []string{"docker run alpine", "docker exec c ls", "kubectl exec p -- ls"}},
		{[]string{"Bash:rg", "Bash:tar"}, []string{"rg --pre x foo", "tar -xf a.tar --to-command=x", "tar --checkpoint-action=exec=x -cf a.tar ."}},
		{[]string{"Bash:awk", "Bash:sed"}, []string{`awk 'BEGIN{system("x")}'`, "sed 'e ls' f", "sed s/a/b/e f"}},
		{[]string{"Bash:make", "Bash:make test", "Bash:go", "Bash:go build", "Bash:npm", "Bash:npm test"}, []string{"make -C d test", "go -C d build", "npm --prefix d test"}},
		{[]string{"Bash:ssh"}, []string{"ssh host ls"}},
		{[]string{"Bash:chmod", "Bash:kill", "Bash:dd"}, []string{"chmod 644 f", "kill 1", "dd if=a of=b"}},
	}
	for _, c := range cases {
		g := grantedGate(t, root, c.grants...)
		for _, command := range c.commands {
			t.Run(command, func(t *testing.T) {
				req, asks := asksWith(t, g, map[string]string{"command": command})
				if !asks {
					t.Fatalf("%q ran unasked under %q (signatures %q)", command, c.grants, req.Signatures)
				}
				if !OnceOnly(req) {
					t.Fatalf(`%q: "always" offered, signatures %q`, command, req.Signatures)
				}
			})
		}
	}
}

// Acceptance 3: legitimate use keeps working.
func TestH51bLegitimateUseStillPasses(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	g := grantedGate(t, root, "Bash:go test", "Bash:git status", "Bash:cd sub")
	for _, command := range []string{
		"go test ./...",
		"env GOFLAGS=-count=1 go test ./...",
		"timeout 60 go test ./...",
		"nice go test ./...",
		"nohup go test ./...",
		"command go test ./...",
		"bash -c 'go test ./...'",
		`sh -c "go test ./..."`,
		"go test ./... 2>&1",
		"go test ./... >/dev/null",
		"go test ./... 2>/dev/null",
		"go test ./... &>/dev/null",
		"go test ./... >/dev/null 2>&1",
		"cd sub && go test ./...",
		"git status",
		"git status --short",
		"git --no-pager status",
	} {
		t.Run(command, func(t *testing.T) {
			req, asks := asksWith(t, g, map[string]string{"command": command})
			if asks {
				t.Fatalf("%q asks under Bash:go test / Bash:git status (signatures %q)", command, req.Signatures)
			}
		})
	}
	req := Classify(bashCall(t, "env GOFLAGS=-count=1 go test ./..."))
	if want := []string{"Bash:go test"}; !reflect.DeepEqual(req.Signatures, want) {
		t.Fatalf("signatures = %q, want %q", req.Signatures, want)
	}
	if OnceOnly(req) {
		t.Fatal(`"always" not offered for a wrapped go test`)
	}
	// A workdir inside the root is no reason to ask.
	if _, asks := asksWith(t, g, map[string]string{"command": "go test ./...", "workdir": "sub"}); asks {
		t.Fatal("go test in workdir sub asks")
	}
}

// Acceptance 4: -c recursion.
func TestH51bShellDashCRecursion(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	g := grantedGate(t, root, "Bash:go test", "Bash:ls", "Bash:bash", "Bash:sh")
	nested := `bash -c "sh -c 'go test ./...'"`
	req, asks := asksWith(t, g, map[string]string{"command": nested})
	if asks {
		t.Fatalf("%q asks (signatures %q)", nested, req.Signatures)
	}
	if want := []string{"Bash:go test"}; !reflect.DeepEqual(req.Signatures, want) {
		t.Fatalf("signatures = %q, want %q", req.Signatures, want)
	}
	// Eight unwrapping steps are allowed, the ninth is not.
	eight := strings.Repeat("nice ", 7) + "bash -c 'go test ./...'"
	if _, asks := asksWith(t, g, map[string]string{"command": eight}); asks {
		t.Fatalf("%q asks: eight steps are within the limit", eight)
	}
	nine := strings.Repeat("nice ", 8) + "bash -c 'go test ./...'"
	if req, asks := asksWith(t, g, map[string]string{"command": nine}); !asks || !OnceOnly(req) {
		t.Fatalf("%q: past the depth limit must be once-only", nine)
	}
	for _, command := range []string{
		`bash -c "go test $X"`,
		"bash -c 'go test ./...' extra",
		"bash -l -c 'ls'",
		"bash -i -c 'ls'",
		"bash -s",
		"bash",
		"sh x.sh",
		"bash -c",
		"bash -c 'ls; rm f'",
		"bash -c 'ls $(rm f)'",
	} {
		t.Run(command, func(t *testing.T) {
			req, asks := asksWith(t, g, map[string]string{"command": command})
			if !asks || !OnceOnly(req) {
				t.Fatalf("%q: asks=%v once=%v, want a once-only card", command, asks, OnceOnly(req))
			}
		})
	}
}

// Acceptance 5: N11.
func TestH51bCdChainAndWorkdirOutsideTheRoot(t *testing.T) {
	root := symlinkStartWorkspace(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	grants := []string{"Bash:cd x/link", "Bash:cd ..", "Bash:cd out", "Bash:cd sub", "Bash:ls", "Bash:go test", "Bash:echo"}
	g := grantedGate(t, root, grants...)
	for _, args := range []map[string]string{
		{"command": "cd x/link && cd .. && ls"},
		{"command": "cd out && ls"},
		{"command": "cd .. && ls"},
		{"command": "cd /etc && ls"},
		{"command": "cd && ls"},
		{"command": "cd - && ls"},
		{"command": "cd $HOME && ls"},
		{"command": "cd ~ && ls"},
		{"command": "pushd x && ls"},
		{"command": "popd && ls"},
		{"command": "bash -c 'cd .. && ls'"},
		{"command": "go test ./...", "workdir": "out"},
		{"command": "cd .. && ls", "workdir": "x/link"},
	} {
		t.Run(args["command"]+"@"+args["workdir"], func(t *testing.T) {
			if _, asks := asksWith(t, g, args); !asks {
				t.Fatalf("%v ran unasked", args)
			}
			if !RiskyIn(args["command"], root, args["workdir"]) {
				t.Fatalf("%v is not risky in auto_risky", args)
			}
		})
	}
	// Inside the root a literal cd is as before.
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, asks := asksWith(t, g, map[string]string{"command": "cd sub && ls"}); asks {
		t.Fatal("cd sub && ls asks although sub is inside the root")
	}
}

// Acceptance 6: the blocklist sees through wrappers and -c.
func TestH51bBlocklistThroughWrappersAndDashC(t *testing.T) {
	for _, command := range []string{
		"env rm -rf /",
		"bash -c 'rm -rf ~'",
		"sh -c 'rm -rf /'",
		"nice sudo rm -rf /",
		"env reboot",
		"bash -c reboot",
		"sh -c 'go build && reboot'",
		"nohup reboot",
		"timeout 5 shutdown -h now",
		"command reboot",
		"builtin eval reboot",
		"eval reboot",
		"xargs reboot",
		"env X=1 nice -n 5 reboot",
		`bash -c "sh -c 'reboot'"`,
		"sudo -u root reboot",
		"doas reboot",
		"find . -exec reboot \\;",
		"bash -c 'git push --force'",
	} {
		t.Run(command, func(t *testing.T) {
			if _, blocked := Blocked(command); !blocked {
				t.Fatalf("%q is not blocked", command)
			}
		})
	}
	for _, command := range []string{"echo reboot", "bash -c 'echo reboot'", "env X=reboot ls", "echo 'rm -rf /'"} {
		if reason, blocked := Blocked(command); blocked {
			t.Errorf("%q blocked (%s)", command, reason)
		}
	}
}

// Acceptance 7: a command that cannot be analyzed opens a card, once only.
func TestH51bUnanalyzableIsOnceOnly(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	g := grantedGate(t, root, "Bash:echo", "Bash:cat")
	for _, command := range []string{"echo 'unterminated", "cat <<EOF\nunclosed", "echo $((ls) )"} {
		req, asks := asksWith(t, g, map[string]string{"command": command})
		if !asks || !OnceOnly(req) {
			t.Fatalf("%q: asks=%v once=%v", command, asks, OnceOnly(req))
		}
	}
}

// auto_risky sees through the same wrappers (decision 9: only tighter).
func TestH51bAutoRiskySeesThroughWrappers(t *testing.T) {
	root, _ := riskyTestWorkspace(t)
	for _, command := range []string{
		"nohup rm x", "stdbuf -oL rm x", "doas ls", "su -c ls", "PATH=/x ls", "LD_PRELOAD=x ls",
		"find . -delete", "find . -name x -exec grep y {} +", "python3 -c 'print(1)'", "ls | sh",
		"docker run alpine", "kubectl exec p -- ls", "rg --pre x y", "tar -xf a.tar --to-command=x",
	} {
		t.Run(command, func(t *testing.T) {
			if !Risky(command, root) {
				t.Fatalf("%q is not risky", command)
			}
		})
	}
	for _, command := range []string{"go test ./...", "ls -la", "find . -name '*.go'", "git status", "python3 x.py"} {
		if Risky(command, root) {
			t.Errorf("%q became risky", command)
		}
	}
}
