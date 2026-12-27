package httpapi

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Symbolic links in the attachment store, and what a paired device learns from
// a broken record (H3.6a review 1).

const outsideMarker = "dis-dosya-isareti-6262"

// linkAttachment replaces a stored attachment's file, or its whole directory,
// with a link to a copy outside the store that holds outsideMarker.
func linkAttachment(t *testing.T, a Attachment, wholeDir bool) {
	t.Helper()
	outside := t.TempDir()
	target := filepath.Join(outside, a.Name)
	if err := os.WriteFile(target, []byte(outsideMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	link := a.Path
	if wholeDir {
		meta, err := os.ReadFile(filepath.Join(filepath.Dir(a.Path), ".metadata.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, ".metadata.json"), meta, 0o600); err != nil {
			t.Fatal(err)
		}
		link, target = filepath.Dir(a.Path), outside
	}
	if err := os.RemoveAll(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestNativeChatRefusesLinkedAttachments(t *testing.T) {
	for name, wholeDir := range map[string]bool{"file": false, "directory": true} {
		t.Run(name, func(t *testing.T) {
			f := newNativeChatFixture(t)
			owners := f.uploadAttachment(t, "sahip.txt", "text/plain", "içerik", "")
			mine := f.uploadAttachment(t, "benim.txt", "text/plain", "içerik", "dev-a")
			linkAttachment(t, owners, wholeDir)
			linkAttachment(t, mine, wholeDir)
			// The store resolves both: the refusal is the reader's.
			if _, err := f.attachments.Resolve([]string{owners.ID, mine.ID}); err != nil {
				t.Fatalf("resolve: %v", err)
			}
			before := f.trace(t)
			logged := captureLog(t)

			rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{owners.ID}}))
			body := rec.Body.String()
			if rec.Code != http.StatusBadRequest || !strings.Contains(body, errNativeTextUnreadable.message) {
				t.Fatalf("owner: %d %s", rec.Code, body)
			}
			if strings.Contains(body, f.attachments.Dir()) || strings.Contains(body, owners.Name) {
				t.Fatalf("answer names the file: %s", body)
			}

			device := f.doAs(t, "dev-a", http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{mine.ID}}))
			missing := f.doAs(t, "dev-a", http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{strings.Repeat("m", 32)}}))
			if device.Code != http.StatusBadRequest || device.Code != missing.Code || device.Body.String() != missing.Body.String() {
				t.Fatalf("device: %d %q, missing: %d %q", device.Code, device.Body.String(), missing.Code, missing.Body.String())
			}

			if all := body + device.Body.String() + logged.String(); strings.Contains(all, outsideMarker) {
				t.Fatalf("the outside file's content shows: %s", all)
			}
			if got := f.trace(t); got != before || got.requests != 0 {
				t.Fatalf("refused turns left a trace or reached the provider: %+v, before %+v", got, before)
			}
			if f.attachmentSent(t, owners.ID) || f.attachmentSent(t, mine.ID) {
				t.Fatal("a refused turn marked a file sent")
			}
		})
	}
}

// A text too large to embed is refused too: its path would go to the CLI.
func TestBridgeAndOllamaRefuseLinkedTextAttachments(t *testing.T) {
	sizes := map[string]string{"small": "içerik", "large": strings.Repeat("l", int(maxEmbeddedTextFileBytes)+1)}
	for name, wholeDir := range map[string]bool{"file": false, "directory": true} {
		for size, content := range sizes {
			t.Run(name+" "+size, func(t *testing.T) {
				f := newNativeChatFixture(t)
				a := f.uploadAttachment(t, "bag.txt", "text/plain", content, "")
				linkAttachment(t, a, wholeDir)

				prompt, roots, err := appendBridgeTextAttachments("bak", []Attachment{a})
				if err == nil || err.Error() != "text attachment bag.txt is not a regular file" || prompt != "" || roots != nil {
					t.Fatalf("bridge: %q %v %v", prompt, roots, err)
				}
				turn := &chatTurn{attachments: []Attachment{a}}
				sections, _, err := turn.collectOllamaAttachments()
				if !errors.Is(err, errStoredAttachmentNotRegular) || sections != nil {
					t.Fatalf("ollama: %q %v", sections, err)
				}
			})
		}
	}
}

// A file or directory swapped between the stat and the open is not read.
func TestStoredAttachmentSwappedBeforeOpen(t *testing.T) {
	swaps := map[string]func(*testing.T, Attachment){
		"file link":      func(t *testing.T, a Attachment) { linkAttachment(t, a, false) },
		"directory link": func(t *testing.T, a Attachment) { linkAttachment(t, a, true) },
		"another file": func(t *testing.T, a Attachment) {
			other := filepath.Join(t.TempDir(), "baska")
			if err := os.WriteFile(other, []byte(outsideMarker), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(other, a.Path); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			f := newNativeChatFixture(t)
			a := f.uploadAttachment(t, "degisen.txt", "text/plain", "içerik", "")
			stored, err := statStoredAttachment(a.Path)
			if err != nil {
				t.Fatal(err)
			}
			swap(t, a)
			if file, err := stored.open(); err == nil {
				_ = file.Close()
				t.Fatal("opened a swapped file")
			}
		})
	}
}

// A device hears the same, byte for byte, about a broken record, an unreadable
// one, a missing file and another device's; the owner still learns that the
// file could not be read.
func TestNativeChatDeviceBrokenRecordAnswersAsUnknown(t *testing.T) {
	f := newNativeChatFixture(t)
	broken := f.uploadAttachment(t, "bozuk.txt", "text/plain", "içerik", "dev-a")
	unreadable := f.uploadAttachment(t, "okunmaz.txt", "text/plain", "içerik", "dev-b")
	foreign := f.uploadAttachment(t, "onun.txt", "text/plain", "içerik", "dev-b")
	if err := os.WriteFile(filepath.Join(filepath.Dir(broken.Path), ".metadata.json"), []byte("{bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory where the record should be: reading it fails for any user.
	record := filepath.Join(filepath.Dir(unreadable.Path), ".metadata.json")
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(record, 0o700); err != nil {
		t.Fatal(err)
	}
	logged := captureLog(t)

	send := func(device, id string) (int, string, string) {
		rec := f.doAs(t, device, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{id}}))
		return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()
	}
	wantCode, wantType, wantBody := send("dev-a", strings.Repeat("m", 32))
	if wantCode != http.StatusBadRequest || !strings.Contains(wantBody, unknownDeviceAttachmentMessage) {
		t.Fatalf("missing: %d %s", wantCode, wantBody)
	}
	for name, id := range map[string]string{"broken": broken.ID, "unreadable": unreadable.ID, "foreign": foreign.ID} {
		if code, kind, body := send("dev-a", id); code != wantCode || kind != wantType || body != wantBody {
			t.Errorf("%s: %d %s %q, missing: %d %s %q", name, code, kind, body, wantCode, wantType, wantBody)
		}
	}
	if !strings.Contains(logged.String(), "cihaz eki çözülemedi") {
		t.Errorf("the cause is not logged: %q", logged.String())
	}
	for _, id := range []string{broken.ID, unreadable.ID} {
		if code, _, body := send("", id); code != http.StatusBadRequest || !strings.Contains(body, errNativeAttachmentStore.message) || strings.Contains(body, f.attachments.Dir()) {
			t.Errorf("owner: %d %s", code, body)
		}
	}
	if f.llm.count() != 0 {
		t.Fatal("a refused turn reached the provider")
	}
}
