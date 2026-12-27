//go:build !windows

package httpapi

// H8.1b: the warning of a hook that could not run is a user_notice in the chat
// that ran the tool, beside NotifyUser and not counted as one of its notices.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

const brokenPostHook = `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","name":"bozuk","command":"exit 1"}]}]}}`

const brokenWarning = `Hook "bozuk" çalışmadı (çıkış kodu 1); araç sonucu değişmedi.`

func brokenHooks(t *testing.T) *hooks.Set {
	t.Helper()
	path := filepath.Join(t.TempDir(), hooks.FileName)
	if err := os.WriteFile(path, []byte(brokenPostHook), 0o600); err != nil {
		t.Fatal(err)
	}
	return hooks.New(path, nil)
}

func TestNativeChatHookWarning(t *testing.T) {
	for name, off := range map[string]bool{"notify-user": false, "notify-user=false": true} {
		t.Run(name, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f := newNativeChatFixture(t, WithChatJournal(cj))
			f.deps.Engine.Hooks = brokenHooks(t)
			f.deps.NotifyUserOff = off
			calls := []llmCall{{"c_g", "Glob", `{"pattern":"*"}`}, {"c_h", "Glob", `{"pattern":"**"}`}}
			if !off {
				calls = append(calls, llmCall{"c_n", "NotifyUser", `{"message":"bitti"}`})
			}
			f.llm.queue(sseTools(calls...), sseText("tamam"))
			_, _, events := f.runTurn(t, map[string]any{"approval_mode": "full_auto", "conversation_id": "c1"})
			var said []string
			for _, n := range noticeEvents(events) {
				said = append(said, n.Message)
			}
			// Said once for three failures; the model's own notice still goes
			// (no gap was taken from it).
			want := brokenWarning
			if !off {
				want += "|bitti"
				if r := resultsByCall(events)["c_n"]; r.IsError {
					t.Fatalf("NotifyUser %+v", r.StreamEvent)
				}
			}
			if got := strings.Join(said, "|"); got != want {
				t.Fatalf("notices %q", got)
			}
			items := journalNoticeItems(t, f.router, cj)
			if len(items) == 0 || items[0].Text != brokenWarning {
				t.Fatalf("journal items %+v", items)
			}
		})
	}
}

func TestBridgeChatHookWarning(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			f := newGoalBridgeFixture(t)
			f.deps.Engine.Hooks = brokenHooks(t)
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolGlob, `{"pattern":"*"}`}}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "ask", "conversation_id": "c1"})
			if n := eventsOfType(events, "user_notice"); len(n) != 1 || n[0].Message != brokenWarning {
				t.Fatalf("notices %+v of %+v", n, events)
			}
		})
	}
}

// A sub-agent's warning is kept in its own log, and is no notice of its turn's
// bound.
func TestSubagentHookWarning(t *testing.T) {
	f := newDeliveryFixture(t, toolTurn(tools.ToolGlob, `{"pattern":"*"}`), finalTurn("bitti"))
	f.deps.Engine.Hooks = brokenHooks(t)
	events := f.run(t, "coder", "turn-hook")
	got := deliveriesOf(t, events)
	if len(got) != 1 || got[0].Message != brokenWarning || got[0].Source == nil || got[0].Source.ID != "coder" ||
		!tools.IsHookNotice(got[0].ID) {
		t.Fatalf("deliveries %+v", got)
	}

	s := &subagentDelivery{deps: f.deps, sessionID: f.session("coder"), roomID: f.roomID, turnID: "turn-hook",
		earlier: []router.StreamEvent{{Type: "user_notice", NoticeID: got[0].ID}, {Type: "user_notice", NoticeID: "ntc_1"}}}
	req := &engine.Request{}
	s.bind(req, true)
	if req.Notices == nil || req.Notices.Sent != 1 || req.HookNotice == nil {
		t.Fatalf("Sent = %+v", req.Notices)
	}
}
