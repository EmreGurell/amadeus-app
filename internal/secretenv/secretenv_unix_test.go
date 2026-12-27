//go:build unix

package secretenv

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// fakeProc is an injectable process: a map environment and a recorded exec.
type fakeProc struct {
	env      map[string]string
	order    []string
	execs    int
	execPath string
	execArgv []string
	execEnv  []string
	execErr  error
	logs     []string
	exits    []int
	pipeErr  error
	exeErr   error
	// readEnd is kept so tests can read what the parent wrote.
	readEnd *os.File
}

func newProc(entries ...string) *fakeProc {
	p := &fakeProc{env: map[string]string{}}
	for _, e := range entries {
		k, v, _ := strings.Cut(e, "=")
		p.env[k] = v
		p.order = append(p.order, k)
	}
	return p
}

func (p *fakeProc) deps() deps {
	return deps{
		environ: func() []string {
			var out []string
			for _, k := range p.order {
				if v, ok := p.env[k]; ok {
					out = append(out, k+"="+v)
				}
			}
			return out
		},
		setenv: func(k, v string) error {
			if _, ok := p.env[k]; !ok {
				p.order = append(p.order, k)
			}
			p.env[k] = v
			return nil
		},
		unsetenv: func(k string) error { delete(p.env, k); return nil },
		executable: func() (string, error) {
			if p.exeErr != nil {
				return "", p.exeErr
			}
			return "/fake/gateway", nil
		},
		args: []string{"gateway", "-addr", "127.0.0.1:1"},
		exec: func(path string, argv, env []string) error {
			p.execs++
			p.execPath, p.execArgv, p.execEnv = path, argv, env
			return p.execErr
		},
		pipe: func() (*os.File, *os.File, error) {
			if p.pipeErr != nil {
				return nil, nil, p.pipeErr
			}
			r, w, err := os.Pipe()
			p.readEnd = r
			return r, w, err
		},
		openFD: func(fd int) *os.File { return p.readEnd },
		logf:   func(f string, a ...any) { p.logs = append(p.logs, fmt.Sprintf(f, a...)) },
		exit:   func(code int) { p.exits = append(p.exits, code) },
	}
}

func envHas(env []string, prefix string) bool {
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			return true
		}
	}
	return false
}

func TestNoSecretsNoExec(t *testing.T) {
	p := newProc("PATH=/usr/bin", "HOME=/h", "OPENAI_API_KEY=user-key")
	run(p.deps())
	if p.execs != 0 {
		t.Fatalf("exec called %d times with no Amadeus secret in the environment", p.execs)
	}
	if len(p.logs) != 0 {
		t.Fatalf("unexpected log lines: %v", p.logs)
	}
}

func TestReexecWithCleanEnvironment(t *testing.T) {
	p := newProc("PATH=/usr/bin", "AMADEUS_GATEWAY_TOKEN=fake-gw", "AMADEUS_TASKS_TOKEN=fake-tasks", "OPENAI_API_KEY=user-key", "AMADEUS_GATEWAY_URL=http://x")
	run(p.deps())
	if p.execs != 1 {
		t.Fatalf("exec count = %d, want 1", p.execs)
	}
	if p.execPath != "/fake/gateway" || strings.Join(p.execArgv, " ") != "gateway -addr 127.0.0.1:1" {
		t.Fatalf("exec target = %q %v", p.execPath, p.execArgv)
	}
	for _, e := range p.execEnv {
		if strings.Contains(e, "fake-gw") || strings.Contains(e, "fake-tasks") {
			t.Fatalf("secret value left in the new environment: names only expected")
		}
	}
	if !envHas(p.execEnv, "PATH=") || !envHas(p.execEnv, "OPENAI_API_KEY=") || !envHas(p.execEnv, "AMADEUS_GATEWAY_URL=") {
		t.Fatalf("non-secret variables must survive: %v", names(p.execEnv))
	}
	if !envHas(p.execEnv, EnvFD+"=") {
		t.Fatalf("%s missing from the new environment", EnvFD)
	}
	// What the parent wrote is readable from the read end and holds both.
	data := make([]byte, 4096)
	n, _ := p.readEnd.Read(data)
	got := string(data[:n])
	if !strings.Contains(got, "AMADEUS_GATEWAY_TOKEN=fake-gw") || !strings.Contains(got, "AMADEUS_TASKS_TOKEN=fake-tasks") {
		t.Fatalf("payload does not carry both secrets (%d bytes)", n)
	}
	for _, l := range p.logs {
		if strings.Contains(l, "fake-") || strings.Contains(l, "AMADEUS_GATEWAY_TOKEN") {
			t.Fatalf("log line leaks a name or value: %q", l)
		}
	}
}

