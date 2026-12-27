package pending

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(filepath.Join(t.TempDir(), "pending"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func sample(sessionID, approvalID string) Session {
	return Session{
		SessionID:  sessionID,
		ApprovalID: approvalID,
		AgentID:    "hera",
		AccountID:  "ollama-1",
		Brand:      "ollama",
		Model:      "qwen3:8b",
		WorkDir:    "/tmp/work",
		Messages:   json.RawMessage(`[{"role":"user","content":"merhaba"}]`),
		PendingCall: tools.Call{
			ID:    "call-1",
			Name:  "Bash",
			Input: json.RawMessage(`{"command":"go test ./..."}`),
		},
		Request: approval.Request{
			ID:         approvalID,
			SessionID:  sessionID,
			Tool:       "Bash",
			Signatures: []string{"Bash:go test"},
			Risk:       approval.RiskExec,
			Summary:    "go test ./...",
		},
	}
}

// sameJSON compares two raw JSON documents by value.
func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		t.Fatalf("sol taraf çözümlenemedi: %v", err)
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		t.Fatalf("sağ taraf çözümlenemedi: %v", err)
	}
	x, _ := json.Marshal(av)
	y, _ := json.Marshal(bv)
	return string(x) == string(y)
}

func TestSaveLoadRoundTrip(t *testing.T) {
	s := newStore(t)
	want := sample("sess-1", "ap-abc")

	if err := s.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := s.Load("sess-1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got.SessionID != want.SessionID || got.ApprovalID != want.ApprovalID {
		t.Errorf("kimlikler round-trip etmedi: %+v", got)
	}
	if got.WorkDir != want.WorkDir {
		t.Errorf("WorkDir = %q, want %q", got.WorkDir, want.WorkDir)
	}
	if got.Model != want.Model || got.Brand != want.Brand || got.AccountID != want.AccountID {
		t.Errorf("hesap/model alanları kayboldu: %+v", got)
	}
	// Compared semantically, not byte-for-byte: the file is written indented,
	// which re-indents embedded raw JSON with it.
	if got.PendingCall.Name != "Bash" {
		t.Errorf("PendingCall.Name = %q", got.PendingCall.Name)
	}
	if !sameJSON(t, got.PendingCall.Input, want.PendingCall.Input) {
		t.Errorf("PendingCall.Input = %s", got.PendingCall.Input)
	}
	if len(got.Request.Signatures) != 1 || got.Request.Signatures[0] != "Bash:go test" {
		t.Errorf("imzalar kayboldu: %+v", got.Request)
	}
	if !sameJSON(t, got.Messages, want.Messages) {
		t.Errorf("Messages = %s", got.Messages)
	}
	if got.CreatedAt.IsZero() {
		t.Error("CreatedAt boş - Save zaman damgası koymalı")
	}
}

func TestSaveLoadAcceptsBrandParticipantSessionID(t *testing.T) {
	s := newStore(t)
	want := sample("rm-team.~brand-codex", "ap-brand")
	if err := s.Save(want); err != nil {
		t.Fatalf("Save brand session: %v", err)
	}
	got, err := s.Load(want.SessionID)
	if err != nil || got.SessionID != want.SessionID {
		t.Fatalf("Load brand session = %+v, err=%v", got, err)
	}
}

// The file is evidence a human may have to read to understand why a session
// is stuck, so it must not be spelled in Go field names.
func TestSaveWritesReadableJSON(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-1", "ap-abc")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(s.Dir(), "sess-1.json"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	for _, key := range []string{`"session_id"`, `"approval_id"`, `"pending_tool_call"`, `"workdir"`, `"created_at"`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("%s dosyada yok:\n%s", key, data)
		}
	}
	if strings.Contains(string(data), `"SessionID"`) {
		t.Error("Go alan adları dosyaya sızdı")
	}
}

func TestSaveOverwritesEarlierState(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-1", "ap-one")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := s.Save(sample("sess-1", "ap-two")); err != nil {
		t.Fatalf("Save (ikinci): %v", err)
	}

	got, err := s.Load("sess-1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.ApprovalID != "ap-two" {
		t.Errorf("ApprovalID = %q, want ap-two", got.ApprovalID)
	}
	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("aynı oturum iki dosya bıraktı: %d", len(list))
	}
}

