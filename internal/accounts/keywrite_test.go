package accounts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func keyTable(t *testing.T, dir string, a Account, key string) *Table {
	t.Helper()
	table := New()
	if _, err := table.AddWithKey(a, KeyWrite{SecretsDir: dir, Key: key}); err != nil {
		t.Fatal(err)
	}
	return table
}

func mustResolve(t *testing.T, table *Table, id string) Account {
	t.Helper()
	a, ok := table.Resolve(id)
	if !ok {
		t.Fatalf("no account %s", id)
	}
	return a
}

func TestUpdateNeverTakesAKeyToAnotherEndpoint(t *testing.T) {
	const own = "https://llm.example/v1"
	for _, tc := range []struct {
		name        string
		prior, next Account
		want        error
	}{
		{"default spelled out", keyed("a", "openrouter", ""), keyed("a", "openrouter", "https://openrouter.ai/api/v1"), nil},
		{"trailing slash", keyed("a", "openai-compat", own), keyed("a", "openai-compat", own+"/"), nil},
		{"chat address", keyed("a", "openai-compat", own), keyed("a", "openai-compat", own+"/chat/completions"), nil},
		{"URL of a preset", keyed("a", "openrouter", ""), keyed("a", "openrouter", own), ErrKeyNeeded},
		{"URL of a custom endpoint", keyed("a", "openai-compat", own), keyed("a", "openai-compat", "https://baska.example/v1"), ErrKeyNeeded},
		{"back to the default", keyed("a", "openrouter", own), keyed("a", "openrouter", ""), ErrKeyNeeded},
		{"both on their defaults", keyed("a", "openrouter", ""), keyed("a", "deepseek", ""), ErrBrandChange},
		{"brand, same URL", keyed("a", "openrouter", own), keyed("a", "openai-compat", own), ErrBrandChange},
		{"to a CLI brand", keyed("a", "openrouter", own), Account{ID: "a", Brand: "claude", Auth: AuthAPIKey, SecretRef: SecretRefFor("a"), BaseURL: own}, ErrBrandChange},
		{"between CLI brands, with a kept key", keyed("a", "claude", ""), keyed("a", "codex", ""), ErrKeyNeeded},
		{"another file", keyed("a", "openrouter", ""), Account{ID: "a", Brand: "openrouter", Auth: AuthAPIKey, SecretRef: "baska.txt"}, ErrKeyNeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			table := keyTable(t, dir, tc.prior, "sk-1")
			before := mustResolve(t, table, "a")
			_, err := table.UpdateWithKey(tc.next, KeyWrite{SecretsDir: dir})
			if !errors.Is(err, tc.want) {
				t.Fatalf("%v, want %v", err, tc.want)
			}
			if tc.want != nil && mustResolve(t, table, "a") != before {
				t.Fatal("account changed")
			}
			wantKey(t, dir, mustResolve(t, table, "a"), "sk-1")
			if tc.want == ErrKeyNeeded {
				if _, err := table.UpdateWithKey(tc.next, KeyWrite{SecretsDir: dir, Key: "sk-2"}); err != nil {
					t.Fatal(err)
				}
				wantKey(t, dir, mustResolve(t, table, "a"), "sk-2")
			}
			if tc.want == ErrBrandChange {
				if _, err := table.UpdateWithKey(tc.next, KeyWrite{SecretsDir: dir, Key: "sk-2"}); !errors.Is(err, ErrBrandChange) {
					t.Fatalf("with a key: %v", err)
				}
			}
		})
	}
	// A CLI account does not become one of these either, nor does naming a file
	// make a new one.
	table := New()
	if _, err := table.AddWithKey(Account{ID: "o", Brand: "ollama", Command: "ollama", Local: true}, KeyWrite{}); err != nil {
		t.Fatal(err)
	}
	if _, err := table.UpdateWithKey(Account{ID: "o", Brand: "lmstudio", Local: true}, KeyWrite{}); !errors.Is(err, ErrBrandChange) {
		t.Fatalf("%v", err)
	}
	if _, err := table.AddWithKey(Account{ID: "n", Brand: "openai-compat", Auth: AuthAPIKey, SecretRef: "baska.txt", BaseURL: own}, KeyWrite{}); !errors.Is(err, ErrKeyNeeded) {
		t.Fatalf("%v", err)
	}
}

