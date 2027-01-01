package accountauth

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSendCodeReachesTheWaitingLogin(t *testing.T) {
	got := filepath.Join(t.TempDir(), "got")
	table := NewJobTable(fakeBuilder(`echo "visit: https://claude.ai/oauth/authorize?abc"; read code; printf %s "$code" > `+got), 5*time.Second)
	id, err := table.Start("claude-3", "claude", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if job, _ := table.Get(id); job.NeedsCode {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the login never asked for a code")
		}
	}
	for _, bad := range []string{"", "a b", "half-a-code", "abcd\nefgh", "abc\x1b[A"} {
		if err := table.SendCode(id, bad); !errors.Is(err, ErrCodeInvalid) {
			t.Fatalf("SendCode(%q) = %v", bad, err)
		}
	}
	if err := table.SendCode("other", "abcd#efgh"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other session: %v", err)
	}
	if err := table.SendCode(id, "  abcd#efgh\n"); err != nil {
		t.Fatal(err)
	}
	if job := waitForStatus(t, table, id, StatusDone); job.NeedsCode {
		t.Fatal("a finished login still asks for a code")
	}
	if b, _ := os.ReadFile(got); string(b) != "abcd#efgh" {
		t.Fatalf("the CLI read %q", b)
	}
	if err := table.SendCode(id, "abcd#efgh"); !errors.Is(err, ErrNoCodeWanted) {
		t.Fatalf("after the end: %v", err)
	}
}

func TestCodexNeverAsksForACode(t *testing.T) {
	table := NewJobTable(fakeBuilder(`echo "https://auth.openai.com/codex/device"; sleep 5`), 5*time.Second)
	id, _ := table.Start("codex-2", "codex", t.TempDir())
	time.Sleep(200 * time.Millisecond)
	if err := table.SendCode(id, "abcd#efgh"); !errors.Is(err, ErrNoCodeWanted) {
		t.Fatalf("SendCode = %v", err)
	}
	_ = table.Cancel(id)
}
