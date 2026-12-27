//go:build !windows

package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// H3.6e fix 2: the views root shares no directory with another store, and a
// view's directory is replaced or removed only when it is one readView made.

// An attachment store that is the views root, lies in it or holds it: the
// views are not set up (the gateway goes on), a large text is refused with
// 400 as without views, and the attachment's directory and metadata stay.
func TestReadViewsRootOverlappingTheAttachmentStoreIsNotSetUp(t *testing.T) {
	for name, attachmentsDir := range map[string]func(state string) string{
		"store is the views root":  func(state string) string { return filepath.Join(state, nativeReadViewsDir) },
		"store in the views root":  func(state string) string { return filepath.Join(state, nativeReadViewsDir, "ekler") },
		"store holds the views":    func(state string) string { return state },
		"store is it via a link":   func(state string) string { return linkedDir(t, filepath.Join(state, nativeReadViewsDir)) },
		"store holds it via link":  func(state string) string { return linkedDir(t, state) },
		"store in the records dir": nil, // not an overlap: the views are beside the records
	} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			sessions, err := NewChatStreamSessions(state)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(state, "chat-stream", "ekler")
			if attachmentsDir != nil {
				dir = attachmentsDir(state)
			}
			store, err := NewAttachmentStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			f := newNativeChatFixture(t, WithChatStreamSessions(sessions), WithAttachmentStore(store))
			f.sessions, f.attachments = sessions, store
			if attachmentsDir == nil {
				if store.readViewsDir() == "" || f.deps.Engine.AttachmentReadViewsRoot == "" {
					t.Fatal("views not set up beside the records")
				}
				return
			}
			if store.readViewsDir() != "" || f.deps.Engine.AttachmentReadViewsRoot != "" {
				t.Fatalf("views set up at %q", store.readViewsDir())
			}
			big := f.uploadAttachment(t, "kayit.log", "text/plain", bigText("BUYUK-5151"), "")
			small := f.uploadAttachment(t, "not.txt", "text/plain", "kucuk", "")
			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{big.ID}}))
			if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "BUYUK-5151") {
				t.Fatalf("large text turn: %d %s", rec.Code, rec.Body.String())
			}
			for _, a := range []Attachment{big, small} {
				for _, path := range []string{filepath.Join(store.Dir(), a.ID), filepath.Join(store.Dir(), a.ID, ".metadata.json"), a.Path} {
					if _, err := os.Lstat(path); err != nil {
						t.Fatalf("%s: %v", path, err)
					}
				}
				if got, err := store.Get(a.ID); err != nil || got.ID != a.ID {
					t.Fatalf("Get %s: %+v %v", a.ID, got, err)
				}
			}
			// A small text still goes in the prompt.
			f.llm.queue(sseText("tamam"))
			f.runTurn(t, map[string]any{"attachments": []string{small.ID}})
		})
	}
}

// The media store, the checkpoints and the chat records are checked the same
// way.
func TestReadViewsRootConflict(t *testing.T) {
	state := t.TempDir()
	views := filepath.Join(state, nativeReadViewsDir)
	link := linkedDir(t, state)
	for _, c := range []struct {
		dir  string
		want bool
	}{
		{views, true},
		{filepath.Join(views, "medya"), true},
		{state, true},
		{filepath.Join(link, nativeReadViewsDir), true},
		{strings.ToUpper(filepath.Join(state, nativeReadViewsDir)), runtimeFoldsNames()},
		{filepath.Join(state, "chat-stream"), false},
		{filepath.Join(state, nativeReadViewsDir+"-2"), false},
		{"", false},
	} {
		name, clash := readViewsRootConflict(views, []readViewsStore{{"ek deposu", t.TempDir()}, {"medya deposu", c.dir}})
		if clash != c.want || (clash && name != "medya deposu") {
			t.Errorf("%q: %q %v, want %v", c.dir, name, clash, c.want)
		}
	}
	// The views root itself through a link.
	if _, clash := readViewsRootConflict(filepath.Join(link, nativeReadViewsDir), []readViewsStore{{"checkpoint", views}}); !clash {
		t.Error("linked views root not seen")
	}
}