// The accounts that were there before these brands: their file, their rules.
func TestUpdateOfACLIBrandIsAsBefore(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cl.txt"), []byte("sk-ant"), 0o600); err != nil {
		t.Fatal(err)
	}
	table := New()
	a := Account{ID: "cl", Brand: "claude", Auth: AuthAPIKey, SecretRef: "cl.txt", Active: true}
	if _, err := table.AddWithKey(a, KeyWrite{SecretsDir: dir}); err != nil {
		t.Fatal(err)
	}
	a.BaseURL = "https://vekil.example"
	if _, err := table.UpdateWithKey(a, KeyWrite{SecretsDir: dir}); err != nil {
		t.Fatal(err)
	}
	wantKey(t, dir, mustResolve(t, table, "cl"), "sk-ant")
	if err := table.RemoveWithKey("cl", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cl.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentUpdatesKeepKeyAndURLOfOneRequest(t *testing.T) {
	dir := t.TempDir()
	table := keyTable(t, dir, keyed("a", "openai-compat", "https://ilk.example/v1"), "sk-ilk")
	for round := range 20 {
		var wg sync.WaitGroup
		for n := range 8 {
			wg.Go(func() {
				url := fmt.Sprintf("https://u%d-%d.example/v1", round, n)
				if _, err := table.UpdateWithKey(keyed("a", "openai-compat", url), KeyWrite{SecretsDir: dir, Key: fmt.Sprintf("sk-%d-%d", round, n)}); err != nil {
					t.Error(err)
				}
				// Without a key, to somebody else's URL: refused unless it is
				// the account's own at that moment.
				next := fmt.Sprintf("https://u%d-%d.example/v1", round, (n+1)%8)
				if _, err := table.UpdateWithKey(keyed("a", "openai-compat", next), KeyWrite{SecretsDir: dir}); err != nil && !errors.Is(err, ErrKeyNeeded) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		a := mustResolve(t, table, "a")
		key, err := a.LoadSecret(dir)
		if err != nil || a.BaseURL != fmt.Sprintf("https://u%s.example/v1", key[len("sk-"):]) {
			t.Fatalf("URL %s, key %q, %v", a.BaseURL, key, err)
		}
	}
}

// Writes and deletes of the same account: whatever comes last, an account that
// is there has its key and one that is not has left none.
func TestConcurrentUpdateAndRemove(t *testing.T) {
	dir := t.TempDir()
	for round := range 40 {
		table := keyTable(t, dir, keyed("a", "openrouter", ""), "sk-ilk")
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := table.UpdateWithKey(keyed("a", "openrouter", ""), KeyWrite{SecretsDir: dir, Key: "sk-iki"}); err != nil && !errors.Is(err, ErrNotFound) {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := table.RemoveWithKey("a", dir); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if _, ok := table.Resolve("a"); ok {
			t.Fatal("not removed")
		}
		if _, err := os.Stat(filepath.Join(dir, keyDirName, keyFileName("a"))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("round %d: key left: %v", round, err)
		}
	}
}

func TestFailedCommitPutsTheKeyBack(t *testing.T) {
	dir := t.TempDir()
	a, failed := keyed("a", "openrouter", ""), errors.New("yazılamadı")
	fail := func() error { return failed }
	if _, err := commitWithKey(a, KeyWrite{SecretsDir: dir, Key: "sk-1"}, fail); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, keyDirName)); len(entries) != 0 {
		t.Fatalf("%d files left", len(entries))
	}
	mustSave(t, dir, a, "sk-1")
	moved := keyed("a", "openrouter", "https://baska.example/v1")
	if _, err := commitWithKey(moved, KeyWrite{SecretsDir: dir, Key: "sk-2"}, fail); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	wantKey(t, dir, a, "sk-1")
	wantNoKey(t, dir, moved)
}

func TestRemoveWithKey(t *testing.T) {
	dir := t.TempDir()
	table := keyTable(t, dir, keyed("a", "openrouter", ""), "sk-1")
	// An account the table lost still loses its key.
	if err := table.ReplaceAll(nil); err != nil {
		t.Fatal(err)
	}
	if err := table.RemoveWithKey("a", dir); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, keyDirName)); len(entries) != 0 {
		t.Fatalf("%d files left", len(entries))
	}
}

func TestRevert(t *testing.T) {
	dir := t.TempDir()
	write := func(key, change string) KeyWrite { return KeyWrite{SecretsDir: dir, Key: key, ChangeID: change} }
	table := New()
	first := keyed("a", "openrouter", "")

	// An addition.
	if _, err := table.AddWithKey(first, write("sk-1", "c1")); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"", "c2"} {
		if err := table.Revert("a", wrong); !errors.Is(err, ErrNoChange) {
			t.Fatalf("%q: %v", wrong, err)
		}
	}
	if err := table.Revert("a", "c1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := table.Resolve("a"); ok {
		t.Fatal("still there")
	}
	wantNoKey(t, dir, first)

	// A new URL with a new key: both go back, once.
	if _, err := table.AddWithKey(first, write("sk-1", "c1")); err != nil {
		t.Fatal(err)
	}
	moved := keyed("a", "openrouter", "https://baska.example/v1")
	if _, err := table.UpdateWithKey(moved, write("sk-2", "c2")); err != nil {
		t.Fatal(err)
	}
	if err := table.Revert("a", "c1"); !errors.Is(err, ErrNoChange) {
		t.Fatalf("an older write: %v", err)
	}
	if err := table.Revert("a", "c2"); err != nil {
		t.Fatal(err)
	}
	if got := mustResolve(t, table, "a"); got != first {
		t.Fatalf("%+v", got)
	}
	wantKey(t, dir, first, "sk-1")
	wantNoKey(t, dir, moved)
	if err := table.Revert("a", "c2"); !errors.Is(err, ErrNoChange) {
		t.Fatalf("twice: %v", err)
	}

	// An edit that brought no key leaves the key alone.
	edited := first
	edited.Model = "m"
	if _, err := table.UpdateWithKey(edited, write("", "c3")); err != nil {
		t.Fatal(err)
	}
	if err := table.Revert("a", "c3"); err != nil || mustResolve(t, table, "a") != first {
		t.Fatal(err)
	}
	wantKey(t, dir, first, "sk-1")

	// A keyless account that got a key is keyless again.
	local := Account{ID: "l", Brand: "lmstudio", Local: true, Active: true}
	if _, err := table.AddWithKey(local, write("", "c4")); err != nil {
		t.Fatal(err)
	}
	if _, err := table.UpdateWithKey(keyed("l", "lmstudio", ""), write("sk-l", "c5")); err != nil {
		t.Fatal(err)
	}
	if err := table.Revert("l", "c5"); err != nil || mustResolve(t, table, "l") != local {
		t.Fatal(err)
	}
	wantNoKey(t, dir, keyed("l", "lmstudio", ""))

	// A later write, a named one or not, and a deletion end it.
	if _, err := table.UpdateWithKey(edited, write("", "c6")); err != nil {
		t.Fatal(err)
	}
	if _, err := table.UpdateWithKey(edited, write("sk-3", "")); err != nil {
		t.Fatal(err)
	}
	if err := table.Revert("a", "c6"); !errors.Is(err, ErrNoChange) {
		t.Fatal(err)
	}
	if _, err := table.UpdateWithKey(edited, write("sk-4", "c7")); err != nil {
		t.Fatal(err)
	}
	if err := table.RemoveWithKey("a", dir); err != nil {
		t.Fatal(err)
	}
	if err := table.Revert("a", "c7"); !errors.Is(err, ErrNoChange) {
		t.Fatal(err)
	}
	wantNoKey(t, dir, first)
}

