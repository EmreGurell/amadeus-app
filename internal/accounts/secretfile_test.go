package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// keyed is an API brand account that uses the key the gateway keeps for it.
func keyed(id, brand, url string) Account {
	return Account{ID: id, Brand: brand, Auth: AuthAPIKey, SecretRef: SecretRefFor(id), BaseURL: url, Active: true}
}

func mustSave(t *testing.T, dir string, a Account, key string) func() error {
	t.Helper()
	undo, err := saveKey(dir, a, key)
	if err != nil {
		t.Fatal(err)
	}
	return undo
}

func wantKey(t *testing.T, dir string, a Account, want string) {
	t.Helper()
	if got, err := a.LoadSecret(dir); err != nil || got != want {
		t.Fatalf("key %q, %v; want %q", got, err, want)
	}
}

func wantNoKey(t *testing.T, dir string, a Account) {
	t.Helper()
	if got, err := a.LoadSecret(dir); err == nil || strings.Contains(err.Error(), dir) {
		t.Fatalf("%+v: key %q, %v", a, got, err)
	}
}

// The backend derives the same ref to check the one a write answers with
// (gatewayKeyRef in apps/dashboard/backend); its spec reads this file too.
func TestSecretRefForKnownVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "gateway_key_refs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ ID, Ref string }
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors) == 0 {
		t.Fatalf("vectors: %v", err)
	}
	for _, v := range vectors {
		if got := SecretRefFor(v.ID); got != v.Ref {
			t.Errorf("SecretRefFor(%q) = %q, want %q", v.ID, got, v.Ref)
		}
	}
}

func TestSaveKeyWritesWhatLoadSecretReads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	a := keyed("or/1 ../x", "openrouter", "")
	if err := validate(a); err != nil {
		t.Fatal(err)
	}
	wantNoKey(t, dir, a)
	mustSave(t, dir, a, "  sk-ilk\n")
	wantKey(t, dir, a, "sk-ilk")
	path := filepath.Join(dir, keyDirName, keyFileName(a.ID))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	undo := mustSave(t, dir, a, "sk-ikinci")
	wantKey(t, dir, a, "sk-ikinci")
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	wantKey(t, dir, a, "sk-ilk")
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("%d files left", len(entries))
	}
	// Ids that only differ in characters a file name cannot hold.
	if SecretRefFor("a b") == SecretRefFor("a_b") || keyFileName("a b") == keyFileName("a_b") {
		t.Error("two accounts share a file")
	}
	// The record holds the key once and the endpoint only as a digest.
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "openrouter") || strings.Count(string(data), "sk-ilk") != 1 {
		t.Errorf("record %s", data)
	}
}

func TestSaveKeyRefusesWhatCannotBeAKey(t *testing.T) {
	dir := t.TempDir()
	a := keyed("a", "openrouter", "")
	for _, key := range []string{" ", "gizli deger", "gizli\r\nX-Header: 1", "gizli\x00", "gizlİ", "gizli" + strings.Repeat("x", 4096)} {
		_, err := saveKey(dir, a, key)
		if !errors.Is(err, ErrBadSecret) || strings.Contains(err.Error(), "gizl") {
			t.Errorf("%.10q: %v", key, err)
		}
	}
	if _, err := saveKey("", a, "sk-1"); !errors.Is(err, ErrKeyStore) {
		t.Errorf("no directory: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%d files written", len(entries))
	}
}

// A key is given out for the brand and endpoint it was typed for, however the
// account came to say something else.
func TestKeptKeyIsOnlyForTheEndpointItWasTypedFor(t *testing.T) {
	dir := t.TempDir()
	mustSave(t, dir, keyed("or-1", "openrouter", ""), "sk-1")
	for _, same := range []Account{
		keyed("or-1", "openrouter", ""),
		keyed("or-1", "OpenRouter", "https://openrouter.ai/api/v1"),
		keyed("or-1", "openrouter", " https://openrouter.ai/api/v1/ "),
		keyed("or-1", "openrouter", "https://openrouter.ai/api/v1/chat/completions"),
	} {
		wantKey(t, dir, same, "sk-1")
	}
	stolen := keyed("or-2", "openrouter", "")
	stolen.SecretRef = SecretRefFor("or-1")
	for _, other := range []Account{
		keyed("or-1", "openrouter", "https://baska.example/v1"),
		keyed("or-1", "deepseek", ""),
		keyed("or-1", "deepseek", "https://openrouter.ai/api/v1"),
		keyed("or-1", "openai-compat", "https://openrouter.ai/api/v1"),
		{ID: "or-1", Brand: "claude", Auth: AuthAPIKey, SecretRef: SecretRefFor("or-1"), BaseURL: "https://openrouter.ai/api/v1"},
		keyed("or-2", "openrouter", ""),
		stolen,
	} {
		wantNoKey(t, dir, other)
	}
	if _, err := stolen.LoadSecret(dir); !errors.Is(err, ErrKeyEndpoint) {
		t.Errorf("%v", err)
	}
}

