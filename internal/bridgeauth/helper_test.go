package bridgeauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"amadeus/internal/gwtemp"
)

const testURLArg = `mcp_servers.amadeus.url="http://127.0.0.1:5252"`

// fakeCodex writes a stand-in CLI: `mcp get` exits with code and appends a
// line to calls, so a test can count the probes.
func fakeCodex(t *testing.T, code int) (path, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	path = filepath.Join(dir, "codex")
	script := "#!/bin/sh\necho \"$@\" >> " + calls + "\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, calls
}

func helperArgs(t *testing.T) []string {
	t.Helper()
	return []string{"-c", testURLArg, "-c", "mcp_servers.amadeus." + HelperKey + `="/opt/gw mcp-headers /tmp/x/f"`}
}

func countCalls(t *testing.T, calls string) int {
	t.Helper()
	b, err := os.ReadFile(calls)
	if err != nil {
		return 0
	}
	return len(strings.Split(strings.TrimSpace(string(b)), "\n"))
}

// With a helper in argv the Codex process gets no token at all.
func TestAppendEnvAddsNoTokenForTheHeadersHelper(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	got := AppendEnv([]string{"A=1", EnvName + "=forged"}, helperArgs(t))
	if strings.Join(got, "|") != "A=1" {
		t.Fatalf("env = %v", got)
	}
}

func TestPrepareCodexKeepsTheHelperWhenTheProbeAccepts(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	cli, calls := fakeCodex(t, 0)
	env, args, _ := PrepareCodex(cli, []string{"A=1"}, helperArgs(t))
	if strings.Join(env, "|") != "A=1" {
		t.Fatalf("env = %v", env)
	}
	if !strings.Contains(strings.Join(args, "\x00"), HelperKey) || strings.Contains(strings.Join(args, "\x00"), CodexConfigKey) {
		t.Fatalf("args = %q", args)
	}
	b, _ := os.ReadFile(calls)
	if !strings.Contains(string(b), "mcp get amadeus") {
		t.Fatalf("probe did not run `mcp get amadeus`: %q", b)
	}
}

func TestPrepareCodexFallsBackToTheEnvVariableWhenTheProbeRefuses(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	cli, _ := fakeCodex(t, 1)
	env, args, _ := PrepareCodex(cli, []string{"A=1"}, helperArgs(t))
	if strings.Join(env, "|") != "A=1|"+EnvName+"=tok-5252" {
		t.Fatalf("env = %v", env)
	}
	joined := strings.Join(args, "\x00")
	if strings.Contains(joined, HelperKey) || !strings.Contains(joined, `mcp_servers.amadeus.`+CodexConfigKey+`="`+EnvName+`"`) {
		t.Fatalf("args = %q", args)
	}
	if strings.Contains(joined, "tok-5252") {
		t.Fatal("token on argv")
	}
}

func TestPrepareCodexProbesOncePerCLI(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	cli, calls := fakeCodex(t, 0)
	for i := 0; i < 3; i++ {
		_, _, _ = PrepareCodex(cli, nil, helperArgs(t))
	}
	if n := countCalls(t, calls); n != 1 {
		t.Fatalf("probe ran %d times, want 1", n)
	}
}

func TestPrepareCodexLegacyArgsStillGetTheTokenEnv(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	args := []string{"-c", testURLArg, "-c", `mcp_servers.amadeus.` + CodexConfigKey + `="` + EnvName + `"`}
	cli, calls := fakeCodex(t, 0)
	env, _, _ := PrepareCodex(cli, nil, args)
	if strings.Join(env, "|") != EnvName+"=tok-5252" {
		t.Fatalf("env = %v", env)
	}
	if countCalls(t, calls) != 0 {
		t.Fatal("legacy args must not be probed")
	}
}