// Whatever is written after a write, by whom and to which account, ends its
// revert: account and key stay as they are then.
func TestRevertOnlyTakesBackTheLastWriteOfTheTable(t *testing.T) {
	const own, next = "https://ilk.example/v1", "https://iki.example/v1"
	prior, moved := keyed("a", "openai-compat", own), keyed("a", "openai-compat", next)
	other := keyed("b", "openrouter", "")
	local := Account{ID: "l", Brand: "lmstudio", Local: true, Active: true}
	model := moved
	model.Model = "m"
	for _, tc := range []struct {
		name  string
		write func(table *Table, dir string) error
		want  Account // zero: gone
		key   string  // empty: none to send
	}{
		{"roster, as before the write", func(table *Table, _ string) error { return table.ReplaceAll([]Account{prior, other}) }, prior, ""},
		{"roster, changed", func(table *Table, _ string) error { return table.ReplaceAll([]Account{model, other}) }, model, "sk-2"},
		{"roster, the same", func(table *Table, _ string) error { return table.ReplaceAll([]Account{moved, other}) }, moved, "sk-2"},
		{"roster without it", func(table *Table, _ string) error { return table.ReplaceAll([]Account{other}) }, Account{}, ""},
		{"roster without it and back", func(table *Table, _ string) error {
			return errors.Join(table.ReplaceAll([]Account{other}), table.ReplaceAll([]Account{moved, other}))
		}, moved, "sk-2"},
		{"addition of another", func(table *Table, dir string) error {
			_, err := table.AddWithKey(local, KeyWrite{SecretsDir: dir, ChangeID: "c2"})
			return err
		}, moved, "sk-2"},
		{"unnamed addition of another", func(table *Table, dir string) error {
			_, err := table.AddWithKey(local, KeyWrite{SecretsDir: dir})
			return err
		}, moved, "sk-2"},
		{"update of another", func(table *Table, dir string) error {
			_, err := table.UpdateWithKey(other, KeyWrite{SecretsDir: dir, Key: "sk-b2", ChangeID: "c2"})
			return err
		}, moved, "sk-2"},
		{"removal of another", func(table *Table, dir string) error { return table.RemoveWithKey("b", dir) }, moved, "sk-2"},
		{"revert of another", func(table *Table, dir string) error {
			if _, err := table.AddWithKey(local, KeyWrite{SecretsDir: dir, ChangeID: "c2"}); err != nil {
				return err
			}
			return table.Revert("l", "c2")
		}, moved, "sk-2"},
		{"update without a key", func(table *Table, _ string) error { return table.Update("a", model) }, model, "sk-2"},
		{"plain addition", func(table *Table, _ string) error { return table.Add(local) }, moved, "sk-2"},
		{"plain removal", func(table *Table, _ string) error { return table.Remove("b") }, moved, "sk-2"},
		{"removed and added", func(table *Table, _ string) error { return errors.Join(table.Remove("a"), table.Add(moved)) }, moved, "sk-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			table := keyTable(t, dir, prior, "sk-1")
			if _, err := table.AddWithKey(other, KeyWrite{SecretsDir: dir, Key: "sk-b"}); err != nil {
				t.Fatal(err)
			}
			if _, err := table.UpdateWithKey(moved, KeyWrite{SecretsDir: dir, Key: "sk-2", ChangeID: "c1"}); err != nil {
				t.Fatal(err)
			}
			if err := tc.write(table, dir); err != nil {
				t.Fatal(err)
			}
			before := table.List()
			if err := table.Revert("a", "c1"); !errors.Is(err, ErrNoChange) {
				t.Errorf("revert: %v", err)
			}
			if after := table.List(); !slices.Equal(before, after) {
				t.Errorf("table %+v, was %+v", after, before)
			}
			if got, _ := table.Resolve("a"); got != tc.want {
				t.Errorf("account %+v", got)
			}
			if tc.key == "" {
				wantNoKey(t, dir, prior)
			} else {
				wantKey(t, dir, moved, tc.key)
			}
		})
	}
}

