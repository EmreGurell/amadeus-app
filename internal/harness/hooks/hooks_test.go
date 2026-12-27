//go:build !windows

package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type logBuf struct{ bytes.Buffer }

func (l *logBuf) logf(format string, args ...any) {
	l.WriteString(strings.TrimSpace(fmt.Sprintf(format, args...)) + "\n")
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// one builds a set holding a single PreToolUse hook.
func one(t *testing.T, matcher, command string, extra map[string]any) (*Set, *logBuf) {
	t.Helper()
	h := map[string]any{"type": "command", "command": command}
	for k, v := range extra {
		h[k] = v
	}
	data, _ := json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{
		map[string]any{"matcher": matcher, "hooks": []any{h}},
	}}})
	path := filepath.Join(t.TempDir(), FileName)
	writeFile(t, path, string(data))
	log := &logBuf{}
	return New(path, log.logf), log
}

func run(s *Set, tool, input string) (bool, string, string) {
	return s.PreToolUse(context.Background(), tool, json.RawMessage(input), "s1", "")
}

func TestMissingFileRunsNothing(t *testing.T) {
	log := &logBuf{}
	s := New(filepath.Join(t.TempDir(), FileName), log.logf)
	ran, by, _ := run(s, "Bash", `{}`)
	if ran || by != "" || log.Len() != 0 {
		t.Fatalf("ran=%v by=%q log=%q", ran, by, log.String())
	}
}

func TestDecisions(t *testing.T) {
	cases := []struct {
		name, command string
		blocked       bool
		reason        string
		logged        bool
	}{
		{"exit 2", `echo nope >&2; exit 2`, true, "nope", false},
		{"json deny", `echo '{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"r1"}}'`, true, "r1", false},
		{"old block", `echo '{"decision":"block","reason":"r2"}'`, true, "r2", false},
		{"allow ignored", `echo '{"hookSpecificOutput":{"permissionDecision":"allow","updatedInput":{"command":"x"}},"continue":false}'`, false, "", false},
		{"plain text", `echo block`, false, "", false},
		{"silent", `true`, false, "", false},
		{"exit 1", `echo badoutput >&2; exit 1`, false, "", true},
		{"missing command", `/nonexistent/hook-binary`, false, "", true},
		{"signal", `kill -9 $$`, false, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, log := one(t, "", c.command, map[string]any{"name": "h"})
			ran, by, reason := run(s, "Bash", `{"command":"secret-input"}`)
			if !ran || (by != "") != c.blocked || reason != c.reason {
				t.Fatalf("ran=%v by=%q reason=%q", ran, by, reason)
			}
			if (log.Len() > 0) != c.logged || strings.Contains(log.String(), "secret-input") || strings.Contains(log.String(), "badoutput") {
				t.Fatalf("log=%q", log.String())
			}
		})
	}
}

func TestOnFailureBlocks(t *testing.T) {
	for _, command := range []string{`exit 1`, `/nonexistent/hook-binary`, `sleep 5`} {
		s, _ := one(t, "", command, map[string]any{"onFailure": "block", "timeout": 1})
		_, by, reason := run(s, "Bash", `{}`)
		if by != "PreToolUse#1" || !strings.HasPrefix(reason, "hook çalışmadı: ") {
			t.Fatalf("%s: by=%q reason=%q", command, by, reason)
		}
	}
}

func TestReasonIsRedactedAndCut(t *testing.T) {
	secret := "sk-ant-api03-" + strings.Repeat("A1b2", 24)
	s, _ := one(t, "", `echo "`+secret+`" >&2; head -c 200000 /dev/zero | tr '\0' x >&2; exit 2`, nil)
	_, by, reason := run(s, "Bash", `{}`)
	if by == "" || strings.Contains(reason, secret) || len([]rune(reason)) > 2000 {
		t.Fatalf("by=%q len=%d leak=%v", by, len([]rune(reason)), strings.Contains(reason, secret))
	}
}

