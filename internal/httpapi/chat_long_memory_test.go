package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
)

func (c *memoryChat) archive(t *testing.T, line string) {
	t.Helper()
	if _, err := c.store.Apply(memory.Shared(), memory.FileArchive, memory.Edit{Action: memory.ActionAdd, Content: line}); err != nil {
		t.Fatal(err)
	}
}

// H4.3a on the bridge: the related line goes with the first message that
// needs it and not again, the identity text never moves, the client sees none
// of it, and a turn that never reached the CLI does not use it up.
func TestBridgeChatGetsRelatedLongTermLines(t *testing.T) {
	for _, target := range memoryTargets {
		t.Run(target.name, func(t *testing.T) {
			c := newMemoryChat(t)
			c.archive(t, "Kestane sunucusu Frankfurt'ta duruyor.")
			c.archive(t, "Kahve sütsüz içilir.")
			first := c.post(t, memoryBody(target.field, `,"prompt":"kestane nerede"`, 1))
			c.post(t, memoryBody(target.field, `,"prompt":"kestane kaç çekirdek"`+memoryResume, 2))
			c.exec.mu.Lock()
			c.exec.failStart = fmt.Errorf("cliexec: start claude: no such file")
			c.exec.mu.Unlock()
			c.postFailed(t, memoryBody(target.field, `,"prompt":"kahveyi nasıl içiyorum"`+memoryResume, 3))
			c.post(t, memoryBody(target.field, `,"prompt":"kahveyi nasıl içiyorum"`+memoryResume, 4))

			if got := c.exec.call(t, 0).prompt; !strings.HasPrefix(got, "<ilgili_bellek>") || !strings.Contains(got, "Frankfurt") ||
				strings.Contains(got, "sütsüz") || !strings.HasSuffix(got, "\n\nkestane nerede") {
				t.Fatalf("turn 1 = %q", got)
			}
			if got := c.exec.call(t, 1).prompt; got != "kestane kaç çekirdek" {
				t.Fatalf("the line came again: %q", got)
			}
			if got := c.exec.call(t, 2).prompt; !strings.Contains(got, "sütsüz") || strings.Contains(got, "Frankfurt") {
				t.Fatalf("after a turn that did not start: %q", got)
			}
			for i := range 3 {
				if got := c.exec.call(t, i).identity; got != c.exec.call(t, 0).identity || strings.Contains(got, "Frankfurt") || !strings.Contains(got, "2 kayıt daha var") {
					t.Fatalf("turn %d identity = %q", i+1, got)
				}
			}
			if strings.Contains(first, "ilgili_bellek") {
				t.Fatalf("the client got the note: %s", first)
			}
		})
	}
}

func TestForgettingALongTermLineIsTheOwnersAlone(t *testing.T) {
	store, err := memory.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Apply(memory.Shared(), memory.FileArchive, memory.Edit{Action: memory.ActionAdd, Content: "Çay demli."}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mountMemoryView(mux, store, nil)
	post := func(body, device string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/harness/memory/forget", strings.NewReader(body))
		if device != "" {
			req.Header.Set(deviceIDHeader, device)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	body := `{"layer":"shared","text":"Çay demli."}`
	if rec := post(body, "0123456789abcdef"); rec.Code != 403 {
		t.Errorf("device: %d", rec.Code)
	}
	if rec := post(`{"layer":"project","id":"../x","text":"a"}`, ""); rec.Code != 400 {
		t.Errorf("bad layer: %d", rec.Code)
	}
	if rec := post(body, ""); rec.Code != 200 || strings.Contains(rec.Body.String(), "demli") {
		t.Errorf("forget: %d %s", rec.Code, rec.Body)
	}
	if rec := post(body, ""); rec.Code != 404 {
		t.Errorf("twice: %d", rec.Code)
	}
}
