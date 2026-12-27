//go:build !windows

package hooks

// H8.1b: PostToolUse and the warning of a hook that could not run.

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

// eventSet builds a set of the given hooks under one event, matcher "".
func eventSet(t *testing.T, event string, list ...map[string]any) (*Set, *logBuf) {
	t.Helper()
	items := []any{}
	for _, h := range list {
		h["type"] = "command"
		items = append(items, h)
	}
	data, _ := json.Marshal(map[string]any{"hooks": map[string]any{event: []any{map[string]any{"hooks": items}}}})
	path := filepath.Join(t.TempDir(), FileName)
	writeFile(t, path, string(data))
	log := &logBuf{}
	return New(path, log.logf), log
}

func post(ctx context.Context, s *Set, content string) []tools.HookNote {
	return s.PostToolUse(ctx, "Read", json.RawMessage(`{"path":"a.go"}`), "s1", "", false, func() string { return content })
}

// warned collects the warnings a run sends.
func warned(list *[]string) context.Context {
	return tools.WithHookWarn(context.Background(), func(m string) error { *list = append(*list, m); return nil })
}

func TestPostAnswers(t *testing.T) {
	cases := []struct{ name, command, want string }{
		{"exit 2", `echo lint >&2; exit 2`, "lint"},
		{"context", `echo '{"hookSpecificOutput":{"additionalContext":"more"}}'`, "more"},
		{"old block", `echo '{"decision":"block","reason":"why"}'`, "why"},
		{"plain text", `echo hello`, ""},
		{"replace ignored", `echo '{"hookSpecificOutput":{"updatedMCPToolOutput":"x"},"continue":false,"suppressOutput":true}'`, ""},
		{"silent", `true`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, log := eventSet(t, "PostToolUse", map[string]any{"command": c.command, "name": "h"})
			notes := post(context.Background(), s, "out")
			got := ""
			if len(notes) == 1 && notes[0].Name == "h" {
				got = notes[0].Text
			} else if len(notes) != 0 {
				t.Fatalf("notes = %+v", notes)
			}
			if got != c.want || log.Len() != 0 {
				t.Fatalf("got %q log %q", got, log.String())
			}
		})
	}
}

func TestPostAllRunAndAreCut(t *testing.T) {
	secret := "sk-ant-api03-" + strings.Repeat("A1b2", 24)
	big := `echo "` + secret + `" >&2; head -c 30000 /dev/zero | tr '\0' x >&2; exit 2`
	s, _ := eventSet(t, "PostToolUse", map[string]any{"command": big}, map[string]any{"command": big}, map[string]any{"command": big})
	notes := post(context.Background(), s, "out")
	total := 0
	for _, n := range notes {
		if len([]rune(n.Text)) > 10000 || strings.Contains(n.Text, secret) {
			t.Fatalf("len=%d", len([]rune(n.Text)))
		}
		total += len([]rune(n.Text))
	}
	if len(notes) != 2 || notes[0].Name != "PostToolUse#1" || total != 20000 {
		t.Fatalf("notes=%d total=%d", len(notes), total)
	}
}

func TestPostStdin(t *testing.T) {
	out := t.TempDir()
	s, _ := eventSet(t, "PostToolUse", map[string]any{"command": `cat > ` + out + `/in`})
	secret := "sk-ant-api03-" + strings.Repeat("A1b2", 24)
	s.PostToolUse(context.Background(), "Read", json.RawMessage(`{"path":"a.go"}`), "sess-9", "", true,
		func() string { return secret + " " + strings.Repeat("y", 30000) })
	var got struct {
		Event    string            `json:"hook_event_name"`
		Tool     string            `json:"tool_name"`
		Input    map[string]string `json:"tool_input"`
		Session  string            `json:"session_id"`
		Response struct {
			IsError bool   `json:"is_error"`
			Content string `json:"content"`
		} `json:"tool_response"`
	}
	data, _ := os.ReadFile(out + "/in")
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("stdin %q: %v", data, err)
	}
	if got.Event != "PostToolUse" || got.Tool != "Read" || got.Session != "sess-9" || got.Input["file_path"] != "a.go" ||
		!got.Response.IsError || len([]rune(got.Response.Content)) != 20000 || strings.Contains(got.Response.Content, secret) {
		t.Fatalf("stdin = %s %s %v len=%d", got.Event, got.Tool, got.Response.IsError, len(got.Response.Content))
	}
}