func TestCodexAuthArgsUseAHelperAndAPrivateTokenFile(t *testing.T) {
	forget := Register("127.0.0.1:5353", "tok-5353")
	defer forget()
	exe := realExe(t)
	args, cleanup, err := CodexAuthArgs("http://127.0.0.1:5353", exe)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\x00")
	if strings.Contains(joined, "tok-5353") || strings.Contains(joined, CodexConfigKey) {
		t.Fatalf("args = %q", args)
	}
	if len(args) != 2 || args[0] != "-c" {
		t.Fatalf("args = %q", args)
	}
	value, err := strconv.Unquote(strings.TrimPrefix(args[1], "mcp_servers.amadeus."+HelperKey+"="))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(value)
	if len(fields) != 3 || fields[0] != exe || fields[1] != HeadersCommand {
		t.Fatalf("helper command = %q", value)
	}
	file := fields[2]
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	dir, _ := gwtemp.Dir()
	if filepath.Dir(file) != dir {
		t.Fatalf("file %s is outside the private gwtemp dir %s", file, dir)
	}
	var out bytes.Buffer
	if err := RunHeaders([]string{file}, &out); err != nil {
		t.Fatal(err)
	}
	var headers map[string]string
	if err := json.Unmarshal(out.Bytes(), &headers); err != nil || headers["Authorization"] != "Bearer tok-5353" {
		t.Fatalf("helper output %q (%v)", out.String(), err)
	}
	cleanup()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("token file outlived the turn: %v", err)
	}
}

// A path the config string cannot carry (the value is split on whitespace)
// must not produce a broken helper: the old variable route is used instead.
func TestCodexAuthArgsFallBackForAPathWithWhitespace(t *testing.T) {
	forget := Register("127.0.0.1:5454", "tok-5454")
	defer forget()
	for _, exe := range []string{"/opt/with space/gw", `/opt/q"uote/gw`, ""} {
		args, cleanup, err := CodexAuthArgs("http://127.0.0.1:5454", exe)
		if err != nil {
			t.Fatal(err)
		}
		cleanup()
		if len(args) != 2 || args[1] != `mcp_servers.amadeus.`+CodexConfigKey+`="`+EnvName+`"` {
			t.Errorf("exe %q: args = %q", exe, args)
		}
	}
}

func TestRunHeadersRefusesAWrongFileWithoutLeakingTheToken(t *testing.T) {
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose")
	if err := os.WriteFile(loose, []byte("tok-loose"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {filepath.Join(dir, "missing")}, {loose}} {
		var out bytes.Buffer
		err := RunHeaders(args, &out)
		if err == nil {
			t.Errorf("args %v: no error", args)
			continue
		}
		if out.Len() != 0 || strings.Contains(err.Error(), "tok-loose") {
			t.Errorf("args %v: leaked %q / %v", args, out.String(), err)
		}
	}
}

// closeLegacy makes the hook say "the cage is on": the variable route is not
// allowed. The default is restored when the test ends.
func closeLegacy(t *testing.T) {
	t.Helper()
	SetLegacyAllowed(func() bool { return false })
	t.Cleanup(func() { SetLegacyAllowed(nil) })
}

// realExe is an executable file with a whitespace-free path (the helper
// command needs one).
func realExe(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gw")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func noToken(t *testing.T, env, args []string) {
	t.Helper()
	for _, e := range env {
		if strings.HasPrefix(e, EnvName+"=") {
			t.Fatalf("token in the environment: %v", env)
		}
	}
	if strings.Contains(strings.Join(args, "\x00"), "tok-") {
		t.Fatalf("token on argv: %q", args)
	}
}

func TestPrepareCodexRefusesTheLegacyRouteWhileTheCageIsOn(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	closeLegacy(t)
	cli, _ := fakeCodex(t, 1) // the CLI does not know the helper key
	env, args, err := PrepareCodex(cli, []string{"A=1"}, helperArgs(t))
	if !errors.Is(err, ErrLegacyDenied) {
		t.Fatalf("err = %v", err)
	}
	noToken(t, env, args)
}

func TestPrepareCodexRefusesAnUnfinishedProbeWhileTheCageIsOn(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	closeLegacy(t)
	old := probeTimeout
	probeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { probeTimeout = old })
	path := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env, args, err := PrepareCodex(path, nil, helperArgs(t))
	if !errors.Is(err, ErrLegacyDenied) {
		t.Fatalf("err = %v", err)
	}
	noToken(t, env, args)
	probeMu.Lock()
	defer probeMu.Unlock()
	for k := range probeCache {
		if strings.HasPrefix(k, path) {
			t.Fatalf("unfinished probe was cached: %s", k)
		}
	}
}

func TestPrepareCodexKeepsTheHelperWhileTheCageIsOn(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	closeLegacy(t)
	cli, _ := fakeCodex(t, 0)
	env, args, err := PrepareCodex(cli, []string{"A=1"}, helperArgs(t))
	if err != nil {
		t.Fatal(err)
	}
	noToken(t, env, args)
	if !strings.Contains(strings.Join(args, "\x00"), HelperKey) {
		t.Fatalf("args = %q", args)
	}
}

