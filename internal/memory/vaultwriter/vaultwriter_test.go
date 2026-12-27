package vaultwriter

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v (dir=%s): %v (%s)", args, dir, err, out)
	}
}

// setup creates a bare "remote" repo and a clone of it with a seed commit -
// mirroring what vaultsync would hand vaultwriter in production, minus any
// real GitHub auth (a local bare repo needs none).
func setup(t *testing.T) (bareRepo, clonePath string) {
	t.Helper()
	bareRepo = filepath.Join(t.TempDir(), "remote.git")
	run(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", bareRepo)

	seed := t.TempDir()
	run(t, seed, "init", "-q", "-b", "main")
	run(t, seed, "config", "user.email", "test@example.com")
	run(t, seed, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seed, "seed.md"), []byte("seed"), 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	run(t, seed, "add", "seed.md")
	run(t, seed, "commit", "-q", "-m", "seed")
	run(t, seed, "remote", "add", "origin", bareRepo)
	run(t, seed, "push", "-q", "origin", "main")

	clonePath = filepath.Join(t.TempDir(), "clone")
	run(t, t.TempDir(), "clone", "-q", bareRepo, clonePath)
	run(t, clonePath, "config", "user.email", "test@example.com")
	run(t, clonePath, "config", "user.name", "Test")

	return bareRepo, clonePath
}

func write(t *testing.T, clonePath, rel, body string) {
	t.Helper()
	p := filepath.Join(clonePath, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func output(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return string(out)
}

func TestCommitTakesOnlyTheNoteAndPushSendsIt(t *testing.T) {
	bare, clonePath := setup(t)
	write(t, clonePath, "Dev Logs/a[1].md", "özet")
	write(t, clonePath, "baska.md", "dokunma")
	if err := Commit(clonePath, "Dev Logs/a[1].md", "not"); err != nil {
		t.Fatal(err)
	}
	if err := Push(clonePath); err != nil {
		t.Fatal(err)
	}
	if got := output(t, bare, "show", "main:Dev Logs/a[1].md"); got != "özet" {
		t.Fatalf("remote has %q", got)
	}
	if got := output(t, clonePath, "status", "--porcelain"); got != "?? baska.md\n" {
		t.Fatalf("status %q", got)
	}
	// A deletion too.
	if err := os.Remove(filepath.Join(clonePath, "Dev Logs/a[1].md")); err != nil {
		t.Fatal(err)
	}
	if err := Commit(clonePath, "Dev Logs/a[1].md", "sil"); err != nil {
		t.Fatal(err)
	}
}

// The finding of 2026-12-25: a push that failed once left a commit, and every
// retry failed with "nothing to commit".
func TestARetryAfterAFailedPushWorks(t *testing.T) {
	bare, clonePath := setup(t)
	write(t, clonePath, "a.md", "x")
	if err := os.Rename(bare, bare+".off"); err != nil {
		t.Fatal(err)
	}
	if err := Commit(clonePath, "a.md", "not"); err != nil {
		t.Fatal(err)
	}
	if Push(clonePath) == nil {
		t.Fatal("pushed to nowhere")
	}
	if err := os.Rename(bare+".off", bare); err != nil {
		t.Fatal(err)
	}
	if err := Commit(clonePath, "a.md", "not"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if err := Push(clonePath); err != nil {
		t.Fatal(err)
	}
	if got := output(t, bare, "show", "main:a.md"); got != "x" {
		t.Fatalf("remote has %q", got)
	}
}

// A server that does not answer must not hold the sync lock.
func TestAStuckPushEnds(t *testing.T) {
	_, clone := setup(t)
	hook := filepath.Join(clone, ".git", "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, clone, "a.md", "x")
	if err := Commit(clone, "a.md", "m"); err != nil {
		t.Fatal(err)
	}
	old := pushTimeout
	pushTimeout = 300 * time.Millisecond
	defer func() { pushTimeout = old }()
	began := time.Now()
	if err := Push(clone); err == nil || time.Since(began) > 15*time.Second {
		t.Errorf("err %v after %v", err, time.Since(began))
	}
}