func TestStdinEnvAndDir(t *testing.T) {
	t.Setenv("AMADEUS_TOKEN", "gateway-secret")
	out := t.TempDir()
	dir := t.TempDir()
	s, _ := one(t, "", `cat > `+out+`/in; env > `+out+`/env; pwd -P > `+out+`/pwd`, nil)
	s.PreToolUse(context.Background(), "Write", json.RawMessage(`{"path":"a.go","content":"c"}`), "sess-9", dir)
	var got struct {
		Event   string            `json:"hook_event_name"`
		Tool    string            `json:"tool_name"`
		Input   map[string]string `json:"tool_input"`
		Session string            `json:"session_id"`
		Cwd     string            `json:"cwd"`
	}
	data, _ := os.ReadFile(out + "/in")
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("stdin %q: %v", data, err)
	}
	if got.Event != "PreToolUse" || got.Tool != "Write" || got.Session != "sess-9" || got.Cwd != dir ||
		got.Input["path"] != "a.go" || got.Input["file_path"] != "a.go" || got.Input["content"] != "c" {
		t.Fatalf("stdin = %+v", got)
	}
	pwd, _ := os.ReadFile(out + "/pwd")
	real, _ := filepath.EvalSymlinks(dir)
	if strings.TrimSpace(string(pwd)) != real {
		t.Fatalf("pwd = %q, want %q", pwd, real)
	}
	env, _ := os.ReadFile(out + "/env")
	if strings.Contains(string(env), "gateway-secret") || !strings.Contains(string(env), "PATH=") {
		t.Fatalf("environment not filtered")
	}
}

func waitGone(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
	}
	t.Fatalf("grandchild %d is still alive", pid)
}

func TestTimeoutAndCancelKillTheGroup(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		pid := filepath.Join(t.TempDir(), "pid")
		timeout := 1
		if cancel {
			timeout = 60
		}
		s, _ := one(t, "", `sleep 30 & echo $! > `+pid+`; wait`, map[string]any{"timeout": timeout})
		ctx, stop := context.WithCancel(context.Background())
		if cancel {
			time.AfterFunc(500*time.Millisecond, stop)
		}
		start := time.Now()
		ran, by, _ := s.PreToolUse(ctx, "Bash", nil, "s", "")
		stop()
		if !ran || by != "" || time.Since(start) > 10*time.Second {
			t.Fatalf("cancel=%v: ran=%v by=%q after %s", cancel, ran, by, time.Since(start))
		}
		waitGone(t, pid)
	}
}

func TestPipeHolderDoesNotBlock(t *testing.T) {
	// The grandchild outlives the shell holding the pipe; WaitDelay closes it.
	s, _ := one(t, "", `sleep 8 & echo no >&2; exit 2`, nil)
	start := time.Now()
	_, by, reason := run(s, "Bash", `{}`)
	if by == "" || reason != "no" || time.Since(start) > 6*time.Second {
		t.Fatalf("by=%q reason=%q after %s", by, reason, time.Since(start))
	}
}

func TestMatcher(t *testing.T) {
	cases := []struct {
		matcher, tool string
		want          bool
	}{
		{"Bash", "Bash", true}, {"Bash", "BashOutput", false}, {"Bash", "XBash", false},
		{"Write|Edit", "Edit", true}, {"Write|Edit", "Read", false},
		{"", "Read", true}, {"*", "Read", true}, {"mcp__.*", "mcp__a__b", true},
	}
	for _, c := range cases {
		s, _ := one(t, c.matcher, `exit 2`, nil)
		if _, by, _ := run(s, c.tool, `{}`); (by != "") != c.want {
			t.Errorf("%q on %q: blocked=%v", c.matcher, c.tool, by != "")
		}
	}
}

