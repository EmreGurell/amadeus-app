package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatresume"
)

// listedTurnKeys is the JSON keys GET /v1/chat/turns lists turnID with.
func listedTurnKeys(t *testing.T, h http.Handler, turnID string) ([]string, map[string]json.RawMessage) {
	t.Helper()
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/turns", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("turns: %d %s", rec.Code, rec.Body.String())
	}
	var turns []map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &turns); err != nil {
		t.Fatalf("turns %s: %v", rec.Body.String(), err)
	}
	for _, item := range turns {
		var id string
		_ = json.Unmarshal(item["turn_id"], &id)
		if id != turnID {
			continue
		}
		keys := make([]string, 0, len(item))
		for key := range item {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		return keys, item
	}
	t.Fatalf("turn %s not listed: %s", turnID, rec.Body.String())
	return nil, nil
}

// The listing's keys before VPS-2a: a client's turn is listed with exactly
// these (conversation_id only when the request named one), and watchers on
// every turn since PUSH-1.
var clientTurnKeys = []string{"awaiting_approval", "brand", "cli_session_id", "conversation_id", "last_seq", "session_id", "started_at", "state", "turn_id", "watchers"}

// (VPS-2a G1) The gateway's own resume turn is listed with its opening
// message's marker and fixed id; the limited client turn, and a client turn
// whose body tries to name them, are listed exactly as before.
func TestChatResumeTurnListingNamesTheResume(t *testing.T) {
	f := newResumeBridge(t, true, time.Nanosecond, "claude-a")
	f.resetIn(time.Hour)
	f.modes("claude-a", "epoch")
	limitTurn, events := f.post(map[string]any{"prompt": "orijinal istek", "auto_resume": true, "conversation_id": "chat-7",
		"client_message_id": "m1"}, nil)
	usageLimitOf(t, events)
	in := mustIntent(t, f.sched, limitTurn)
	f.clock.until(t, in.FireAt, statusIs(t, f.sched, limitTurn, chatresume.StatusFired))
	fired := mustIntent(t, f.sched, limitTurn)
	readTurn(t, f.server.URL, fired.FiredTurnID)

	info := listedTurn(t, f.h, fired.FiredTurnID)
	if info.AutoResume != "continue" || info.ClientMessageID != "resume:"+limitTurn || info.ConversationID != "chat-7" {
		t.Fatalf("resume turn listed: %+v", info)
	}
	if info.ClientMessageID != fired.ClientMessageID {
		t.Fatalf("listing %q, intent %q", info.ClientMessageID, fired.ClientMessageID)
	}
	keys, _ := listedTurnKeys(t, f.h, limitTurn)
	if strings.Join(keys, ",") != strings.Join(clientTurnKeys, ",") {
		t.Fatalf("client turn keys: %v", keys)
	}
	resumeKeys, raw := listedTurnKeys(t, f.h, fired.FiredTurnID)
	want := append(append([]string{}, clientTurnKeys...), "auto_resume", "client_message_id")
	sort.Strings(want)
	if strings.Join(resumeKeys, ",") != strings.Join(want, ",") || string(raw["auto_resume"]) != `"continue"` {
		t.Fatalf("resume turn keys: %v", resumeKeys)
	}
}

// A client's body cannot make its turn look like the gateway's resume: the
// listing has neither field, switch on or off.
func TestChatResumeTurnListingIgnoresTheClientsBody(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := newResumeBridge(t, on, time.Nanosecond, "claude-a")
		f.resetIn(time.Hour)
		f.modes("claude-a", "epoch")
		turnID, _ := f.post(map[string]any{"prompt": "x", "auto_resume": true, "conversation_id": "chat-1",
			"client_message_id": "resume:turn-ap-0123456789abcdef", "input": map[string]any{"auto_resume": "continue"}}, nil)
		keys, _ := listedTurnKeys(t, f.h, turnID)
		if strings.Join(keys, ",") != strings.Join(clientTurnKeys, ",") {
			t.Fatalf("switch %v: keys %v", on, keys)
		}
		if info := listedTurn(t, f.h, turnID); info.AutoResume != "" || info.ClientMessageID != "" {
			t.Fatalf("switch %v: %+v", on, info)
		}
	}
}

// The listing's resume marker and the journal's are one value, and the
// gateway's continue message is the desktop's, word for word: a client that
// recovers the turn writes its opening message from its own copy.
func TestChatResumePromptIsTheDesktops(t *testing.T) {
	if chatResumeInputMarker != `{"auto_resume":"continue"}` || chatResumeInputKind != "continue" {
		t.Fatalf("marker %s kind %s", chatResumeInputMarker, chatResumeInputKind)
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "apps", "dashboard-v2", "src", "lib", "usage-limit-resume.ts"))
	if err != nil {
		t.Skipf("desktop source not here: %v", err)
	}
	if !strings.Contains(string(src), `export const CONTINUE_PROMPT = "`+chatResumePrompt+`";`) {
		t.Fatal("the desktop's CONTINUE_PROMPT is not the gateway's chatResumePrompt")
	}
}
