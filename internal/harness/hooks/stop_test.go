//go:build !windows

package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

func stopSet(t *testing.T, content string) *Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return New(path, nil)
}

func stopHook(commands ...string) string {
	var hooks []string
	for _, c := range commands {
		quoted, _ := json.Marshal(c)
		hooks = append(hooks, `{"type":"command","command":`+string(quoted)+`}`)
	}
	return `{"hooks":{"Stop":[{"hooks":[` + strings.Join(hooks, ",") + `]}]}}`
}

func TestStopLoad(t *testing.T) {
	set := stopSet(t, `{"hooks":{"Stop":[
		{"matcher":"(","hooks":[{"type":"command","command":"true","onFailure":"block"}]},
		{"hooks":[{"type":"command","name":"test","command":"true","timeout":9999}]}]}}`)
	file, err := Read(set.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Hooks) != 2 || len(file.Invalid) != 0 || len(file.Unsupported) != 0 {
		t.Fatalf("file %+v", file)
	}
	first, second := file.Hooks[0], file.Hooks[1]
	if first.Name != "Stop#1" || first.Event != EventStop || first.Matcher != "" || first.Timeout != 2*time.Minute || first.BlockOnFailure {
		t.Fatalf("first %+v", first)
	}
	if second.Name != "test" || second.Timeout != 10*time.Minute {
		t.Fatalf("second %+v", second)
	}
	if !set.HasStop() {
		t.Fatal("HasStop")
	}
	if stopSet(t, `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"true"}]}]}}`).HasStop() {
		t.Fatal("HasStop without Stop")
	}
}

func TestStopDecision(t *testing.T) {
	long := strings.Repeat("x", 12000)
	noReason := `Hook "Stop#1" çalışmadı (sebep verilmedi); tur bitti sayıldı.`
	for name, tc := range map[string]struct {
		command, reason string
		again           bool
		warning         string
	}{
		"ok":                 {command: "exit 0"},
		"plain":              {command: "echo devam et"},
		"continue":           {command: `echo '{"continue":false,"reason":"x"}'`},
		"deny":               {command: `echo '{"hookSpecificOutput":{"permissionDecision":"deny"}}'`},
		"exit2":              {command: "echo kırmızı >&2; exit 2", again: true, reason: "kırmızı"},
		"block":              {command: `echo '{"decision":"block","reason":"düzelt"}'`, again: true, reason: "düzelt"},
		"long":               {command: "printf '%s' " + long + " >&2; exit 2", again: true, reason: long[:10000]},
		"exit1":              {command: "exit 1", warning: `Hook "Stop#1" çalışmadı (çıkış kodu 1); tur bitti sayıldı.`},
		"large":              {command: "head -c 70000 /dev/zero", warning: `Hook "Stop#1" çalışmadı (çıktı çok büyük); tur bitti sayıldı.`},
		"broken-json":        {command: `echo '{"decision":'`},
		"block-no-reason":    {command: `echo '{"decision":"block"}'`, warning: noReason},
		"block-blank-reason": {command: `echo '{"decision":"block","reason":"  "}'`, warning: noReason},
		"exit2-silent":       {command: "exit 2", warning: noReason},
		// Exit 2 stands whatever stderr's size: the reason is cut anyway.
		"large-stderr": {command: `head -c 70000 /dev/zero | tr '\0' x >&2; exit 2`, again: true, reason: long[:10000]},
		"masked":       {command: "echo sk-ant-api03-abcdefghijklmnopqrstuvwxyz012345 >&2; exit 2", again: true},
	} {
		t.Run(name, func(t *testing.T) {
			set := stopSet(t, stopHook(tc.command))
			var warned, ran []string
			ctx := tools.WithHookWarn(context.Background(), func(m string) error { warned = append(warned, m); return nil })
			by, reason, again := set.Stop(ctx, StopInput{SessionID: "s", Cwd: t.TempDir()}, func(n string) { ran = append(ran, n) })
			if again != tc.again || strings.Join(ran, ",") != "Stop#1" || strings.Join(warned, "|") != tc.warning {
				t.Fatalf("again=%v ran=%v warned=%q", again, ran, warned)
			}
			if again && by != "Stop#1" {
				t.Fatalf("by %q", by)
			}
			if name == "masked" {
				if strings.Contains(reason, "abcdefghijklmnop") {
					t.Fatalf("unmasked %q", reason)
				}
			} else if strings.TrimSpace(reason) != tc.reason {
				t.Fatalf("reason %.80q (%d)", reason, len(reason))
			}
		})
	}
}

// Hooks run in file order; the first that asks to go on ends it; a broken one
// does not.
func TestStopOrderAndInput(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	set := stopSet(t, stopHook("exit 1", "cat > "+in, "echo x >&2; exit 2", "touch "+filepath.Join(dir, "no")))
	var ran []string
	by, _, again := set.Stop(context.Background(), StopInput{SessionID: "chat", Cwd: dir, Active: true, LastMessage: strings.Repeat("ş", 25000)},
		func(n string) { ran = append(ran, n) })
	if !again || by != "Stop#3" || strings.Join(ran, ",") != "Stop#1,Stop#2,Stop#3" {
		t.Fatalf("by=%q again=%v ran=%v", by, again, ran)
	}
	if _, err := os.Stat(filepath.Join(dir, "no")); err == nil {
		t.Fatal("a later hook ran")
	}
	data, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got["hook_event_name"] != "Stop" || got["session_id"] != "chat" || got["cwd"] != dir || got["stop_hook_active"] != true ||
		len([]rune(got["last_assistant_message"].(string))) != 20000 {
		t.Fatalf("stdin keys %d", len(got))
	}
}

func TestStopCancel(t *testing.T) {
	set := stopSet(t, stopHook("sleep 30"))
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	_, _, again := set.Stop(ctx, StopInput{}, func(string) { time.AfterFunc(100*time.Millisecond, cancel) })
	if again || time.Since(start) > 10*time.Second {
		t.Fatalf("again=%v after %s", again, time.Since(start))
	}
}