func names(env []string) []string {
	var out []string
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		out = append(out, k)
	}
	return out
}

func TestChildRestoresIntoProcessEnvironmentOnly(t *testing.T) {
	// Parent step builds the payload, then the "child" reads it.
	parent := newProc("AMADEUS_GATEWAY_TOKEN=fake-gw", "AMADEUS_TASKS_TOKEN=fake-tasks")
	run(parent.deps())
	if parent.execs != 1 {
		t.Fatal("parent did not exec")
	}
	child := newProc("PATH=/usr/bin", EnvFD+"=7")
	child.readEnd = parent.readEnd
	run(child.deps())
	if child.execs != 0 {
		t.Fatal("child must never exec again")
	}
	if child.env["AMADEUS_GATEWAY_TOKEN"] != "fake-gw" || child.env["AMADEUS_TASKS_TOKEN"] != "fake-tasks" {
		t.Fatal("secrets not restored into the process environment")
	}
	if _, ok := child.env[EnvFD]; ok {
		t.Fatalf("%s must be removed from the process environment", EnvFD)
	}
}

// A marker that arrives together with a secret did not come from our own
// re-exec (that one removes every secret from the environment): the launcher
// or another process planted it. It is dropped and the normal re-exec runs, so
// the secret still leaves the startup environment, and the next process finds
// a marker with no secret beside it.
func TestForgedMarkerWithASecretStillReexecs(t *testing.T) {
	p := newProc("AMADEUS_GATEWAY_TOKEN=fake-gw", EnvFD+"=9", "PATH=/usr/bin")
	run(p.deps())
	if p.execs != 1 {
		t.Fatalf("exec count = %d, want 1", p.execs)
	}
	if len(p.exits) != 0 {
		t.Fatalf("exits = %v", p.exits)
	}
	for _, e := range p.execEnv {
		if strings.Contains(e, "fake-gw") {
			t.Fatal("secret value left in the new environment")
		}
	}
	marker := 0
	for _, e := range p.execEnv {
		if strings.HasPrefix(e, EnvFD+"=") {
			marker++
			if e == EnvFD+"=9" {
				t.Fatal("the forged marker value was passed on")
			}
		}
	}
	if marker != 1 {
		t.Fatalf("%d markers in the new environment, want exactly our own", marker)
	}
	data := make([]byte, 4096)
	n, _ := p.readEnd.Read(data)
	if !strings.Contains(string(data[:n]), "AMADEUS_GATEWAY_TOKEN=fake-gw") {
		t.Fatal("the secret did not travel through the pipe")
	}
}

