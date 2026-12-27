package httpapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/cliexec"
)

// N41: a queued Claude CLI or bridge turn runs the CLI with slash commands
// off, as the desktop chat does, so a turn whose own prompt starts with "/"
// (a room message, or a steer that became the next turn) never runs a CLI
// command. With the flag, a known command name gets the CLI's own "isn't
// available" reply and an unknown "/word" reaches the model as text. This
// test only checks that the flag is in argv and the prompt is passed as is.
func TestQueuedClaudeTurnDisablesSlashCommands(t *testing.T) {
	for _, mode := range []agents.EngineMode{agents.EngineCLI, agents.EngineBridge} {
		t.Run(string(mode), func(t *testing.T) {
			dir := t.TempDir()
			script := writeFakeClaudeOneTurn(t, dir)
			f := newClaudeInputFixture(t, cliexec.New(t.TempDir()), script, mode)
			stop := startWorker(t, f)
			defer stop()

			postTurn(t, f, claudeBody(f, "s-slash-turn", "cmd-run", "turn-run", "/help bunu düz metin say"))
			waitForCompletedTurnsOrDump(t, f, "s-slash-turn", 1)
			waitInboxStatus(t, f, "cmd-run", "completed")

			args, err := os.ReadFile(filepath.Join(dir, "args"))
			if err != nil {
				t.Fatal(err)
			}
			if !containsLine(string(args), "--disable-slash-commands") {
				t.Fatalf("the turn's argv lacks --disable-slash-commands:\n%s", args)
			}
			prompt, err := os.ReadFile(filepath.Join(dir, "prompt"))
			if err != nil || !strings.Contains(string(prompt), "/help bunu düz metin say") {
				t.Fatalf("the CLI's prompt line = %q (%v)", prompt, err)
			}
		})
	}
}

func containsLine(text, want string) bool {
	for _, line := range strings.Split(text, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

// writeFakeClaudeOneTurn writes a fake claude that records argv and the prompt
// line, answers one turn, refuses the context usage request and waits for
// stdin to close. Capability probes exit at once, as in writeFakeClaude.
func writeFakeClaudeOneTurn(t *testing.T, dir string) string {
	t.Helper()
	body := fmt.Sprintf(`#!/bin/sh
if [ "$7" = '--setting-sources' ] && [ "$9" = '--tools' ]; then exit 0; fi
printf '%%s\n' "$@" > %[1]s/args
IFS= read -r prompt; printf '%%s\n' "$prompt" > %[1]s/prompt
cat <<'EOF'
{"type":"system","subtype":"init","session_id":"cli-s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"tamam"}]},"session_id":"cli-s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"cli-s1","result":"tamam","total_cost_usd":0.001,"usage":{"input_tokens":2,"output_tokens":1}}
EOF
IFS= read -r request
printf '%%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null
`, shellQuoteTest(dir))
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
