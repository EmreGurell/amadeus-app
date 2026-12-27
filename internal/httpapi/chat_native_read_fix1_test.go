//go:build !windows

package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// H3.6e fix 1: a failed setup keeps the shared views; a stored list is bounded
// and checked before any entry is resolved.

// A turn whose setup fails takes back its record, never a view: chat A makes
// the shared copy, chat B is handed it, A's Build fails, and B still reads
// it.
func TestNativeChatFailedSetupKeepsTheSharedCopy(t *testing.T) {
	f := newNativeChatFixture(t)
	shared := f.uploadAttachment(t, "ortak.txt", "text/plain", bigText("ORTAK-8181"), "")
	view := f.viewPath(shared)
	f.llm.queue(sseTools(readCall(t, "b_read", view, map[string]any{"limit": 1})), sseText("okudum"))
	recordsBefore := len(chatRecordFiles(t, f.sessions))

	var calls atomic.Int32
	bReady, aFailed, bDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var bBody string
	var bCode int
	secretsOff := f.secrets + ".off"
	f.sessions.beforeNativeBuild = func() {
		switch calls.Add(1) {
		case 1: // A: its view is made; B is handed it before A fails.
			if _, err := os.Lstat(filepath.Dir(view)); err != nil {
				t.Errorf("A made no copy: %v", err)
			}
			go func() {
				defer close(bDone)
				rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{shared.ID}, "workdir": nil}))
				bCode, bBody = rec.Code, rec.Body.String()
			}()
			select {
			case <-bReady:
			case <-time.After(10 * time.Second):
				t.Error("B never reached its Build")
			}
			// A's Build fails: its account's key is gone.
			if err := os.Rename(f.secrets, secretsOff); err != nil {
				t.Error(err)
			}
		case 2: // B: set up, waits for A's failure before it builds.
			close(bReady)
			<-aFailed
		}
	}
	defer func() { f.sessions.beforeNativeBuild = nil }()
	recA := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"attachments": []string{shared.ID}, "workdir": nil}))
	if recA.Code != http.StatusBadRequest {
		close(aFailed)
		t.Fatalf("A: %d %s", recA.Code, recA.Body.String())
	}
	if _, ok := checkReadView(shared.ID, filepath.Dir(view), "ek.txt", shared.Size); !ok {
		t.Error("A's failure took the shared copy")
	}
	if err := os.Rename(secretsOff, f.secrets); err != nil {
		t.Fatal(err)
	}
	close(aFailed)
	<-bDone
	events := decodeTurnEvents(t, bBody)
	if bCode != http.StatusOK || len(eventsOfTypeTurn(events, "done")) != 1 {
		t.Fatalf("B: %d %s", bCode, turnEventTypes(events))
	}
	if got := f.toolResults(t, 1)["b_read"]; !strings.Contains(got, "ORTAK-8181") {
		t.Fatalf("B cannot read the shared copy: %q", got)
	}
	// A left no record; B's is its own.
	if got := len(chatRecordFiles(t, f.sessions)); got != recordsBefore+1 {
		t.Fatalf("records %d, before %d", got, recordsBefore)
	}
	if record := recordFile(t, f, events[0].CLISessionID); !strings.Contains(record, shared.ID) {
		t.Fatalf("B's record %s", record)
	}
}