// readView replaces a broken view of its own, never a directory holding
// anything a view does not: the attachment's own layout (content and
// .metadata.json), another name, a second entry. The removals on delete and
// the cleanup leave such a directory too.
func TestReadViewLeavesForeignDirectories(t *testing.T) {
	store, err := NewAttachmentStore(filepath.Join(t.TempDir(), "ekler"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.useReadViews(filepath.Join(t.TempDir(), "views")); err != nil {
		t.Fatal(err)
	}
	content := bigText("ICERIK-5252")
	a, err := store.upload("kayit.log", "text/plain", strings.NewReader(content), int64(len(content)), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.readViewsDir(), a.ID)
	viewName := readViewFileName(a)
	for name, files := range map[string]map[string]string{
		"attachment layout": {viewName: "x", ".metadata.json": "{}"},
		"metadata alone":    {".metadata.json": "{}"},
		"another name":      {"baska.bin": "x"},
		"two view names":    {"ek.txt": "x", "ek.pdf": "y"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			for file, body := range files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := store.readView(a); err == nil {
				t.Fatal("readView took a foreign directory")
			}
			store.mu.Lock()
			removeErr := store.removeReadViewLocked(a.ID)
			store.mu.Unlock()
			if removeErr != nil {
				t.Fatalf("remove: %v", removeErr)
			}
			for file, body := range files {
				if data, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(data) != body {
					t.Fatalf("%s: %q %v", file, data, err)
				}
			}
		})
	}

	// A non-empty directory under a view's file name is not removed
	// recursively either.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, viewName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, viewName, "ic.txt"), []byte("ic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.readView(a); err == nil {
		t.Fatal("readView replaced a directory holding a directory")
	}
	if _, err := os.Lstat(filepath.Join(dir, viewName, "ic.txt")); err != nil {
		t.Fatal(err)
	}

	// A broken view of its own (its file cut short, or an empty directory)
	// is made again.
	for _, broken := range []map[string]string{{viewName: "kisa"}, {}} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for file, body := range broken {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		view, created, err := store.readView(a)
		if err != nil || !created {
			t.Fatalf("broken view %v: %v %v", broken, created, err)
		}
		if data, _ := os.ReadFile(view.path); string(data) != content {
			t.Fatal("view content")
		}
	}

	// A link where the view was goes, what it points to stays (the
	// attachment's own directory here), and the view is made again.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(a.Path), dir); err != nil {
		t.Fatal(err)
	}
	if _, created, err := store.readView(a); err != nil || !created {
		t.Fatalf("view over a link: %v %v", created, err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		t.Fatalf("view dir: %v %v", info, err)
	}
	for _, path := range []string{a.Path, filepath.Join(filepath.Dir(a.Path), ".metadata.json")} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("link target lost %s: %v", path, err)
		}
	}

	// The cleanup leaves a foreign directory whose attachment is gone.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".metadata.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(store.Dir(), a.ID)); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	cleanErr := store.cleanupReadViewsLocked(time.Now())
	store.mu.Unlock()
	if cleanErr != nil {
		t.Fatalf("cleanup: %v", cleanErr)
	}
	if _, err := os.Lstat(filepath.Join(dir, ".metadata.json")); err != nil {
		t.Fatalf("cleanup removed a foreign directory: %v", err)
	}
}

func TestIsReadViewFileName(t *testing.T) {
	for name, want := range map[string]bool{
		"ek.pdf": true, "ek.txt": true, "ek.log": true, "ek.go": true,
		"ek": false, "ek.": false, "ek.exe": false, ".metadata.json": false, "ek.TXT": false, "ekx.txt": false, "baska.txt": false,
	} {
		if got := isReadViewFileName(name); got != want {
			t.Errorf("%q = %v, want %v", name, got, want)
		}
	}
	for _, a := range []Attachment{{Kind: attachmentPDF, Name: "b.pdf"}, {Name: "a.log"}, {Name: "a.weird"}, {Name: "Dockerfile"}} {
		if name := readViewFileName(a); !isReadViewFileName(name) {
			t.Errorf("readViewFileName(%+v) = %q not recognised", a, name)
		}
	}
}

// linkedDir is a symbolic link to dir, made beside nothing of it.
func linkedDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "baglanti")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func runtimeFoldsNames() bool {
	return storePathsOverlap("/A", "/a")
}

// H3.6e fix 3: the overlap is decided by file system identity, not by how a
// path is spelt.
func TestReadViewsRootConflictByIdentity(t *testing.T) {
	conflict := func(views, store string) bool {
		_, clash := readViewsRootConflict(views, []readViewsStore{{"ek deposu", store}})
		return clash
	}

	t.Run("same directory through a link", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "ekler")
		link := linkedDir(t, dir)
		if !conflict(dir, link) || !conflict(link, dir) {
			t.Fatal("linked spelling not seen")
		}
	})

	t.Run("same directory in NFC and NFD", func(t *testing.T) {
		state := t.TempDir()
		nfc := filepath.Join(state, "çekler")  // ç as one code point
		nfd := filepath.Join(state, "çekler") // c + combining cedilla
		if err := os.Mkdir(nfc, 0o700); err != nil {
			t.Fatal(err)
		}
		a, errA := os.Stat(nfc)
		b, errB := os.Stat(nfd)
		if errA != nil || errB != nil || !os.SameFile(a, b) {
			t.Skip("file system keeps NFC and NFD apart")
		}
		if !conflict(nfc, nfd) || !conflict(nfd, nfc) {
			t.Fatal("NFC/NFD spelling not seen")
		}
		if !conflict(filepath.Join(nfd, "kopyalar"), nfc) || !conflict(nfc, filepath.Join(nfd, "kopyalar")) {
			t.Fatal("views root not made yet in the other spelling not seen")
		}
	})

	t.Run("views root not made yet inside the store", func(t *testing.T) {
		store := filepath.Join(t.TempDir(), "ekler")
		if err := os.Mkdir(store, 0o700); err != nil {
			t.Fatal(err)
		}
		if !conflict(filepath.Join(store, "görünüm", "kopya"), store) {
			t.Fatal("views root inside the store not seen")
		}
	})

	t.Run("neither made yet, non-ASCII names differ only in form", func(t *testing.T) {
		state := t.TempDir()
		store := filepath.Join(state, "çekler")
		views := filepath.Join(state, "çekler", "kopya")
		if !conflict(views, store) || !conflict(store, views) {
			t.Fatal("uncertain names not taken as a conflict")
		}
	})

	t.Run("separate siblings", func(t *testing.T) {
		state := t.TempDir()
		for _, pair := range [][2]string{
			{"ekler", "kopyalar"},
			{"çekler-1", "çekler-2"},
		} {
			a, b := filepath.Join(state, pair[0]), filepath.Join(state, pair[1])
			for _, dir := range []string{a, b} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if conflict(a, b) || conflict(b, a) {
				t.Fatalf("%v: siblings taken as a conflict", pair)
			}
		}
		// ASCII names not made yet beside each other.
		if conflict(filepath.Join(state, "yeni-kopya", "v"), filepath.Join(state, "yeni-ekler")) {
			t.Fatal("ASCII siblings not made yet taken as a conflict")
		}
	})
}
