package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatresume"
)

func TestChatAutoResumeSwitch(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k != chatAutoResumeEnv {
				t.Fatalf("unexpected env %q", k)
			}
			return v
		}
	}
	for _, c := range []struct {
		flag bool
		env  string
		want bool
	}{{false, "", false}, {false, "0", false}, {false, "no", false}, {true, "", true}, {false, "1", true}, {false, "On", true}} {
		if got := chatAutoResumeEnabled(c.flag, env(c.env)); got != c.want {
			t.Errorf("flag=%v env=%q: got %v, want %v", c.flag, c.env, got, c.want)
		}
	}
}

// seedDueIntent writes an armed intent whose time has come, as a previous
// process would have left it.
func seedDueIntent(t *testing.T, harnessDir string) string {
	t.Helper()
	dir := filepath.Join(harnessDir, chatAutoResumeDir)
	s, err := chatresume.Open(dir, chatresume.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Arm(chatresume.Plan{ChatID: "chat-1", LimitTurnID: "turn-1", RetryAt: time.Now().Add(time.Minute),
		RetrySource: chatresume.SourceProvider, Account: "acc"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("seed: %v, %v", entries, err)
	}
	// Make it due: its file says it fires now.
	path := filepath.Join(dir, entries[0].Name())
	var in chatresume.Intent
	if err := json.Unmarshal(mustRead(t, path), &in); err != nil {
		t.Fatal(err)
	}
	in.CreatedAt = time.Now().Add(-time.Hour).UTC()
	in.RetryAt = time.Now().Add(-time.Minute).UTC()
	in.FireAt = in.RetryAt.Add(chatresume.Grace)
	data, _ := json.Marshal(in)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestChatAutoResumeOffTouchesNothing(t *testing.T) {
	empty := t.TempDir()
	var lc logCapture
	if got := openChatAutoResume(false, empty, lc.logf); got != nil {
		t.Fatal("opened although the switch is off")
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("the disabled switch created files: %v", entries)
	}
	if len(lc.lines) != 0 {
		t.Fatalf("the disabled switch logged: %v", lc.lines)
	}

	// A due intent left on disk is neither read, fired nor changed.
	harnessDir := t.TempDir()
	path := seedDueIntent(t, harnessDir)
	before := mustRead(t, path)
	info, _ := os.Stat(path)
	if got := openChatAutoResume(false, harnessDir, lc.logf); got != nil {
		t.Fatal("opened although the switch is off")
	}
	after, _ := os.Stat(path)
	if !bytes.Equal(mustRead(t, path), before) || !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("the intent changed while the switch is off")
	}
}

func TestChatAutoResumeOnOpensItsDirectoryAndFiresNothing(t *testing.T) {
	harnessDir := t.TempDir()
	var lc logCapture
	s := openChatAutoResume(true, harnessDir, lc.logf)
	if s == nil {
		t.Fatalf("not opened: %s", lc.joined())
	}
	info, err := os.Stat(filepath.Join(harnessDir, chatAutoResumeDir))
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v, %v", info, err)
	}
	if !s.Passive() {
		t.Fatal("something is wired to fire in VPS-1a")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// On, with a due intent on disk: nothing is wired, so nothing fires and
	// the file stays as it is.
	other := t.TempDir()
	path := seedDueIntent(t, other)
	before := mustRead(t, path)
	s = openChatAutoResume(true, other, lc.logf)
	if s == nil {
		t.Fatal("not opened")
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].Status != chatresume.StatusArmed {
		t.Fatalf("list: %+v, %v", list, err)
	}
	_ = s.Close()
	if !bytes.Equal(mustRead(t, path), before) {
		t.Fatal("a passive scheduler changed the intent")
	}
	if !strings.Contains(lc.joined(), "chat auto-resume enabled") {
		t.Fatalf("log: %s", lc.joined())
	}
	if got := openChatAutoResume(true, "", lc.logf); got != nil {
		t.Fatal("opened without a harness directory")
	}
}