// A resumed chat's stored list is bounded and checked before any entry is
// looked up: of 40 entries at most maxNativeReadAttachments are resolved; an
// id not in the store's form, an entry with a turn id the gateway does not
// write, and an image's id are no root (Read and ReadMediaFile open nothing
// of the image); the turn runs, and the record keeps only what was handed
// out.
func TestNativeChatStoredReadListIsChecked(t *testing.T) {
	f := newImageChat(t, imageModels)
	big := f.uploadAttachment(t, "buyuk.txt", "text/plain", bigText("BUYUK-9292"), "")
	dropped := f.uploadAttachment(t, "dusen.txt", "text/plain", bigText("DUSEN-9393"), "")
	pic := noisyPNG(t, 3, 12, 12)
	img := f.uploadAttachment(t, "resim.png", "image/png", string(pic), "")
	f.llm.queue(sseText("bir"))
	session, _, _ := f.nativeChatFixture.runTurn(t, map[string]any{"attachments": []string{big.ID}, "model": "vendor/goren"})

	f.sessions.mu.Lock()
	var rec *chatSession
	for _, r := range f.sessions.records {
		if r.ProviderID == session.CLISessionID {
			rec = r
		}
	}
	f.sessions.mu.Unlock()
	stored := f.sessions.readAttachmentsOf(rec)
	if len(stored) != 1 || stored[0].ID != big.ID {
		t.Fatalf("stored %+v", stored)
	}
	var list []nativeReadAttachment
	for i := 0; i < 33; i++ {
		id, err := newAttachmentID()
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, nativeReadAttachment{ID: id, TurnID: "turn-ap-0123456789abcdef"})
	}
	list = append(list,
		nativeReadAttachment{ID: "../../" + big.ID[6:]},
		nativeReadAttachment{ID: ""},
		nativeReadAttachment{ID: big.ID + "a"},
		nativeReadAttachment{ID: strings.Repeat("/", 32)},
		nativeReadAttachment{ID: dropped.ID, TurnID: "turn-../" + strings.Repeat("x", 80)},
		nativeReadAttachment{ID: img.ID, TurnID: "turn-ap-1"},
		stored[0],
	)
	if len(list) != 40 {
		t.Fatalf("%d entries", len(list))
	}
	if err := f.sessions.setNativeRecord(rec, false, "", &list); err != nil {
		t.Fatal(err)
	}
	var lookups []string
	var mu sync.Mutex
	f.sessions.readAttachmentLookup = func(id string) {
		mu.Lock()
		lookups = append(lookups, id)
		mu.Unlock()
	}
	defer func() { f.sessions.readAttachmentLookup = nil }()

	imgView := f.viewPath(img)
	f.llm.queue(sseTools(
		readCall(t, "big", f.viewPath(big), map[string]any{"limit": 1}),
		readCall(t, "img_read", imgView, nil),
		llmCall{"img_media", "ReadMediaFile", toolInput(t, map[string]any{"path": imgView})},
		llmCall{"img_store", "ReadMediaFile", toolInput(t, map[string]any{"path": img.Path})},
		readCall(t, "dropped", f.viewPath(dropped), nil),
	), sseText("iki"))
	f.nativeChatFixture.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "model": "vendor/goren", "prompt": "eskiler"})

	mu.Lock()
	got := append([]string(nil), lookups...)
	mu.Unlock()
	if len(got) != maxNativeReadAttachments {
		t.Fatalf("%d lookups, want %d", len(got), maxNativeReadAttachments)
	}
	for _, id := range got {
		if !validAttachmentID(id) || id == dropped.ID {
			t.Fatalf("looked up %q", id)
		}
	}
	results := f.toolResults(t, 2)
	if !strings.Contains(results["big"], "BUYUK-9292") || strings.Contains(results["dropped"], "DUSEN-9393") {
		t.Fatalf("results %q / %q", results["big"], results["dropped"])
	}
	for _, id := range []string{img.ID, dropped.ID} {
		if _, err := os.Lstat(filepath.Join(f.attachments.readViewsDir(), id)); !os.IsNotExist(err) {
			t.Fatalf("a view was made for %s: %v", id, err)
		}
	}
	for _, u := range providerUsers(t, f.llm.request(t, 2)) {
		if len(u.images) != 0 {
			t.Fatalf("the image reached the model: %d images", len(u.images))
		}
	}
	if after := f.sessions.readAttachmentsOf(rec); len(after) != 1 || after[0] != stored[0] {
		t.Fatalf("record list after the turn %+v", after)
	}
}

// A branch's inherited list is bounded and checked the same way; the turn id
// check takes the gateway's ids and nothing else.
func TestNativeForkReadsAreBounded(t *testing.T) {
	var reads []nativeReadAttachment
	for i := 0; i < 20; i++ {
		id, err := newAttachmentID()
		if err != nil {
			t.Fatal(err)
		}
		reads = append(reads, nativeReadAttachment{ID: id, TurnID: "turn-ap-1"})
	}
	reads = append(reads, nativeReadAttachment{ID: "../x"}, nativeReadAttachment{ID: reads[0].ID, TurnID: "turn-ap-\n"})
	got := nativeForkReads(reads, nil, nil)
	if len(got) != maxNativeReadAttachments || got[0] != reads[4] || got[len(got)-1] != reads[19] {
		t.Fatalf("fork reads %d: %+v", len(got), got)
	}
	for _, id := range []string{"", "turn-ap-0123456789abcdef", "turn-ap-1700000000000000000"} {
		if !validNativeReadTurnID(id) {
			t.Errorf("%q refused", id)
		}
	}
	for _, id := range []string{"turn-", "ap-1", "turn-a/b", "turn-" + strings.Repeat("a", 60), "turn-ç"} {
		if validNativeReadTurnID(id) {
			t.Errorf("%q taken", id)
		}
	}
}

// The chat records' directory is out of the file tools' reach for a chat
// whose folder holds the state directory: its records and native
// conversations can be neither read nor written. The read views (beside it)
// still open for the turn they are given to.
func TestNativeChatRecordsAreProtected(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, _ := f.firstTurn(t)
	record := filepath.Join(f.sessions.dir, chatAlias(cli, "openai-compat")+".json")
	before := recordFile(t, f, cli)
	state := filepath.Dir(f.sessions.dir)
	realState, err := filepath.EvalSymlinks(state)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(f.attachments.readViewsDir()) != realState {
		t.Fatalf("views root %s, records %s", f.attachments.readViewsDir(), f.sessions.dir)
	}
	f.llm.queue(sseTools(
		readCall(t, "r_rec", record, nil),
		llmCall{"w_rec", "Write", toolInput(t, map[string]any{"path": record, "content": "{}"})},
		llmCall{"e_rec", "Edit", toolInput(t, map[string]any{"path": record, "old_string": "\"id\"", "new_string": "\"x\""})},
		llmCall{"g_rec", "Grep", toolInput(t, map[string]any{"pattern": "read_attachments|history", "path": f.sessions.dir})},
		llmCall{"glob", "Glob", toolInput(t, map[string]any{"pattern": "chat-stream/**/*"})},
	), sseText("tamam"))
	f.runTurn(t, map[string]any{"workdir": state, "prompt": "kayıtlar"})
	results := f.toolResults(t, 2)
	for _, id := range []string{"r_rec", "w_rec", "e_rec", "g_rec"} {
		if !strings.Contains(results[id], "harness durum dizini") {
			t.Errorf("%s = %q, want refused", id, results[id])
		}
	}
	if strings.Contains(results["glob"], ".json") {
		t.Errorf("glob listed the records: %q", results["glob"])
	}
	if got := recordFile(t, f, cli); got != before {
		t.Fatalf("record changed: %s", got)
	}
}
