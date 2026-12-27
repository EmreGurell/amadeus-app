package vaultconfig

import (
	"path/filepath"
	"testing"
)

func TestLoadReturnsNilWhenNothingSaved(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "nested", "vault-config.json"))

	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg != nil {
		t.Fatalf("Load() = %+v, want nil", cfg)
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "nested", "vault-config.json"))

	want := Config{RepoURL: "https://github.com/example-owner/pilot-vault.git", OAuthToken: "ghu_test"}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got == nil || *got != want {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
}

func TestSaveOverwritesPreviousConfig(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "vault-config.json"))

	if err := store.Save(Config{RepoURL: "https://github.com/a/b.git", OAuthToken: "t1"}); err != nil {
		t.Fatalf("Save 1: %v", err)
	}
	if err := store.Save(Config{RepoURL: "https://github.com/c/d.git", OAuthToken: "t2"}); err != nil {
		t.Fatalf("Save 2: %v", err)
	}

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.RepoURL != "https://github.com/c/d.git" {
		t.Fatalf("RepoURL = %q, want the second save to win", got.RepoURL)
	}
}