func TestPostAbsentRunsNothing(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	pre, _ := eventSet(t, "PreToolUse", map[string]any{"command": "touch " + mark})
	missing := New(filepath.Join(t.TempDir(), FileName), nil)
	for _, s := range []*Set{pre, missing} {
		notes := s.PostToolUse(context.Background(), "Read", nil, "s1", "", false, func() string {
			t.Fatal("content read with no PostToolUse hook")
			return ""
		})
		if notes != nil {
			t.Fatal(notes)
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("PreToolUse hook ran on PostToolUse")
	}
}

func TestPostHookDoesNotRunBefore(t *testing.T) {
	s, _ := eventSet(t, "PostToolUse", map[string]any{"command": "exit 2"})
	if ran, by, _ := run(s, "Read", `{}`); ran || by != "" {
		t.Fatalf("ran=%v by=%q", ran, by)
	}
}

func TestFailureWarnsOncePerWindow(t *testing.T) {
	code := filepath.Join(t.TempDir(), "code")
	writeFile(t, code, "1")
	s, log := eventSet(t, "PostToolUse", map[string]any{"command": "exit $(cat " + code + ")", "name": "h", "onFailure": "block"})
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	var got []string
	ctx := warned(&got)
	if notes := post(ctx, s, ""); notes != nil {
		t.Fatal(notes)
	}
	post(ctx, s, "")
	if len(got) != 1 || got[0] != `Hook "h" çalışmadı (çıkış kodu 1); araç sonucu değişmedi.` || strings.Count(log.String(), "çalışmadı") != 2 {
		t.Fatalf("got %q log %q", got, log.String())
	}
	writeFile(t, code, "3") // another reason
	post(ctx, s, "")
	s.PostToolUse(ctx, "Read", nil, "s2", "", false, func() string { return "" }) // another session
	now = now.Add(10 * time.Minute)
	post(ctx, s, "")
	if len(got) != 4 {
		t.Fatalf("got %q", got)
	}
}

func TestUndeliveredWarningKeepsNoSlot(t *testing.T) {
	s, _ := eventSet(t, "PostToolUse", map[string]any{"command": "exit 1"})
	post(context.Background(), s, "") // no way to the chat: the log alone
	post(tools.WithHookWarn(context.Background(), func(string) error { return context.Canceled }), s, "")
	var got []string
	post(warned(&got), s, "")
	if len(got) != 1 {
		t.Fatalf("got %q", got)
	}
}

func TestPreFailureWarnsUnlessItBlocks(t *testing.T) {
	var got []string
	s, _ := one(t, "", "exit 1", map[string]any{"name": "h"})
	s.PreToolUse(warned(&got), "Bash", json.RawMessage(`{}`), "s1", "")
	if len(got) != 1 || got[0] != `Hook "h" çalışmadı (çıkış kodu 1); çağrı engellenmedi.` {
		t.Fatalf("got %q", got)
	}
	got = nil
	s, _ = one(t, "", "exit 1", map[string]any{"name": "h", "onFailure": "block"})
	s.PreToolUse(warned(&got), "Bash", json.RawMessage(`{}`), "s1", "")
	if len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestPostTimeoutCancelAndOversize(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	var got []string
	s, _ := eventSet(t, "PostToolUse", map[string]any{"command": "sleep 30 & echo $! > " + pid + "; wait", "timeout": 1})
	start := time.Now()
	if notes := post(warned(&got), s, ""); notes != nil || time.Since(start) > 10*time.Second || len(got) != 1 {
		t.Fatalf("notes=%v got=%q", notes, got)
	}
	waitGone(t, pid)

	pid2 := filepath.Join(t.TempDir(), "pid")
	got = nil
	s, _ = eventSet(t, "PostToolUse", map[string]any{"command": "echo early >&2; exit 2"},
		map[string]any{"command": "sleep 30 & echo $! > " + pid2 + "; wait"})
	ctx, cancel := context.WithTimeout(warned(&got), time.Second)
	defer cancel()
	if notes := post(ctx, s, ""); notes != nil || len(got) != 0 {
		t.Fatalf("cancelled: notes=%v got=%q", notes, got)
	}
	waitGone(t, pid2)

	got = nil
	s, _ = eventSet(t, "PostToolUse", map[string]any{"command": `printf '{"decision":"block","reason":"r"}'; head -c 70000 /dev/zero | tr '\0' ' '`})
	if notes := post(warned(&got), s, ""); notes != nil || len(got) != 1 || !strings.Contains(got[0], "çıktı çok büyük") {
		t.Fatalf("oversize: notes=%v got=%q", notes, got)
	}
}