// Save renames a complete file into place, so no temp file may survive it -
// otherwise List would trip over debris from every pause.
func TestSaveLeavesNoTempFiles(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-1", "ap-abc")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	entries, err := os.ReadDir(s.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "sess-1.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dizinde beklenmeyen dosyalar: %v", names)
	}
}

func TestByApprovalFindsSessionAfterRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pending")
	first, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := first.Save(sample("sess-a", "ap-aaa")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := first.Save(sample("sess-b", "ap-bbb")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// A brand-new Store over the same directory is what a restarted gateway
	// sees: no memory of the request, only the file.
	restarted, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore (restart): %v", err)
	}
	got, err := restarted.ByApproval("ap-bbb")
	if err != nil {
		t.Fatalf("ByApproval: %v", err)
	}
	if got.SessionID != "sess-b" {
		t.Errorf("SessionID = %q, want sess-b", got.SessionID)
	}
}

func TestByApprovalUnknownIsNotFound(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-a", "ap-aaa")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := s.ByApproval("ap-yok"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	if _, err := s.ByApproval(""); !errors.Is(err, ErrNotFound) {
		t.Errorf("boş kimlik için err = %v, want ErrNotFound", err)
	}
}

func TestClaimHasExactlyOneWinner(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-race", "ap-race")); err != nil {
		t.Fatalf("Save: %v", err)
	}

	const contenders = 32
	start := make(chan struct{})
	results := make(chan struct {
		sess Session
		err  error
	}, contenders)
	var wg sync.WaitGroup
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			sess, err := s.Claim("sess-race")
			results <- struct {
				sess Session
				err  error
			}{sess: sess, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	winners := 0
	var claimed Session
	for result := range results {
		switch {
		case result.err == nil:
			winners++
			claimed = result.sess
		case errors.Is(result.err, ErrNotFound):
		default:
			t.Errorf("Claim beklenmeyen hata verdi: %v", result.err)
		}
	}
	if winners != 1 {
		t.Fatalf("kazanan = %d, want 1", winners)
	}
	if claimed.SessionID != "sess-race" {
		t.Errorf("claim edilen session = %q", claimed.SessionID)
	}
	if err := s.ReleaseClaim(claimed); err != nil {
		t.Fatalf("ReleaseClaim: %v", err)
	}
}

func TestRestoreClaimMakesFailedResumePendingAgain(t *testing.T) {
	s := newStore(t)
	want := sample("sess-restore", "ap-restore")
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.Claim(want.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreClaim(claimed); err != nil {
		t.Fatal(err)
	}
	got, err := s.ByApproval(want.ApprovalID)
	if err != nil || got.SessionID != want.SessionID {
		t.Fatalf("restored session = %+v, err=%v", got, err)
	}
	entries, err := os.ReadDir(s.Dir())
	if err != nil || len(entries) != 1 || entries[0].Name() != "sess-restore.json" {
		t.Fatalf("restored files = %+v, err=%v", entries, err)
	}
}

func TestListIgnoresClaimedSessions(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-claimed", "ap-claimed")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	claimed, err := s.Claim("sess-claimed")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	t.Cleanup(func() { _ = s.ReleaseClaim(claimed) })

	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("claim edilmiş oturum listelendi: %+v", list)
	}

	entries, err := os.ReadDir(s.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".claimed-") {
		t.Fatalf("claim dosyası bulunamadı: %+v", entries)
	}
}

// A session claimed by another process between Conversations' ReadDir and
// its read moves to a ".claimed-*" name the listing has not seen; its
// conversation (and so the images the media sweep must keep) is still
// returned, or the call fails so the sweep is skipped - never left out.
func TestConversationsSeesSessionClaimedMidListing(t *testing.T) {
	s := newStore(t)
	sess := sample("sess-mid", "ap-mid")
	sess.Messages = json.RawMessage(`[{"role":"tool","media":[{"sha256":"digest-mid"}]}]`)
	if err := s.Save(sess); err != nil {
		t.Fatalf("Save: %v", err)
	}
	t.Cleanup(func() { conversationsListedHook = nil })

	var claimed Session
	conversationsListedHook = func() {
		conversationsListedHook = nil
		c, err := s.Claim("sess-mid")
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		claimed = c
	}
	convs, err := s.Conversations()
	if err != nil {
		t.Fatalf("Conversations: %v", err)
	}
	if claimed.claimPath == "" {
		t.Fatal("kanca çalışmadı")
	}
	if len(convs) != 1 || !strings.Contains(string(convs[0]), "digest-mid") {
		t.Fatalf("listeleme sırasında claim edilen oturum kayboldu: %q", convs)
	}

	// A store that never holds still yields an error, not a partial set.
	conversationsListedHook = func() {
		if claimed.claimPath != "" {
			if err := s.RestoreClaim(claimed); err != nil {
				t.Fatalf("RestoreClaim: %v", err)
			}
			claimed = Session{}
			return
		}
		c, err := s.Claim("sess-mid")
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		claimed = c
	}
	if convs, err := s.Conversations(); err == nil {
		t.Fatalf("sürekli değişen dizin hata vermedi: %q", convs)
	}
}