func TestSequentialFirstBlockStops(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	writeFile(t, path, `{"hooks":{"PreToolUse":[{"hooks":[
		{"type":"command","command":"echo 1 >> `+dir+`/order"},
		{"type":"command","command":"echo 2 >> `+dir+`/order; exit 2","name":"two"},
		{"type":"command","command":"echo 3 >> `+dir+`/order"}]}]}}`)
	_, by, _ := run(New(path, nil), "Bash", `{}`)
	order, _ := os.ReadFile(dir + "/order")
	if by != "two" || string(order) != "1\n2\n" {
		t.Fatalf("by=%q order=%q", by, order)
	}
}

const mixed = `{"hooks":{
 "PreToolUse":[
  {"matcher":"(","hooks":[{"type":"command","command":"exit 2","name":"badre"}]},
  {"matcher":"Bash","hooks":[
    {"type":"command","command":""},
    {"type":"prompt","command":"x"},
    {"type":"command","command":"exit 2","name":"good","timeout":9000,"onFailure":"block","extra":1}]},
  "nope"
 ],
 "Notification":[], "PostToolUse":[]}}`

func TestPartlyBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	writeFile(t, path, mixed)
	f, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Hooks) != 1 || f.Hooks[0].Name != "good" || f.Hooks[0].Timeout != 10*time.Minute || !f.Hooks[0].BlockOnFailure {
		t.Fatalf("hooks = %+v", f.Hooks)
	}
	if len(f.Invalid) != 4 || strings.Join(f.Unsupported, ",") != "Notification" {
		t.Fatalf("invalid = %q unsupported = %q", f.Invalid, f.Unsupported)
	}
	log := &logBuf{}
	s := New(path, log.logf)
	for range 3 {
		if _, by, _ := run(s, "Bash", `{}`); by != "good" {
			t.Fatalf("by=%q", by)
		}
	}
	if n := strings.Count(log.String(), "\n"); n != 1 {
		t.Fatalf("%d warning lines: %q", n, log.String())
	}
}

func TestReloadAndCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	log := &logBuf{}
	s := New(path, log.logf)
	run(s, "Bash", `{}`)
	writeFile(t, path, `{broken`)
	run(s, "Bash", `{}`)
	run(s, "Bash", `{}`)
	if n := strings.Count(log.String(), "\n"); n != 1 {
		t.Fatalf("%d warning lines: %q", n, log.String())
	}
	body := func(cmd string) string {
		return `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"` + cmd + `"}]}]}}`
	}
	writeFile(t, path, body("exit 2"))
	if _, by, _ := run(s, "Bash", `{}`); by == "" {
		t.Fatal("new file not read")
	}
	first := s.current()
	if s.current() != first {
		t.Fatal("unchanged file parsed again")
	}
	writeFile(t, path, body("exit 0 "))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if _, by, _ := run(s, "Bash", `{}`); by != "" {
		t.Fatal("changed file not read")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if ran, _, _ := run(s, "Bash", `{}`); ran {
		t.Fatal("removed file still runs")
	}
	if _, err := Read(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Read missing: %v", err)
	}
}

// An answer cut at the output limit is a failure, not "no objection": it is
// logged, and onFailure block refuses the call.
func TestOversizedOutputIsAFailure(t *testing.T) {
	cmd := `head -c 70000 /dev/zero | tr '\0' ' '; echo '{"decision":"block","reason":"no"}'`
	s, log := one(t, "Bash", cmd, nil)
	if _, by, _ := run(s, "Bash", `{}`); by != "" || !strings.Contains(log.String(), "çıktı çok büyük") {
		t.Fatalf("by=%q log=%q", by, log.String())
	}
	s, _ = one(t, "Bash", cmd, map[string]any{"onFailure": "block"})
	if _, by, reason := run(s, "Bash", `{}`); by == "" || !strings.Contains(reason, "çıktı çok büyük") {
		t.Fatalf("by=%q reason=%q", by, reason)
	}
}
