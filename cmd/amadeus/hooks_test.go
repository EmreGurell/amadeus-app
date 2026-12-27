package main

// H8.1a: `amadeus hooks` lists what would run, against a temporary state
// directory. No hook is ever run.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHooksCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	mark := filepath.Join(dir, "mark")
	list := func(t *testing.T) string {
		t.Helper()
		var out, errOut strings.Builder
		if err := run(context.Background(), []string{"hooks", "-state-dir", dir}, strings.NewReader(""), &out, &errOut); err != nil {
			t.Fatalf("hooks: %v\n%s", err, errOut.String())
		}
		return out.String()
	}
	write := func(t *testing.T, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	contains := func(t *testing.T, got string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("missing %q in:\n%s", w, got)
			}
		}
	}

	contains(t, list(t), "hook tanımlı değil", path)

	write(t, `{"hooks":{"PreToolUse":[{"matcher":"Bash|Write","hooks":[
		{"type":"command","command":"touch `+mark+`","name":"guard","onFailure":"block"}]}]}}`)
	contains(t, list(t), path, "guard", "PreToolUse", "Bash|Write", "30s", "engelle", "touch "+mark)

	write(t, `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":""},
		{"type":"command","command":"touch `+mark+`","timeout":5}]}],"Notification":[]}}`)
	contains(t, list(t), "PreToolUse#2", "5s", "geçir", "yüklenmeyen", "PreToolUse#1", "command boş", "desteklenmiyor", "Notification")

	write(t, `{"hooks":{"Stop":[{"matcher":"Bash","hooks":[{"type":"command","command":"touch `+mark+`","name":"son"}]}]}}`)
	out := list(t)
	contains(t, out, "yüklenen hook: 1", `"son" olay=Stop süre=2m0s`, "touch "+mark)
	if strings.Contains(out, "matcher=") || strings.Contains(out, "desteklenmiyor") {
		t.Fatalf("Stop listing: %s", out)
	}

	write(t, `{"hooks":{"PostToolUse":[{"matcher":"Write","hooks":[{"type":"command","command":"touch `+mark+`","onFailure":"block"}]}]}}`)
	contains(t, list(t), "PostToolUse#1", "olay=PostToolUse", "1m0s", "bozulursa=geçir")

	write(t, `{broken`)
	contains(t, list(t), "yok sayıldı", "JSON")

	if _, err := os.Stat(mark); err == nil {
		t.Fatal("listing ran a hook")
	}
}
