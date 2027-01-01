package sessioncarry

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const chat = "11111111-2222-4333-8444-555555555555"

func put(t *testing.T, path, data string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func login(t *testing.T, brand, dir, email, org string) {
	t.Helper()
	if brand == "claude" {
		put(t, filepath.Join(dir, ".claude.json"), fmt.Sprintf(`{"oauthAccount":{"emailAddress":%q,"organizationUuid":%q}}`, email, org), 0)
		return
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"email":%q}`, email)))
	put(t, filepath.Join(dir, "auth.json"), fmt.Sprintf(`{"tokens":{"id_token":"h.%s.s","account_id":%q}}`, claims, org), 0)
}

func file(brand string) string {
	if brand == "claude" {
		return filepath.Join("projects", "-work", chat+".jsonl")
	}
	return filepath.Join("sessions", "2026", "12", "31", "rollout-2026-12-31T10-00-00-"+chat+".jsonl")
}

func ensure(t *testing.T, brand, base, dir string, want bool) {
	t.Helper()
	got, err := Ensure(brand, base, dir, chat)
	if err != nil || got != want {
		t.Fatalf("Ensure = %v, %v; want %v", got, err, want)
	}
}

func content(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v; want %q", path, data, err, want)
	}
}

func TestEnsureBringsTheNewestChatOfTheSameLogin(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			base := t.TempDir()
			for _, d := range []string{"old", "older", "new"} {
				login(t, brand, filepath.Join(base, d), "a@example.com", "org")
			}
			put(t, filepath.Join(base, "older", file(brand)), "one\n", 2*time.Hour)
			put(t, filepath.Join(base, "old", file(brand)), "one\ntwo\n", time.Hour)
			target := filepath.Join(base, "new", file(brand))

			ensure(t, brand, base, filepath.Join(base, "new"), true)
			content(t, target, "one\ntwo\n")
			content(t, filepath.Join(base, "old", file(brand)), "one\ntwo\n")

			// The chat goes on in the new directory: never replaced again.
			put(t, target, "one\ntwo\nthree\n", 3*time.Hour)
			ensure(t, brand, base, filepath.Join(base, "new"), false)
			content(t, target, "one\ntwo\nthree\n")
			if left, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".carry-*")); len(left) != 0 {
				t.Fatalf("temporary files left: %v", left)
			}
		})
	}
}

func TestEnsureLeavesAnotherLoginsChatAlone(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		for name, who := range map[string][2]string{
			"person": {"b@example.com", "org"}, "organization": {"a@example.com", "other"}, "unknown": {"", ""},
		} {
			t.Run(brand+"/"+name, func(t *testing.T) {
				base := t.TempDir()
				login(t, brand, filepath.Join(base, "new"), "a@example.com", "org")
				login(t, brand, filepath.Join(base, "old"), who[0], who[1])
				put(t, filepath.Join(base, "old", file(brand)), "secret\n", 0)
				ensure(t, brand, base, filepath.Join(base, "new"), false)
			})
		}
	}
}

func TestEnsureDoesNotFollowLinks(t *testing.T) {
	base := t.TempDir()
	login(t, "claude", filepath.Join(base, "new"), "a@example.com", "org")
	login(t, "claude", filepath.Join(base, "old"), "a@example.com", "org")
	outside := filepath.Join(t.TempDir(), "x")
	put(t, outside, "outside\n", 0)
	link := filepath.Join(base, "old", file("claude"))
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skip(err)
	}
	ensure(t, "claude", base, filepath.Join(base, "new"), false)
}

func TestEnsureCodexAgentHome(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{"old", "new"} {
		login(t, "codex", filepath.Join(base, d), "a@example.com", "org")
	}
	put(t, filepath.Join(base, "old", ".amadeus-agents", "abc", file("codex")), "agent\n", 0)
	ensure(t, "codex", base, filepath.Join(base, "new"), true)
	content(t, filepath.Join(base, "new", file("codex")), "agent\n")

	// A chat in the current directory's own agent home is where it belongs.
	put(t, filepath.Join(base, "third", ".amadeus-agents", "abc", file("codex")), "agent\n", 0)
	login(t, "codex", filepath.Join(base, "third"), "a@example.com", "org")
	ensure(t, "codex", base, filepath.Join(base, "third"), false)
}

func TestEnsureIgnoresOddIDs(t *testing.T) {
	for _, id := range []string{"", "*", "../../../../etc/passwd", "local-ollama-1"} {
		if got, err := Ensure("claude", t.TempDir(), t.TempDir(), id); got || err != nil {
			t.Fatalf("Ensure(%q) = %v, %v", id, got, err)
		}
	}
}