func TestCodexAuthArgsRefuseAWhitespacePathWhileTheCageIsOn(t *testing.T) {
	forget := Register("127.0.0.1:5454", "tok-5454")
	defer forget()
	closeLegacy(t)
	for _, exe := range []string{"/opt/with space/gw", `/opt/q"uote/gw`, ""} {
		args, cleanup, err := CodexAuthArgs("http://127.0.0.1:5454", exe)
		cleanup()
		if !errors.Is(err, ErrLegacyDenied) || len(args) != 0 {
			t.Errorf("exe %q: args = %q, err = %v", exe, args, err)
		}
	}
}

func TestCodexAuthArgsCheckTheHelperBinaryExists(t *testing.T) {
	forget := Register("127.0.0.1:5555", "tok-5555")
	defer forget()
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := []string{filepath.Join(dir, "missing"), plain, dir}

	// Cage off: the old route is an acceptable compatibility fallback.
	for _, exe := range bad {
		args, cleanup, err := CodexAuthArgs("http://127.0.0.1:5555", exe)
		cleanup()
		if err != nil || len(args) != 2 || !strings.Contains(args[1], CodexConfigKey) {
			t.Errorf("open, exe %q: args = %q, err = %v", exe, args, err)
		}
	}
	// Cage on: no turn.
	closeLegacy(t)
	for _, exe := range bad {
		_, cleanup, err := CodexAuthArgs("http://127.0.0.1:5555", exe)
		cleanup()
		if !errors.Is(err, ErrLegacyDenied) {
			t.Errorf("closed, exe %q: err = %v", exe, err)
		}
	}
	// A good binary works either way.
	args, cleanup, err := CodexAuthArgs("http://127.0.0.1:5555", realExe(t))
	if err != nil || len(args) != 2 || !strings.Contains(args[1], HelperKey) {
		t.Fatalf("args = %q, err = %v", args, err)
	}
	cleanup()
}

func TestLegacyDeniedMessageIsPlainTurkish(t *testing.T) {
	want := "Güvenlik kafesi açıkken bu Codex sürümü güvenli biçimde bağlanamıyor. Codex'i güncelle ya da Ayarlar → Güvenlik'ten kafesi kapat."
	if ErrLegacyDenied.Error() != want {
		t.Fatalf("message = %q", ErrLegacyDenied.Error())
	}
}

// A bare command name ("codex") used to give an empty cache key, so the probe
// ran on every turn. It is resolved through the PATH the CLI will get.
func TestProbeCacheKeyResolvesABareCommandThroughTheGivenPath(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	a, callsA := fakeCodex(t, 0)
	b, callsB := fakeCodex(t, 1)
	envA := []string{"PATH=" + filepath.Dir(a)}
	envB := []string{"PATH=" + filepath.Dir(b)}
	for i := 0; i < 3; i++ {
		if _, args, err := PrepareCodex("codex", envA, helperArgs(t)); err != nil || !strings.Contains(strings.Join(args, "\x00"), HelperKey) {
			t.Fatalf("A: args = %q, err = %v", args, err)
		}
		if _, args, err := PrepareCodex("codex", envB, helperArgs(t)); err != nil || strings.Contains(strings.Join(args, "\x00"), HelperKey) {
			t.Fatalf("B: args = %q, err = %v", args, err)
		}
	}
	if n := countCalls(t, callsA); n != 1 {
		t.Errorf("A probed %d times, want 1", n)
	}
	if n := countCalls(t, callsB); n != 1 {
		t.Errorf("B probed %d times, want 1", n)
	}
}

func TestProbeOfAnUnresolvableCommandCountsAsUnfinished(t *testing.T) {
	forget := Register("127.0.0.1:5252", "tok-5252")
	defer forget()
	env := []string{"PATH=" + t.TempDir()}
	// Cage off: this turn falls back, as for any probe that did not run.
	e, args, err := PrepareCodex("codex-not-here", env, helperArgs(t))
	if err != nil || !strings.Contains(strings.Join(e, "|"), EnvName+"=tok-5252") || strings.Contains(strings.Join(args, "\x00"), HelperKey) {
		t.Fatalf("open: env = %v, args = %q, err = %v", e, args, err)
	}
	closeLegacy(t)
	e, args, err = PrepareCodex("codex-not-here", env, helperArgs(t))
	if !errors.Is(err, ErrLegacyDenied) {
		t.Fatalf("closed: err = %v", err)
	}
	noToken(t, e, args)
}
