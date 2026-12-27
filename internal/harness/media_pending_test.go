package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/mediastore"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
)

func savePaused(t *testing.T, s *pending.Store, session string, messages []Message) {
	t.Helper()
	raw, err := MarshalMessages(messages)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(pending.Session{SessionID: session, ApprovalID: "a-" + session, Messages: raw,
		PendingCall: tools.Call{ID: "c", Name: "Bash"}}); err != nil {
		t.Fatal(err)
	}
}

// The media sweep keeps every image a paused turn refers to - parked or
// claimed by a resume in flight - even when it is past retention and the
// oldest over the size bound; the rest is swept as before.
func TestSweepKeepsImagesOfPausedTurns(t *testing.T) {
	base := t.TempDir()
	ps, err := pending.NewStore(filepath.Join(base, "pending"))
	if err != nil {
		t.Fatal(err)
	}
	media, err := mediastore.Open(filepath.Join(base, "media"))
	if err != nil {
		t.Fatal(err)
	}
	put := func(content string, age time.Duration) string {
		d, err := media.PutMedia([]byte(strings.Repeat(content, 100)))
		if err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(filepath.Join(media.Dir(), d[:2], d), when, when); err != nil {
			t.Fatal(err)
		}
		return d
	}
	parked := put("p", mediastore.Retention+time.Hour)
	claimed := put("c", 25*24*time.Hour)
	expired := put("e", mediastore.Retention+time.Hour)
	old := put("o", 20*24*time.Hour)

	ref := func(d string) []Message {
		return []Message{
			{Role: RoleUser, Content: "bak"},
			{Role: RoleTool, ToolCallID: "r", Content: "a.png", Media: []MediaRef{{MIME: "image/png", SHA256: d, Width: 1, Height: 1, Bytes: 100}}},
		}
	}
	savePaused(t, ps, "parked", ref(parked))
	savePaused(t, ps, "claimed", ref(claimed))
	if _, err := ps.Claim("claimed"); err != nil {
		t.Fatal(err)
	}

	protected := PendingMediaDigests(ps)
	if _, err := mediastore.OpenWithOptions(media.Dir(), mediastore.Options{
		Limits: mediastore.Limits{MaxTotalBytes: 150}, Protected: protected}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		d    string
		want bool
	}{{"parked", parked, true}, {"claimed", claimed, true}, {"expired", expired, false}, {"old", old, false}} {
		if _, err := media.ReadMedia(c.d); (err == nil) != c.want {
			t.Errorf("%s: present = %v, want %v", c.name, err == nil, c.want)
		}
	}

	// An unreadable paused session makes the set fail (the sweep is then
	// skipped) rather than leave its images unprotected.
	if err := os.WriteFile(filepath.Join(ps.Dir(), "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := protected(); err == nil {
		t.Fatal("protected set ignored an unreadable paused session")
	}
	if keep, err := PendingMediaDigests(nil)(); err != nil || len(keep) != 0 {
		t.Fatalf("nil store = %v, %v", keep, err)
	}
}