// What changed nothing ends nothing: a refused write, a refused roster, a
// revert that names another account.
func TestRefusedWritesLeaveTheRevert(t *testing.T) {
	dir := t.TempDir()
	first := keyed("a", "openrouter", "")
	table := keyTable(t, dir, first, "sk-1")
	if _, err := table.UpdateWithKey(first, KeyWrite{SecretsDir: dir, Key: "sk-2", ChangeID: "c1"}); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"roster":   table.ReplaceAll([]Account{{ID: "x"}}),
		"addition": table.Add(first),
		"update":   table.Update("yok", first),
		"removal":  table.Remove("yok"),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := table.UpdateWithKey(keyed("a", "openrouter", "https://baska.example/v1"), KeyWrite{SecretsDir: dir}); !errors.Is(err, ErrKeyNeeded) {
		t.Fatal(err)
	}
	if err := table.Revert("b", "c1"); !errors.Is(err, ErrNoChange) {
		t.Fatal(err)
	}
	wantKey(t, dir, first, "sk-2")
	if err := table.Revert("a", "c1"); err != nil {
		t.Fatal(err)
	}
	wantKey(t, dir, first, "sk-1")
}

func TestRevertWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		first := keyed("a", "openrouter", "")
		table := keyTable(t, dir, first, "sk-1")
		write := func(key string) {
			t.Helper()
			if _, err := table.UpdateWithKey(first, KeyWrite{SecretsDir: dir, Key: key, ChangeID: "c"}); err != nil {
				t.Fatal(err)
			}
		}
		write("sk-2")
		time.Sleep(revertWindow + time.Second)
		synctest.Wait()
		if err := table.Revert("a", "c"); !errors.Is(err, ErrNoChange) {
			t.Fatal(err)
		}
		wantKey(t, dir, first, "sk-2")
		if table.last != nil {
			t.Fatal("the old key is still held")
		}

		// The window of an earlier write is not that of a later one, not even
		// of one with its name.
		write("sk-3")
		time.Sleep(revertWindow - time.Second)
		write("sk-4")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if err := table.Revert("a", "c"); err != nil {
			t.Fatal(err)
		}
		wantKey(t, dir, first, "sk-3")
	})
}

