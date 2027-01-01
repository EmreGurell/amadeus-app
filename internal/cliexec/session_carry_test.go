//go:build unix

package cliexec

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/router"
)

// After a new login the account's record names another directory. Resuming a
// chat from before it finds the chat there, with and without attachments.
func TestResumeAfterANewLoginFindsTheChat(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	for _, attached := range []bool{false, true} {
		base := t.TempDir()
		for _, dir := range []string{"claude-old", "claude-new"} {
			if err := os.MkdirAll(filepath.Join(base, dir, "projects", "-work"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, dir, ".claude.json"),
				[]byte(`{"oauthAccount":{"emailAddress":"a@example.com","organizationUuid":"org"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		name := filepath.Join("projects", "-work", id+".jsonl")
		if err := os.WriteFile(filepath.Join(base, "claude-old", name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cli := filepath.Join(t.TempDir(), "claude")
		// Only the turn has --resume; a capability probe is answered at once.
		script := "#!/bin/sh\ncase \"$*\" in *--resume*) ;; *) exit 1 ;; esac\n[ -f \"$CLAUDE_CONFIG_DIR/" + name + "\" ] || { echo 'No conversation found with session ID: " + id + "' >&2; exit 1; }\n"
		if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		account := accounts.Account{ID: "a@example.com", Brand: "claude", Command: cli, ConfigEnv: "CLAUDE_CONFIG_DIR",
			ConfigPath: filepath.Join(base, "claude-new")}
		var attachments []router.StreamAttachment
		if attached {
			path := filepath.Join(t.TempDir(), "p.png")
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			attachments = []router.StreamAttachment{{Name: "p.png", Kind: "image", MIME: "image/png", Path: path}}
		}
		result, err := New(base).RunStreamWithAttachments(context.Background(), account, "hi", nil, "", id, nil, attachments, nil, func(router.StreamEvent) {})
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("attached=%v: exit %d, %v, %s", attached, result.ExitCode, err, result.Stderr)
		}
	}
}