// A file the user put into the secrets directory has nothing to do with the
// keys the gateway keeps, whatever it is called.
func TestKeptKeysLeaveHandPlacedFilesAlone(t *testing.T) {
	dir := t.TempDir()
	a := keyed("a", "openrouter", "")
	names := []string{"elle.txt", keyFileName(a.ID)}
	if runtime.GOOS != "windows" {
		names = append(names, a.SecretRef)
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("elle-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wantNoKey(t, dir, a)
	mustSave(t, dir, a, "sk-1")
	wantKey(t, dir, a, "sk-1")
	for _, id := range []string{"a", "a", "b"} {
		if err := removeKey(dir, id); err != nil {
			t.Fatal(err)
		}
	}
	wantNoKey(t, dir, a)
	for _, name := range names {
		if data, _ := os.ReadFile(filepath.Join(dir, name)); string(data) != "elle-"+name {
			t.Errorf("%s: %q", name, data)
		}
	}
	// Read as ever, with the mode it was given.
	wantKey(t, dir, Account{ID: "cl", Brand: "claude", Auth: AuthAPIKey, SecretRef: "elle.txt", BaseURL: "https://vekil.example"}, "elle-elle.txt")
	wantKey(t, dir, Account{ID: "or", Brand: "openrouter", Auth: AuthAPIKey, SecretRef: keyFileName(a.ID)}, "elle-"+keyFileName(a.ID))
}

// What the gateway did not write is neither read, replaced nor deleted, inside
// its own directory too.
func TestKeptKeysRefuseForeignFiles(t *testing.T) {
	a := keyed("a", "openrouter", "")
	other := t.TempDir()
	mustSave(t, other, a, "sk-baska-dizin")
	otherFile := filepath.Join(other, keyDirName, keyFileName(a.ID))
	foreign := map[string]func(t *testing.T, path string) error{
		"plain file": func(t *testing.T, path string) error { return os.WriteFile(path, []byte("elle-konmus"), 0o600) },
		"json": func(t *testing.T, path string) error {
			return os.WriteFile(path, []byte(`{"key":"elle-konmus"}`), 0o600)
		},
		"directory": func(t *testing.T, path string) error { return os.Mkdir(path, 0o700) },
		"another account's": func(t *testing.T, path string) error {
			dir := t.TempDir()
			mustSave(t, dir, keyed("b", "openrouter", ""), "sk-b")
			return os.Rename(filepath.Join(dir, keyDirName, keyFileName("b")), path)
		},
		"link to a key":   func(t *testing.T, path string) error { return os.Symlink(otherFile, path) },
		"link to nothing": func(t *testing.T, path string) error { return os.Symlink(path+".yok", path) },
	}
	for name, put := range foreign {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, keyDirName), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, keyDirName, keyFileName(a.ID))
			if err := put(t, path); err != nil {
				t.Skip(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			wantNoKey(t, dir, a)
			if _, err := saveKey(dir, a, "sk-yeni"); !errors.Is(err, ErrForeignKeyFile) || strings.Contains(err.Error(), dir) {
				t.Fatalf("%v", err)
			}
			if err := removeKey(dir, a.ID); err != nil {
				t.Fatal(err)
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() {
				t.Fatalf("touched: %v", err)
			}
		})
	}
	wantKey(t, other, a, "sk-baska-dizin")

	t.Run("the directory is a link", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(other, keyDirName), filepath.Join(dir, keyDirName)); err != nil {
			t.Skip(err)
		}
		wantNoKey(t, dir, a)
		if _, err := saveKey(dir, a, "sk-yeni"); !errors.Is(err, ErrForeignKeyFile) {
			t.Fatalf("%v", err)
		}
		if err := removeKey(dir, a.ID); err != nil {
			t.Fatal(err)
		}
		wantKey(t, other, a, "sk-baska-dizin")
	})
}

func TestKeyDirIsClosedToOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no modes")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, keyDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSave(t, dir, keyed("a", "openrouter", ""), "sk-1")
	for path, want := range map[string]os.FileMode{filepath.Join(dir, keyDirName): 0o700, dir: 0o755} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%v %v, want %v", info.Mode(), err, want)
		}
	}
}
