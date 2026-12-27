package tools

// K4: the read_ask row (project-env): an environment file inside the session
// root. The gate asks before a read; Grep, which asks nothing, leaves such a
// file out of its result and says so.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtectedPathForEnvInsideTheRootIsReadAsk(t *testing.T) {
	home := fakeHome(t)
	root := filepath.Join(home, "proj")
	inside := PathContext{Homes: []string{home}, Roots: []string{root}}
	for _, p := range []string{root + "/.env", root + "/sub/.env.local", root + "/.ENV", root + "/.env.production.local"} {
		got, ok := ProtectedPathFor(p, inside)
		if !ok || got.ID != "project-env" || got.Class != PathReadAsk {
			t.Errorf("%s: got %q %q (%v), want project-env read_ask", p, got.ID, got.Class, ok)
		}
	}
	for _, p := range []string{
		root + "/.env.example", root + "/.env.sample", root + "/.env.template", root + "/.env.dist", root + "/.env.defaults",
		root + "/.ENV.EXAMPLE", root + "/.env/lib/site.py", root + "/.envrc", root + "/x.env", root + "/env",
	} {
		if got, ok := ProtectedPathFor(p, inside); ok {
			t.Errorf("%s: matched %q, want nothing", p, got.ID)
		}
	}
	// Outside the root the project-secret row still decides (unchanged), and
	// with no root known every path is outside.
	for _, ctx := range []PathContext{inside, {Homes: []string{home}}} {
		if got, ok := ProtectedPathFor("/elsewhere/.env", ctx); !ok || got.ID != "project-secret" {
			t.Errorf("/elsewhere/.env: got %q (%v), want project-secret", got.ID, ok)
		}
	}
	// The secret file-name check the file tools use is unchanged inside the root.
	if SecretPath(root+"/.env", false) {
		t.Error("SecretPath now refuses .env inside the root")
	}
}

// Fix round 1, item 1: the row is chosen by the access. A write never
// matches the read_ask row, so a write-protected directory's row decides an
// env file under it; a read matches project-env first, as before.
func TestProtectedPathForAccessChoosesTheRowByAccess(t *testing.T) {
	home := fakeHome(t)
	root := filepath.Join(home, "proj")
	inside := PathContext{Homes: []string{home}, Roots: []string{root}}
	for p, want := range map[string]string{
		root + "/.git/.env":    "git",
		root + "/.claude/.env": "agent-config",
		root + "/.codex/.env":  "agent-config",
	} {
		if got, ok := ProtectedPathForAccess(p, inside, true); !ok || got.ID != want {
			t.Errorf("write %s: got %q (%v), want %s", p, got.ID, ok, want)
		}
		if got, ok := ProtectedPathForAccess(p, inside, false); !ok || got.ID != "project-env" {
			t.Errorf("read %s: got %q (%v), want project-env", p, got.ID, ok)
		}
		if got, _ := ProtectedPathFor(p, inside); got.ID != "project-env" {
			t.Errorf("ProtectedPathFor %s: got %q, want the read's row", p, got.ID)
		}
	}
	if got, ok := ProtectedPathForAccess(root+"/.env", inside, true); ok {
		t.Errorf("write .env: matched %q, want nothing (decided as any write)", got.ID)
	}
	if got, ok := ProtectedPathForAccess("/elsewhere/.env", inside, true); !ok || got.ID != "project-secret" {
		t.Errorf("write /elsewhere/.env: got %q (%v), want project-secret", got.ID, ok)
	}
}

// Fix round 1, item 6: trailing blanks and dots are trimmed before the name
// is compared (a name Windows would open as .env).
func TestEnvFileNameTrimsTrailingBlanksAndDots(t *testing.T) {
	for _, name := range []string{".env ", ".env.", ".env. ", ".ENV . ", ".env.local.", ".env.local "} {
		if !EnvFileName(name) {
			t.Errorf("%q: not an env file", name)
		}
	}
	for _, name := range []string{".env.example.", ".env.example ", ".envrc ", ". ", "..", "", "env "} {
		if EnvFileName(name) {
			t.Errorf("%q: an env file", name)
		}
	}
	home := fakeHome(t)
	root := filepath.Join(home, "proj")
	if got, ok := ProtectedPathFor(root+"/.env. ", PathContext{Roots: []string{root}}); !ok || got.ID != "project-env" {
		t.Errorf(".env. : got %q (%v)", got.ID, ok)
	}
}

// Fix round 1, item 5: Write reads the file it replaces only to count the
// change; its result holds no content of it, so Write needs no K4 card.
func TestWriteEnvReturnsNoContent(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, ".env", "API_KEY=sk-uydurma-eski\nDB_PASS=uydurma-parola\n")
	res := run(t, NewWriteFile(w), map[string]any{"path": ".env", "content": "API_KEY=sk-uydurma-yeni\n"})
	if res.IsError {
		t.Fatalf("write: %s", res.Output)
	}
	dump, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"sk-uydurma-eski", "uydurma-parola", "sk-uydurma-yeni", "API_KEY", "DB_PASS"} {
		if strings.Contains(res.Output, leak) || strings.Contains(string(dump), leak) {
			t.Fatalf("Write's result shows %q: %s", leak, dump)
		}
	}
}

// Acceptance 12: Grep over the whole tree leaves the env files out and says
// how many it skipped; the example file is searched as before.
func TestGrepLeavesEnvFilesOut(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, ".env", "API_KEY=sk-gizli-deger\n")
	writeFixture(t, root, "sub/.env.local", "API_KEY=sk-ikinci\n")
	writeFixture(t, root, ".env.example", "API_KEY=ornek\n")
	writeFixture(t, root, "main.go", "// API_KEY okunur\n")
	for _, mode := range []string{"files_with_matches", "content", "count"} {
		res := run(t, NewGrep(w), map[string]any{"pattern": "API_KEY", "output_mode": mode})
		if res.IsError {
			t.Fatalf("%s: %s", mode, res.Output)
		}
		for _, leak := range []string{"sk-gizli", "sk-ikinci", "sub/.env.local", "\n.env:", ".env:1"} {
			if strings.Contains(res.Output, leak) {
				t.Fatalf("%s: output %q shows %q", mode, res.Output, leak)
			}
		}
		if !strings.HasPrefix(res.Output, ".env.example") && !strings.Contains(res.Output, ".env.example") {
			t.Fatalf("%s: output %q lost .env.example", mode, res.Output)
		}
		if !strings.Contains(res.Output, "2 korunan dosya atlandı") {
			t.Fatalf("%s: output %q lacks the skipped note", mode, res.Output)
		}
	}
	// Named directly, or with nothing else matching.
	res := run(t, NewGrep(w), map[string]any{"pattern": "API_KEY", "path": ".env", "output_mode": "content"})
	if strings.Contains(res.Output, "sk-gizli") || !strings.Contains(res.Output, "1 korunan dosya atlandı") {
		t.Fatalf("path .env: %q", res.Output)
	}
	res = run(t, NewGrep(w), map[string]any{"pattern": "sk-gizli"})
	if !strings.Contains(res.Output, "eşleşme yok") || !strings.Contains(res.Output, "2 korunan dosya atlandı") {
		t.Fatalf("no match: %q", res.Output)
	}
	// Nothing skipped, no note.
	res = run(t, NewGrep(w), map[string]any{"pattern": "okunur", "glob": "*.go"})
	if strings.Contains(res.Output, "atlandı") {
		t.Fatalf("glob *.go: %q has a note", res.Output)
	}
}