// A real transfer (marker, no secret in the environment) that cannot be read
// must stop the process: running on without the secrets would mean a gateway
// with no token that looks healthy.
func TestFailedTransferIsFatal(t *testing.T) {
	cases := map[string]func(p *fakeProc, d *deps){
		"bad descriptor number": func(p *fakeProc, d *deps) { p.env[EnvFD] = "x" },
		"descriptor closed":     func(p *fakeProc, d *deps) { d.openFD = func(int) *os.File { return nil } },
		"empty payload": func(p *fakeProc, d *deps) {
			r, w, _ := os.Pipe()
			_ = w.Close()
			d.openFD = func(int) *os.File { return r }
		},
		"garbled payload": func(p *fakeProc, d *deps) {
			r, w, _ := os.Pipe()
			_, _ = w.WriteString("no-equals-sign\x00")
			_ = w.Close()
			d.openFD = func(int) *os.File { return r }
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := newProc("PATH=/usr/bin", EnvFD+"=7")
			d := p.deps()
			mutate(p, &d)
			run(d)
			if len(p.exits) != 1 || p.exits[0] == 0 {
				t.Fatalf("exits = %v, want one non-zero exit", p.exits)
			}
			if p.execs != 0 {
				t.Fatal("must not exec")
			}
			if _, ok := p.env[EnvFD]; ok {
				t.Fatal("marker must be dropped")
			}
			joined := strings.Join(p.logs, "\n")
			if joined == "" || strings.Contains(joined, "fake") {
				t.Fatalf("logs = %q", joined)
			}
		})
	}
}

func TestOversizedPayloadKeepsOldBehaviour(t *testing.T) {
	p := newProc("AMADEUS_GATEWAY_TOKEN=" + strings.Repeat("a", MaxPayload+10))
	run(p.deps())
	if p.execs != 0 {
		t.Fatal("oversized secrets must not trigger a re-exec")
	}
	if len(p.logs) != 1 {
		t.Fatalf("want exactly one log line, got %v", p.logs)
	}
	if strings.Contains(p.logs[0], "AMADEUS_GATEWAY_TOKEN") || strings.Contains(p.logs[0], "aaaa") {
		t.Fatalf("log leaks: %q", p.logs[0])
	}
}

func TestExecFailureContinues(t *testing.T) {
	p := newProc("AMADEUS_GATEWAY_TOKEN=fake-gw")
	p.execErr = errors.New("permission denied")
	run(p.deps())
	if p.env["AMADEUS_GATEWAY_TOKEN"] != "fake-gw" {
		t.Fatal("a failed exec must leave this process's environment untouched")
	}
	if len(p.logs) != 1 || strings.Contains(p.logs[0], "fake-gw") {
		t.Fatalf("logs = %v", p.logs)
	}
}

func TestPipeAndExecutableFailuresContinue(t *testing.T) {
	for name, mutate := range map[string]func(*fakeProc){
		"pipe":       func(p *fakeProc) { p.pipeErr = errors.New("emfile") },
		"executable": func(p *fakeProc) { p.exeErr = errors.New("no path") },
	} {
		t.Run(name, func(t *testing.T) {
			p := newProc("AMADEUS_GATEWAY_TOKEN=fake-gw")
			mutate(p)
			run(p.deps())
			if p.execs != 0 || len(p.logs) != 1 {
				t.Fatalf("execs=%d logs=%v", p.execs, p.logs)
			}
		})
	}
}

func TestKillSwitch(t *testing.T) {
	p := newProc("AMADEUS_GATEWAY_TOKEN=fake-gw", EnvReexec+"=0")
	run(p.deps())
	if p.execs != 0 {
		t.Fatal("AMADEUS_SECRET_REEXEC=0 must disable the re-exec")
	}
}

func TestControlNamesAreNotCarriedAsSecrets(t *testing.T) {
	// They say SECRET in their names; carrying them would loop or leak the switch.
	p := newProc(EnvReexec+"=1", "AMADEUS_GATEWAY_TOKEN=fake-gw")
	run(p.deps())
	if p.execs != 1 {
		t.Fatal("expected one exec")
	}
	if !envHas(p.execEnv, EnvReexec+"=") {
		t.Fatalf("%s should stay a plain variable", EnvReexec)
	}
}

func TestUserProviderKeysAreOutOfScope(t *testing.T) {
	p := newProc("OPENAI_API_KEY=k", "ANTHROPIC_API_KEY=k", "GITHUB_TOKEN=t")
	run(p.deps())
	if p.execs != 0 {
		t.Fatal("user provider keys are not Amadeus secrets")
	}
}