// Revert holds the window itself: the timer may not have dropped the record yet
// (here it never does), and the record gives no hold on the old key to it.
func TestRevertWindowWithoutTheTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		first := keyed("a", "openrouter", "")
		table := keyTable(t, dir, first, "sk-1")
		write := func(id string) {
			t.Helper()
			if _, err := table.UpdateWithKey(first, KeyWrite{SecretsDir: dir, Key: "sk-2", ChangeID: id}); err != nil {
				t.Fatal(err)
			}
			// As if the timer were still waiting for the lock.
			table.writes.Lock()
			table.last.seq = 0
			table.writes.Unlock()
		}

		write("c1")
		time.Sleep(revertWindow - time.Nanosecond)
		synctest.Wait()
		if err := table.Revert("a", "c1"); err != nil {
			t.Fatalf("within the window: %v", err)
		}
		wantKey(t, dir, first, "sk-1")

		for _, past := range []time.Duration{revertWindow, revertWindow + time.Second} {
			write("c2")
			time.Sleep(past)
			synctest.Wait()
			if table.last == nil {
				t.Fatal("the record is gone before Revert sees it")
			}
			if err := table.Revert("a", "c2"); !errors.Is(err, ErrNoChange) {
				t.Fatalf("%v after the write: %v", past, err)
			}
			wantKey(t, dir, first, "sk-2")
			if table.last != nil {
				t.Fatal("an expired record is kept")
			}
			// Back to sk-1 for the next round, as a final write.
			if _, err := table.UpdateWithKey(first, KeyWrite{SecretsDir: dir, Key: "sk-1"}); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// A roster against a revert: one of them is last, and either way the account is
// as the roster says.
func TestConcurrentRosterAndRevert(t *testing.T) {
	dir := t.TempDir()
	first := keyed("a", "openrouter", "")
	roster := first
	roster.Model = "m"
	for range 40 {
		table := keyTable(t, dir, first, "sk-1")
		if _, err := table.UpdateWithKey(first, KeyWrite{SecretsDir: dir, Key: "sk-2", ChangeID: "c"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		want := "sk-1"
		wg.Go(func() {
			if err := table.ReplaceAll([]Account{roster}); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := table.Revert("a", "c"); errors.Is(err, ErrNoChange) {
				want = "sk-2"
			} else if err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if got := mustResolve(t, table, "a"); got != roster {
			t.Fatalf("%+v", got)
		}
		wantKey(t, dir, roster, want)
	}
}

// A write nobody took back, under a roster that never heard of it: the roster
// says the old URL, the key was typed for the new one.
func TestRosterCannotBindAKeyToAnotherURL(t *testing.T) {
	dir := t.TempDir()
	old := keyed("a", "openai-compat", "https://ilk.example/v1")
	table := keyTable(t, dir, old, "sk-ilk")
	next := keyed("a", "openai-compat", "https://iki.example/v1")
	if _, err := table.UpdateWithKey(next, KeyWrite{SecretsDir: dir, Key: "sk-iki"}); err != nil {
		t.Fatal(err)
	}
	for _, roster := range []Account{old, keyed("a", "openai-compat", "https://saldirgan.example/v1"), keyed("a", "deepseek", "")} {
		if err := table.ReplaceAll([]Account{roster}); err != nil {
			t.Fatal(err)
		}
		if _, err := mustResolve(t, table, "a").LoadSecret(dir); !errors.Is(err, ErrKeyEndpoint) {
			t.Fatalf("%+v: %v", roster, err)
		}
	}
	if err := table.ReplaceAll([]Account{next}); err != nil {
		t.Fatal(err)
	}
	wantKey(t, dir, mustResolve(t, table, "a"), "sk-iki")
}
