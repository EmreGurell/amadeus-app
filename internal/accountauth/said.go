package accountauth

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// pipeGrace is how long a login that has ended may keep its output open.
const pipeGrace = 2 * time.Second

const (
	tailLines = 6
	tailRunes = 400
)

// tail keeps the last lines a login wrote. "exit status 1" alone tells a user
// nothing; the CLI's own words say what is wrong.
type tail struct {
	mu    sync.Mutex
	part  string
	lines []string
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.part += string(p)
	for {
		line, rest, ok := strings.Cut(t.part, "\n")
		if !ok {
			break
		}
		t.keep(line)
		t.part = rest
	}
	if len(t.part) > 4096 {
		t.part = t.part[len(t.part)-4096:]
	}
	return len(p), nil
}

func (t *tail) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.keep(line)
}

// keep leaves out the lines with a sign-in address: they are long, carry the
// attempt's state and explain nothing.
func (t *tail) keep(line string) {
	line = strings.TrimSpace(ansiRe.ReplaceAllString(line, ""))
	if line == "" || strings.Contains(line, "://") && strings.Contains(line, "?") {
		return
	}
	if t.lines = append(t.lines, line); len(t.lines) > tailLines {
		t.lines = t.lines[1:]
	}
}

func (t *tail) explain(err error) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.keep(t.part)
	t.part = ""
	text := redact.Text(strings.ToValidUTF8(strings.Join(t.lines, " "), ""))
	if n := utf8.RuneCountInString(text); n > tailRunes {
		text = "…" + string([]rune(text)[n-tailRunes:])
	}
	if text == "" {
		return err.Error()
	}
	return text + " (" + err.Error() + ")"
}

// installers are the vendors' own one-line installers. The gateway never runs
// one: the user reads the line and runs it in a terminal.
var installers = map[string]struct{ windows, unix string }{
	"claude":      {"irm https://claude.ai/install.ps1 | iex", "curl -fsSL https://claude.ai/install.sh | bash"},
	"codex":       {"irm https://chatgpt.com/codex/install.ps1 | iex", "curl -fsSL https://chatgpt.com/codex/install.sh | sh"},
	"antigravity": {"irm https://antigravity.google/cli/install.ps1 | iex", "curl -fsSL https://antigravity.google/cli/install.sh | bash"},
}

func installCommand(brand, goos string) string {
	if goos == "windows" {
		return installers[brand].windows
	}
	return installers[brand].unix
}
