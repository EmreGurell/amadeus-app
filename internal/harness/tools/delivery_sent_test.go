package tools

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func holds(body io.ReaderAt, size int64, want string) bool {
	if body == nil {
		return true
	}
	data, err := io.ReadAll(io.NewSectionReader(body, 0, size))
	return err == nil && string(data) == want
}

// Fix round 1: files an earlier part sent are answered as sent though the turn
// is full, nothing stored or counted; others are refused. One that waits for a
// card is known by its name until it is read.
func TestSendFileAnswersWhatTheTurnSentBefore(t *testing.T) {
	f := newSendFixture(t)
	f.answer = true
	f.host.Sent = SendFileTurnMax
	f.host.Delivered = func(caption string, files []DeliveredFile) ([]SentFile, bool) {
		if caption != "" || len(files) != 1 || files[0].Name != "a.txt" || !holds(files[0].Body, files[0].Size, "bir") {
			return nil, false
		}
		return []SentFile{{AttachmentID: "eski", Name: "a.txt", Size: 3}}, true
	}
	f.write(t, "a.txt", "bir")
	if res := f.send("a.txt"); res.IsError || !strings.Contains(res.Output, `"name":"a.txt","size":3`) {
		t.Fatalf("inside %+v", res)
	}
	outside := filepath.Join(f.outside, "a.txt")
	f.write(t, outside, "bir")
	if res := f.send(outside); res.IsError || len(f.cards) != 1 {
		t.Fatalf("outside %+v, %d cards", res, len(f.cards))
	}
	if len(f.published) != 0 || f.storeN != 0 || f.host.Limiter.check("s1", SendFileHourMax, SendFileHourBytes, f.host.now()) != "" {
		t.Fatalf("published %d, stored %d, or the hour was spent", len(f.published), f.storeN)
	}
	// The same name with another content is only known once the card is
	// answered; another name opens none.
	f.write(t, outside, "iki")
	f.nothing(t, f.send(outside))
	f.write(t, "b.txt", "bir")
	f.nothing(t, f.send("b.txt"))
	if len(f.cards) != 2 {
		t.Fatalf("cards %q", f.cards)
	}
}

func TestArtifactAnswersWhatTheTurnPublishedBefore(t *testing.T) {
	f := newArtifactFixture(t)
	f.host.Sent = ArtifactTurnMax
	f.host.Delivered = func(id, title string, page io.ReaderAt, size int64) (StoredArtifact, bool) {
		return StoredArtifact{ArtifactID: "art_eski", Version: 1}, id == "" && title == "Rapor" && holds(page, size, "<p>A</p>")
	}
	f.write(t, "a.html", "<p>A</p>")
	f.write(t, "b.html", "<p>B</p>")
	run := func(source, value string) Result {
		input, _ := json.Marshal(map[string]string{"action": "publish", "title": "Rapor", source: value})
		return NewArtifact(f.wd, f.host).Execute(context.Background(), input)
	}
	for source, value := range map[string]string{"html": "<p>A</p>", "path": "a.html"} {
		if res := run(source, value); res.IsError || !strings.Contains(res.Output, `"artifact_id":"art_eski","version":1`) {
			t.Fatalf("%s: %+v", source, res)
		}
	}
	for source, value := range map[string]string{"html": "<p>B</p>", "path": "b.html"} {
		if res := run(source, value); !res.IsError || !strings.Contains(res.Output, "bu turda en çok 10") {
			t.Fatalf("%s: %+v", source, res)
		}
	}
	if f.storeN != 0 || f.host.Limiter.check("s1", ArtifactHourBytes, f.host.now()) != "" {
		t.Fatalf("stored %d, or the hour was spent", f.storeN)
	}
}

// H7.3e-1a: a turn that runs in parts keeps its count of notices, and a notice
// an earlier part sent is answered as sent without being sent again.
func TestNotifyUserCountsWhatTheTurnSentBefore(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	var sent []Notice
	host := &NoticeHost{SessionID: "rm-1", Sent: NoticeTurnMax - 1, Now: func() time.Time { return now },
		Publish:   func(_ context.Context, n Notice) error { sent = append(sent, n); return nil },
		Delivered: func(title, message string) bool { return title == "" && message == "başladım" }}
	tool := NewNotifyUser(host)
	call := func(message string) Result {
		now = now.Add(time.Minute)
		return tool.Execute(context.Background(), json.RawMessage(`{"message":"`+message+`"}`))
	}
	if r := call("başladım"); r.IsError || len(sent) != 0 {
		t.Fatalf("the earlier one %+v, %d sent", r, len(sent))
	}
	if r := call("yeni"); r.IsError || len(sent) != 1 {
		t.Fatalf("a new one %+v, %d sent", r, len(sent))
	}
	if r := call("fazla"); !r.IsError || !strings.Contains(r.Output, "bu turda en çok 5") || len(sent) != 1 {
		t.Fatalf("one too many %+v, %d sent", r, len(sent))
	}
	// The earlier one is still there when the bound is reached.
	if r := call("başladım"); r.IsError || len(sent) != 1 {
		t.Fatalf("the earlier one again %+v, %d sent", r, len(sent))
	}
}