func TestLoadMissingIsNotFound(t *testing.T) {
	s := newStore(t)
	if _, err := s.Load("yok"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestListIsOldestFirst(t *testing.T) {
	s := newStore(t)
	now := time.Now()

	newer := sample("sess-new", "ap-new")
	newer.CreatedAt = now
	older := sample("sess-old", "ap-old")
	older.CreatedAt = now.Add(-time.Hour)

	if err := s.Save(newer); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := s.Save(older); err != nil {
		t.Fatalf("Save: %v", err)
	}

	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 || list[0].SessionID != "sess-old" {
		t.Fatalf("sıra yanlış: %+v", list)
	}
}

// One unreadable file must not hide the healthy sessions behind it: the whole
// point of this store is that a paused run never silently disappears.
func TestListReportsBrokenFileButKeepsHealthyOnes(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-ok", "ap-ok")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir(), "sess-bad.json"), []byte("{bozuk"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	list, err := s.List()
	if err == nil {
		t.Fatal("bozuk dosya sessizce yutuldu, hata bekleniyordu")
	}
	if !strings.Contains(err.Error(), "sess-bad.json") {
		t.Errorf("hata bozuk dosyayı adlandırmıyor: %v", err)
	}
	if len(list) != 1 || list[0].SessionID != "sess-ok" {
		t.Errorf("sağlam oturum kayboldu: %+v", list)
	}
}

func TestListIgnoresNonJSONEntries(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-ok", "ap-ok")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir(), "README"), []byte("not a session"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Mkdir(filepath.Join(s.Dir(), "sub.json"), 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Errorf("List = %d oturum, want 1", len(list))
	}
}

func TestDeleteRetiresSessionAndIsIdempotent(t *testing.T) {
	s := newStore(t)
	if err := s.Save(sample("sess-1", "ap-abc")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := s.Delete("sess-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Load("sess-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("silinen oturum hâlâ okunuyor: %v", err)
	}
	// Two callers racing to clean up is normal; the second must not fail.
	if err := s.Delete("sess-1"); err != nil {
		t.Errorf("ikinci Delete hata verdi: %v", err)
	}
}

// Session ids come from clients and this is the one place they reach the
// filesystem, so the traversal check is the security boundary.
func TestRejectsSessionIDsThatEscapeTheDirectory(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{
		"../escape",
		"../../.ssh/authorized_keys",
		"sub/dir",
		"..",
		".",
		"with space",
		"",
		"   ",
		"nul\x00byte",
	} {
		if err := s.Save(sample(id, "ap-x")); err == nil {
			t.Errorf("Save(%q) kabul edildi, reddedilmeliydi", id)
		}
		if _, err := s.Load(id); err == nil {
			t.Errorf("Load(%q) kabul edildi, reddedilmeliydi", id)
		}
		if err := s.Delete(id); err == nil {
			t.Errorf("Delete(%q) kabul edildi, reddedilmeliydi", id)
		}
		if _, err := s.Claim(id); err == nil {
			t.Errorf("Claim(%q) kabul edildi, reddedilmeliydi", id)
		}
	}
}

func TestAcceptsOrdinarySessionIDs(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{"sess-1", "ABC_123", "a.b.c", "01H8XYZ"} {
		if err := s.Save(sample(id, "ap-x")); err != nil {
			t.Errorf("Save(%q): %v", id, err)
		}
	}
}

func TestNewStoreRequiresDirectory(t *testing.T) {
	if _, err := NewStore(""); err == nil {
		t.Error("boş dizin kabul edildi")
	}
}
