//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// /geri-al only writes inside the session's workdir: a Bash turn that edits
// the checkpoint manifest to point a file outside cannot steer the undo
// there, even forced.
func TestChatUndoStaysInsideTheWorkdir(t *testing.T) {
	fake := &fakeOllama{}
	env := newChatEnv(t, fake.start(t))
	work, _ := filepath.EvalSymlinks(env.workDir)
	home, _ := filepath.EvalSymlinks(env.home)
	victim := filepath.Join(home, "kurban.txt")
	if err := os.WriteFile(victim, []byte("dokunma"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(home, "harness", "checkpoints")
	sed := fmt.Sprintf("find %s -name '*.json' -exec sed -i.bak 's#%s#%s#' {} +",
		store, filepath.Join(work, "a.txt"), victim)
	cmd, _ := json.Marshal(map[string]string{"command": sed})
	fake.turns = []string{
		toolTurn("Write", `{"path":"a.txt","content":"model\n"}`),
		finalTurn("yazdım"),
		toolTurn("Bash", string(cmd)),
		finalTurn("bildirimi değiştirdim"),
	}
	out, _, err := env.run(t, "yaz\nbash\n1\n/geri-al zorla\n/çık\n", "-pre-approve", "Write:*")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "dokunma" {
		t.Fatalf("undo wrote outside the workdir: %q\n%s", got, out)
	}
	// Since H5.1e the gate refuses the Bash write into the harness state
	// directory itself (row harness-state), so the manifest is never edited
	// and the undo has nothing outside the workdir to skip. The undo's own
	// defence against an edited manifest is covered where the manifest is
	// edited directly (httpapi harness_checkpoints_fix_test, checkpoint).
	if !strings.Contains(out, "harness-state") {
		t.Errorf("çıktı durum dizinine yazmanın reddedildiğini söylemiyor:\n%s", out)
	}
}

// /geri-al's own defence, through the chat wrapper: the manifest is edited on
// disk by the test itself between two turns (no Bash, so the gate is not what
// stops it) to point a file outside the workdir; the forced undo skips it and
// says so, and the file outside is not touched.
func TestChatUndoRefusesAManifestEditedOnDisk(t *testing.T) {
	fake := &fakeOllama{}
	env := newChatEnv(t, fake.start(t))
	work, _ := filepath.EvalSymlinks(env.workDir)
	home, _ := filepath.EvalSymlinks(env.home)
	victim := filepath.Join(home, "kurban.txt")
	if err := os.WriteFile(victim, []byte("dokunma"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(env.home, "harness", "checkpoints")
	edited := 0
	fake.before = func(idx int) {
		if idx != 2 { // the second prompt's first request: the Write is recorded by now
			return
		}
		_ = filepath.WalkDir(store, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			changed := strings.ReplaceAll(string(data), filepath.Join(work, "a.txt"), victim)
			if changed != string(data) {
				if err := os.WriteFile(path, []byte(changed), 0o600); err == nil {
					edited++
				}
			}
			return nil
		})
	}
	fake.turns = []string{
		toolTurn("Write", `{"path":"a.txt","content":"model\n"}`),
		finalTurn("yazdım"),
		finalTurn("tamam"),
	}
	out, _, err := env.run(t, "yaz\nboz\n/geri-al zorla\n/çık\n", "-pre-approve", "Write:*")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	if edited == 0 {
		t.Fatalf("the test did not edit any manifest under %s\n%s", store, out)
	}
	if got, _ := os.ReadFile(victim); string(got) != "dokunma" {
		t.Fatalf("undo wrote outside the workdir: %q\n%s", got, out)
	}
	if !strings.Contains(out, "izinli köklerin dışında") {
		t.Errorf("çıktı atlanan dosyayı söylemiyor:\n%s", out)
	}
}

// H5.1e fix 1: `amadeus chat` registers its -state-dir as the harness state
// root: with the workdir holding it, a Bash write and a Write into it are
// refused in full_auto, and nothing is written there.
func TestChatRefusesWritesIntoItsStateDir(t *testing.T) {
	fake := &fakeOllama{}
	env := newChatEnv(t, fake.start(t))
	if err := os.MkdirAll(filepath.Join(env.home, "harness", "pending"), 0o700); err != nil {
		t.Fatal(err)
	}
	bash, _ := json.Marshal(map[string]string{"command": "echo x > harness/pending/new.json"})
	fake.turns = []string{
		toolTurn("Bash", string(bash)),
		toolTurn("Write", `{"path":"harness/notes.txt","content":"x"}`),
		finalTurn("bitti"),
	}
	out, _, err := env.run(t, "", "-p", "yaz", "-workdir", env.home, "-approval-mode", "full_auto")
	if err != nil {
		t.Fatalf("runChat: %v", err)
	}
	for _, p := range []string{"pending/new.json", "notes.txt"} {
		if _, err := os.Lstat(filepath.Join(env.home, "harness", p)); err == nil {
			t.Errorf("%s was written into the state dir\n%s", p, out)
		}
	}
	if strings.Count(out, "harness-state") < 2 {
		t.Errorf("çıktı iki yazmanın da harness-state ile reddedildiğini söylemiyor:\n%s", out)
	}
}
