package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.3e-1a: NotifyUser, SendFileToUser and Artifact on the queued turns of a
// main chat's sub-agents - native and the Claude / Codex bridge -, their events
// in the sub-agent's own session log, and that the main chat gets none of it
// but last_notice.

var deliveryTools = []string{tools.ToolArtifact, tools.ToolSendFileToUser, tools.ToolNotifyUser}

// deliveryFixture is a main chat with a sub-agent room: native participants
// coder and reader (one fake model, coder's) and the brand participants, whose
// CLIs are the scripted one.
type deliveryFixture struct {
	*harnessFixture
	model    *fakeOllama
	cli      *goalBridgeCLI
	store    *AttachmentStore
	rooms    *room.Store
	journal  *ChatJournal
	sessions *ChatStreamSessions
	chat     string // the main chat's gateway session
	roomID   string
	base     string
	outside  string
}

func newDeliveryFixture(t *testing.T, turns ...string) *deliveryFixture {
	t.Helper()
	model := &fakeOllama{turns: turns}
	hf := newRoomHarnessFixture(t, "http://provider.test", model.start(t))
	t.Cleanup(func() { _ = hf.events.Close() })
	f := &deliveryFixture{harnessFixture: hf, model: model, cli: &goalBridgeCLI{}, store: artifactStore(t), rooms: hf.deps.Engine.Room, roomID: "rm-delivery"}
	f.base, f.workDir, f.outside = sendFileFolders(t)
	for _, brand := range []string{"claude", "codex"} {
		if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: brand + "-1", Brand: brand, Command: brand, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []agents.Agent{
		{ID: "reader", Name: "Okuyan", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"},
		{ID: "nofiles", Name: "Dosyasız", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder", FilesystemAccess: agents.FilesystemAccessNone},
		{ID: "nofiles-claude", Name: "Dosyasız Claude", Brand: "claude", Engine: agents.EngineBridge, AccountID: "claude-1", FilesystemAccess: agents.FilesystemAccessNone},
	} {
		if err := f.deps.Engine.Agents.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if f.sessions, err = NewChatStreamSessions(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	chat, err := f.sessions.acquire(chatStreamRequest{AgentID: "pilot", SessionID: "delivery-root"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.sessions.release(chat) })
	f.chat = chat.ID
	f.journal, _ = openTestChatJournal(t, chatjournal.Options{})
	r := prefixRouter(t, f.cli, router.WithAgents(f.deps.Engine.Agents))
	f.deps.Router = r
	f.handler = NewHandler(r, testVaultStore(t), "", testMemDeps(t), f.deps.Engine.Agents,
		&RoomsDeps{Store: f.rooms, Dispatcher: NewRoomDispatcher(f.events, f.deps.Engine.Accounts), Agents: f.deps.Engine.Agents, Events: f.events},
		testSkillsDeps(t), f.deps.Engine.Accounts, testAccountAuthDeps(t), f.deps,
		WithChatStreamSessions(f.sessions), WithAttachmentStore(f.store), WithChatJournal(f.journal), WithAllowedWorkdirRoots([]string{f.base}))
	f.open(t, f.roomID, f.chat, room.KindSubagent)
	return f
}

// open creates a room of kind owned by ownerSession, with every participant.
func (f *deliveryFixture) open(t *testing.T, roomID, ownerSession, kind string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.rooms.CreateRoomWithKind(ctx, roomID, "pilot", ownerSession, f.workDir, 0, 0, kind); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coder", "reader", "nofiles", "nofiles-claude", "brand:claude", "brand:codex"} {
		if _, err := f.rooms.Invite(ctx, roomID, id, room.SessionIDFor(roomID, id), "görev"); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *deliveryFixture) session(agentID string) string {
	return room.SessionIDFor(f.roomID, agentID)
}

// command is a queued turn of agentID in sessionID.
func (f *deliveryFixture) command(t *testing.T, agentID, sessionID, turnID string) sessionlog.Command {
	t.Helper()
	body := harnessStreamRequest{AgentID: agentID, SessionID: sessionID, CommandID: "cmd-" + turnID, TurnID: turnID, Prompt: "işi yap", WorkDir: f.workDir}
	return sessionlog.Command{ID: "cmd-" + turnID, SessionID: sessionID, Type: "turn.start", Payload: mustJSON(body),
		Origin: mustJSON(map[string]any{"transport": "room"})}
}

func (f *deliveryFixture) attempt(t *testing.T, cmd sessionlog.Command, n, max int) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- f.deps.executeQueuedTurn(ctx, cmd, sessionworker.Attempt{Number: n, Max: max}) }()
	return done
}

// run runs one turn of agentID in the chat's room to its end.
func (f *deliveryFixture) run(t *testing.T, agentID, turnID string) []sessionlog.Event {
	t.Helper()
	if err := <-f.attempt(t, f.command(t, agentID, f.session(agentID), turnID), 1, 1); err != nil {
		t.Fatalf("%s: %v", turnID, err)
	}
	return f.log(t, f.session(agentID))
}

func (f *deliveryFixture) log(t *testing.T, sessionID string) []sessionlog.Event {
	t.Helper()
	events, err := f.events.After(context.Background(), sessionID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// deliveryEvent is a delivery as the log keeps it.
type deliveryEvent struct {
	Type         string `json:"type"`
	ID           string `json:"id"`
	Title        string `json:"title"`
	Message      string `json:"message"`
	Caption      string `json:"caption"`
	ArtifactID   string `json:"artifact_id"`
	Version      int    `json:"version"`
	AttachmentID string `json:"attachment_id"`
	At           *time.Time
	Files        []struct {
		AttachmentID string `json:"attachment_id"`
		Name         string `json:"name"`
	} `json:"files"`
	Source *struct{ Kind, ID, Name string } `json:"source"`
	item   string
}

func deliveriesOf(t *testing.T, events []sessionlog.Event) []deliveryEvent {
	t.Helper()
	var out []deliveryEvent
	for _, ev := range events {
		if ev.Type != "user_notice" && ev.Type != "user_file" && ev.Type != "user_artifact" {
			continue
		}
		var d deliveryEvent
		if err := json.Unmarshal(ev.Payload, &d); err != nil {
			t.Fatal(err)
		}
		if d.Type != string(ev.Type) || d.ID == "" || d.At == nil || ev.ItemID != d.ID {
			t.Fatalf("event %s item %q: %s", ev.Type, ev.ItemID, ev.Payload)
		}
		d.item = ev.ItemID
		out = append(out, d)
	}
	return out
}

// toolOutputs are the results of the turn's calls, in order.
func toolOutputs(t *testing.T, events []sessionlog.Event) []struct {
	Output  string `json:"output"`
	IsError bool   `json:"is_error"`
} {
	t.Helper()
	var out []struct {
		Output  string `json:"output"`
		IsError bool   `json:"is_error"`
	}
	for _, ev := range events {
		if ev.Type != sessionlog.ToolCompleted {
			continue
		}
		var r struct {
			Output  string `json:"output"`
			IsError bool   `json:"is_error"`
		}
		if err := json.Unmarshal(ev.Payload, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func logText(events []sessionlog.Event) string {
	var b strings.Builder
	for _, ev := range events {
		b.Write(ev.Payload)
		b.WriteByte('\n')
	}
	return b.String()
}

func (f *deliveryFixture) nativeTools(index int) []string {
	var names []string
	for _, tool := range f.model.request(index).Tools {
		names = append(names, tool.Function.Name)
	}
	return names
}

func offeredDeliveries(names []string) []string {
	out := []string{}
	for _, name := range names {
		if slices.Contains(deliveryTools, name) {
			out = append(out, name)
		}
	}
	return out
}

// Which turns have the three tools: a chat's sub-agents and a group chat's
// participants, and nothing else that runs in the queue.
func TestDeliveryToolsByTurnKind(t *testing.T) {
	all := deliveryTools
	onlyNotice := []string{tools.ToolNotifyUser}
	none := []string{}
	for _, tc := range []struct {
		name  string
		agent string
		setup func(t *testing.T, f *deliveryFixture) (sessionID string)
		want  []string
	}{
		{"native sub-agent of a chat", "coder", nil, all},
		{"claude sub-agent of a chat", "brand:claude", nil, all},
		{"codex sub-agent of a chat", "brand:codex", nil, all},
		{"native, no file tools", "nofiles", nil, onlyNotice},
		{"claude, no file tools", "nofiles-claude", nil, onlyNotice},
		{"-notify-user=false", "coder", func(_ *testing.T, f *deliveryFixture) string { f.deps.NotifyUserOff = true; return "" }, all[:2]},
		{"-send-file=false", "brand:claude", func(_ *testing.T, f *deliveryFixture) string { f.deps.SendFileOff = true; return "" },
			[]string{tools.ToolArtifact, tools.ToolNotifyUser}},
		{"-artifact=false", "brand:codex", func(_ *testing.T, f *deliveryFixture) string { f.deps.ArtifactOff = true; return "" }, all[1:]},
		{"native in a group room", "coder", openAs("rm-group", "", room.KindGroup), all},
		{"claude in a group room", "brand:claude", openAs("rm-group", "", room.KindGroup), all},
		{"codex in a group room", "brand:codex", openAs("rm-group", "", room.KindGroup), all},
		{"native in a group room, no file tools", "nofiles", openAs("rm-group", "", room.KindGroup), onlyNotice},
		{"claude in a group room, no file tools", "nofiles-claude", openAs("rm-group", "", room.KindGroup), onlyNotice},
		{"the agent a group was opened with", "coder", func(t *testing.T, f *deliveryFixture) string {
			if _, err := f.rooms.CreateRoomWithKind(context.Background(), "rm-own", "coder", "rm-own.coder", f.workDir, 0, 0, room.KindGroup); err != nil {
				t.Fatal(err)
			}
			return "rm-own.coder"
		}, all},
		{"a group room, every switch off", "coder", func(t *testing.T, f *deliveryFixture) string {
			f.deps.NotifyUserOff, f.deps.SendFileOff, f.deps.ArtifactOff = true, true, true
			return openAs("rm-group", "", room.KindGroup)(t, f)
		}, none},
		{"native in a loop's room", "coder", openAs("rm-loop", "rm-loop.pilot", room.KindSubagent), none},
		{"codex in a loop's room", "brand:codex", openAs("rm-loop", "rm-loop.pilot", room.KindSubagent), none},
		{"native without a room", "coder", func(*testing.T, *deliveryFixture) string { return "odasiz" }, none},
		{"claude without a room", "brand:claude", func(*testing.T, *deliveryFixture) string { return "odasiz" }, none},
		{"the chat itself, queued", "pilot-native", func(t *testing.T, f *deliveryFixture) string {
			if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "pilot-native", Name: "Kök", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-coder"}); err != nil {
				t.Fatal(err)
			}
			return f.chat
		}, none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryFixture(t)
			session := ""
			if tc.setup != nil {
				session = tc.setup(t, f)
			}
			if session == "" {
				session = f.session(tc.agent)
			}
			if err := <-f.attempt(t, f.command(t, tc.agent, strings.ReplaceAll(session, "{agent}", tc.agent), "t1"), 1, 1); err != nil {
				t.Fatal(err)
			}
			var names []string
			if f.model.count() > 0 {
				names = f.nativeTools(0)
			} else {
				offered, _ := f.cli.offered()
				names = offered[0]
			}
			if got := offeredDeliveries(names); !slices.Equal(got, tc.want) {
				t.Fatalf("offered %v, want %v (of %v)", got, tc.want, names)
			}
		})
	}
}

func openAs(roomID, owner, kind string) func(*testing.T, *deliveryFixture) string {
	return func(t *testing.T, f *deliveryFixture) string {
		if owner == "" {
			owner = roomID + ".pilot"
		}
		f.open(t, roomID, owner, kind)
		f.roomID = roomID
		return ""
	}
}

// The raw MCP endpoint of a sub-agent's session has none of them either.
func TestDeliveryToolsAreNotOnTheRawMCPEndpoint(t *testing.T) {
	f := newDeliveryFixture(t)
	list := f.rpc(t, f.session("coder"), f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Body.String()
	if !strings.Contains(list, `"name":"Read"`) {
		t.Fatalf("tools/list %s", list)
	}
	for _, name := range deliveryTools {
		if strings.Contains(list, `"name":"`+name+`"`) {
			t.Fatalf("%s listed", name)
		}
	}
}

// What a sub-agent sends is in its own session's log, in order and with who
// sent it; the main chat has no more of it than last_notice.
func TestSubagentDeliveriesAreLogged(t *testing.T) {
	page := artifactPage(0)
	calls := func(t *testing.T) []goalBridgeCall {
		return []goalBridgeCall{
			{tools.ToolNotifyUser, toolInput(t, map[string]any{"message": "yarısı bitti token=SAHTE0000SAHTE0000", "title": "Durum"})},
			{tools.ToolSendFileToUser, sendFileArgs(t, "rapor burada", "rapor.md")},
			{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page})},
		}
	}
	for _, tc := range []struct{ agent, name string }{{"coder", "Coder"}, {"brand:claude", "Claude"}, {"brand:codex", "Codex"}} {
		t.Run(tc.agent, func(t *testing.T) {
			var turns []string
			for _, c := range calls(t) {
				turns = append(turns, toolTurn(c.name, c.input))
			}
			f := newDeliveryFixture(t, turns...)
			writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# Rapor\n")
			f.cli.queue(goalBridgeTurn{calls: calls(t)})
			f.run(t, tc.agent, "t1")
			events := replayHarnessEvents(t, f.harnessFixture, f.session(tc.agent))
			for i, r := range toolOutputs(t, events) {
				if r.IsError {
					t.Fatalf("call %d: %s", i+1, r.Output)
				}
			}
			sent := deliveriesOf(t, events)
			if len(sent) != 3 {
				t.Fatalf("deliveries %+v", sent)
			}
			notice, file, artifact := sent[0], sent[1], sent[2]
			if notice.Type != "user_notice" || notice.Title != "Durum" || !strings.Contains(notice.Message, "yarısı bitti") || !strings.HasPrefix(notice.ID, "ntc_") {
				t.Fatalf("notice %+v", notice)
			}
			if file.Type != "user_file" || file.Caption != "rapor burada" || len(file.Files) != 1 || file.Files[0].Name != "rapor.md" {
				t.Fatalf("file %+v", file)
			}
			if artifact.Type != "user_artifact" || artifact.Version != 1 || artifact.Title != "Haftalık rapor" || !strings.HasPrefix(artifact.ArtifactID, "art_") {
				t.Fatalf("artifact %+v", artifact)
			}
			for _, d := range sent {
				if d.Source == nil || d.Source.Kind != "agent" || d.Source.ID != tc.agent || d.Source.Name != tc.name {
					t.Fatalf("source %+v of %s", d.Source, d.Type)
				}
			}
			// Bound to the participant's session, to no conversation.
			for _, id := range []string{file.Files[0].AttachmentID, artifact.AttachmentID} {
				a, err := f.store.Get(id)
				if err != nil || a.Sent == nil || a.Sent.SessionID != f.session(tc.agent) || a.Sent.ConversationID != "" {
					t.Fatalf("attachment %+v (%v)", a.Sent, err)
				}
			}
			checkStoredPage(t, f.store, artifact.AttachmentID, page)
			// Neither the page nor the secret is in any event of the turn.
			if text := logText(events); strings.Contains(text, artifactMark) || strings.Contains(text, "SAHTE0000") {
				t.Fatalf("raw arguments in the log:\n%s", text)
			}

			// The chat: only last_notice, without content.
			w := f.do(t, http.MethodGet, "/v1/chat/subagents?session_id=delivery-root", "")
			var view struct {
				Subagents []struct {
					AgentID    string          `json:"agent_id"`
					LastNotice json.RawMessage `json:"last_notice"`
				} `json:"subagents"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			for _, p := range view.Subagents {
				if p.AgentID != tc.agent {
					if p.LastNotice != nil {
						t.Fatalf("%s: last_notice %s", p.AgentID, p.LastNotice)
					}
					continue
				}
				var last map[string]any
				if err := json.Unmarshal(p.LastNotice, &last); err != nil {
					t.Fatalf("last_notice %s: %v", p.LastNotice, err)
				}
				if len(last) != 3 || last["id"] != artifact.ID || last["kind"] != "artifact" || last["at"] != artifact.At.Format(time.RFC3339Nano) {
					t.Fatalf("last_notice %s", p.LastNotice)
				}
			}
			if body := w.Body.String(); strings.Contains(body, "Haftalık rapor") || strings.Contains(body, "yarısı bitti") || strings.Contains(body, "rapor.md") {
				t.Fatalf("content in the list of sub-agents: %s", body)
			}
			if events := f.log(t, f.chat); len(events) != 0 {
				t.Fatalf("the chat's log %s", logText(events))
			}
			flushJournal(t, f.journal)
			if turns := f.do(t, http.MethodGet, "/v1/chat/turns", "").Body.String(); strings.Contains(turns, "ntc_") || strings.Contains(turns, artifact.ID) {
				t.Fatalf("the chat's turns %s", turns)
			}
			if _, items := getItems(t, f.handler, ""); len(items.Rows) != 0 {
				t.Fatalf("the chat's journal %+v", items.Rows)
			}
		})
	}
}

// The model cannot say who sent it.
func TestSubagentCannotGiveASource(t *testing.T) {
	f := newDeliveryFixture(t, toolTurn(tools.ToolNotifyUser, `{"message":"merhaba","source":{"kind":"agent","id":"pilot","name":"Kök"}}`))
	events := f.run(t, "coder", "t1")
	if sent := deliveriesOf(t, events); len(sent) != 0 {
		t.Fatalf("sent %+v", sent)
	}
	if out := toolOutputs(t, events); len(out) != 1 || !out[0].IsError || !strings.Contains(out[0].Output, "source") {
		t.Fatalf("result %+v", out)
	}
}

// The gap and the hour are the room's: one participant's notice counts for the
// other's too; another chat's room is not held up.
func TestSubagentNoticeLimitsAreTheRooms(t *testing.T) {
	notice := toolTurn(tools.ToolNotifyUser, `{"message":"merhaba"}`)
	var turns []string
	for range 4 {
		turns = append(turns, notice, finalTurn("tamam"))
	}
	f := newDeliveryFixture(t, turns...)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	f.deps.deliveryClock.now = func() time.Time { return now }
	if sent := deliveriesOf(t, f.run(t, "coder", "t1")); len(sent) != 1 || !sent[0].At.Equal(now) {
		t.Fatalf("first %+v", sent)
	}
	now = now.Add(tools.NoticeMinGap - time.Second)
	events := f.run(t, "reader", "t2")
	if out := toolOutputs(t, events); len(deliveriesOf(t, events)) != 0 || !out[0].IsError || !strings.Contains(out[0].Output, "20 saniye olmalı; 1 saniye sonra") {
		t.Fatalf("the other participant %+v", out)
	}
	other := f.newChat(t, "other-root")
	f.open(t, "rm-other", other, room.KindSubagent)
	first := f.roomID
	f.roomID = "rm-other"
	if sent := deliveriesOf(t, f.run(t, "coder", "t3")); len(sent) != 1 {
		t.Fatalf("another room %+v", sent)
	}
	f.roomID, now = first, now.Add(time.Second)
	if sent := deliveriesOf(t, f.run(t, "reader", "t4")); len(sent) != 1 {
		t.Fatalf("once the gap is over %+v", sent)
	}
}

// Another participant's artifact is not this one's to update; its own is.
func TestSubagentUpdatesOnlyItsOwnArtifact(t *testing.T) {
	f := newDeliveryFixture(t)
	publish := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{publish}})
	first := deliveriesOf(t, f.run(t, "brand:claude", "t1"))
	if len(first) != 1 {
		t.Fatalf("published %+v", first)
	}
	update := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>2</p>", "action": "update", "artifact_id": first[0].ArtifactID})}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{update}}, goalBridgeTurn{calls: []goalBridgeCall{update}})
	events := f.run(t, "brand:codex", "t2")
	if out := toolOutputs(t, events); len(deliveriesOf(t, events)) != 0 || !out[0].IsError || !strings.Contains(out[0].Output, "böyle bir artifact yok") {
		t.Fatalf("another participant's %+v", out)
	}
	if sent := deliveriesOf(t, f.run(t, "brand:claude", "t3")); len(sent) != 2 || sent[1].ArtifactID != first[0].ArtifactID || sent[1].Version != 2 {
		t.Fatalf("its own %+v", sent)
	}
}

// A failed attempt's deliveries are not made again by the next one, which the
// model starts from the beginning; what is new is.
func TestRetriedTurnDoesNotRepeatDeliveries(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		t.Run(agent, func(t *testing.T) {
			f := newDeliveryFixture(t)
			writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# Rapor\n")
			publish := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})}
			calls := []goalBridgeCall{
				{tools.ToolNotifyUser, `{"message":"başladım"}`},
				{tools.ToolSendFileToUser, sendFileArgs(t, "rapor", "rapor.md")},
				publish,
			}
			again := append(slices.Clone(calls), goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>yeni</p>", "title": "Yeni"})})
			f.cli.queue(goalBridgeTurn{calls: calls, end: "fail"}, goalBridgeTurn{calls: again})
			for _, c := range calls {
				f.model.turns = append(f.model.turns, toolTurn(c.name, c.input))
			}
			f.model.turns = append(f.model.turns, `{"error":"model bozuk"}`+"\n")
			for _, c := range again {
				f.model.turns = append(f.model.turns, toolTurn(c.name, c.input))
			}
			cmd := f.command(t, agent, f.session(agent), "t1")
			if err := <-f.attempt(t, cmd, 1, 3); err == nil {
				t.Fatal("the first attempt did not fail")
			}
			before := deliveriesOf(t, f.log(t, f.session(agent)))
			if len(before) != 3 {
				t.Fatalf("first attempt %+v", before)
			}
			if err := <-f.attempt(t, cmd, 2, 3); err != nil {
				t.Fatal(err)
			}
			events := f.log(t, f.session(agent))
			after := deliveriesOf(t, events)
			if len(after) != 4 || after[3].Title != "Yeni" {
				t.Fatalf("after the retry %+v", after)
			}
			seen := map[string]bool{}
			for _, d := range after {
				if seen[d.ID] {
					t.Fatalf("id %s twice", d.ID)
				}
				seen[d.ID] = true
			}
			// The model is told they are there, the artifact under the id the
			// person has, which it can go on updating.
			out := toolOutputs(t, events)
			for i, r := range out[3:] {
				if r.IsError {
					t.Fatalf("retried call %d: %s", i+1, r.Output)
				}
			}
			if id := artifactID(t, out[5].Output, 1); id != after[2].ArtifactID {
				t.Fatalf("the retry's artifact %s, want %s", id, after[2].ArtifactID)
			}
			if n := storedAttachments(t, f.store); n != 3 {
				t.Fatalf("%d stored, want 3", n)
			}
			for _, id := range []string{after[1].Files[0].AttachmentID, after[2].AttachmentID, after[3].AttachmentID} {
				if _, err := f.store.Get(id); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// A file outside the folder asks the person on the sub-agent's own approval
// strip, on both engines: the card is in the list of sub-agents, the answer
// goes through the approval endpoint.
func TestSubagentFileCard(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		for _, decision := range []string{"once", "deny"} {
			t.Run(agent+" "+decision, func(t *testing.T) {
				f := newDeliveryFixture(t)
				call := goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "", f.outside)}
				f.model.turns = []string{toolTurn(call.name, call.input)}
				f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{call}})
				done := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 1)
				asked := waitForBrokerPending(t, f.harnessFixture)
				var card *chatSubagentView
				for _, p := range requestChatSubagents(t, f.handler, "/v1/chat/subagents?session_id=delivery-root").Subagents {
					if p.AgentID == agent {
						card = &p
						break
					}
				}
				if card == nil || !card.AwaitingApproval || len(card.Approvals) != 1 || card.Approvals[0].ID != asked.ID || card.Approvals[0].Tool != tools.ToolSendFileToUser {
					t.Fatalf("sub-agent %+v, asked %+v", card, asked)
				}
				if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ID, `{"decision":"`+decision+`"}`); w.Code != http.StatusOK {
					t.Fatalf("decision %d %s", w.Code, w.Body.String())
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				events := f.log(t, f.session(agent))
				sent, out := deliveriesOf(t, events), toolOutputs(t, events)
				if decision == "once" && (len(sent) != 1 || sent[0].Files[0].Name != "a.txt" || out[0].IsError) {
					t.Fatalf("sent %+v, result %+v", sent, out)
				}
				if decision == "deny" && (len(sent) != 0 || !out[0].IsError || storedAttachments(t, f.store) != 0) {
					t.Fatalf("sent %+v, result %+v", sent, out)
				}
			})
		}
	}
}

// Under an ask rule the card and the waiting call show the page's size, on both
// engines (the CLI's own tool_use event included).
func TestSubagentArtifactCardHasNoPage(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		t.Run(agent, func(t *testing.T) {
			f := newDeliveryFixture(t)
			f.deps.Engine.Rules = askRules(t)
			call := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})}
			f.model.turns = []string{toolTurn(call.name, call.input)}
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{call}})
			done := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 1)
			asked := waitForBrokerPending(t, f.harnessFixture)
			if text := string(mustJSON(asked)); strings.Contains(text, artifactMark) {
				t.Fatalf("the page is on the card: %s", text)
			}
			if body := f.do(t, http.MethodGet, "/v1/harness/approvals", "").Body.String(); strings.Contains(body, artifactMark) {
				t.Fatalf("the page is in the list of approvals: %s", body)
			}
			if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ID, `{"decision":"once"}`); w.Code != http.StatusOK {
				t.Fatalf("decision %d %s", w.Code, w.Body.String())
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			events := f.log(t, f.session(agent))
			if text := logText(events); strings.Contains(text, artifactMark) || !strings.Contains(text, `"bytes":`) {
				t.Fatalf("the log:\n%s", text)
			}
			sent := deliveriesOf(t, events)
			if len(sent) != 1 {
				t.Fatalf("sent %+v", sent)
			}
			checkStoredPage(t, f.store, sent[0].AttachmentID, artifactPage(0))
		})
	}
}

// park leaves agentID's turn as a gateway that stopped at a Write card would.
func (f *deliveryFixture) park(t *testing.T, agentID, turnID string) {
	t.Helper()
	session := f.session(agentID)
	call := tools.Call{ID: "c1", Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"x"}`)}
	messages, err := harness.MarshalMessages([]harness.Message{{Role: harness.RoleUser, Content: "yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "c1", Name: "Write", Input: call.Input}}}})
	if err != nil {
		t.Fatal(err)
	}
	req := approval.Classify(call)
	req.ID, req.SessionID = "ap-"+turnID, session
	if err := f.pending.Save(pending.Session{SessionID: session, ApprovalID: req.ID, AgentID: agentID, AccountID: "ollama-coder",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: f.workDir, Messages: messages, PendingCall: call, Request: req}); err != nil {
		t.Fatal(err)
	}
	seedPendingApprovalEvents(t, f.harnessFixture, session, turnID)
}

// After an approval that outlived the gateway the turn goes on with the tool
// list it had, and what it sends is logged the same way.
func TestResumedSubagentTurnKeepsTheDeliveryTools(t *testing.T) {
	f := newDeliveryFixture(t, finalTurn("tamam"),
		toolTurn(tools.ToolNotifyUser, `{"message":"devam ettim"}`), toolTurn(tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})))
	f.run(t, "reader", "t-list")
	want := f.nativeTools(0)
	f.park(t, "coder", "t-resumed")
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-t-resumed", `{"decision":"once"}`); w.Code != http.StatusAccepted {
		t.Fatalf("decision %d %s", w.Code, w.Body.String())
	}
	waitForHarnessStatus(t, f.harnessFixture, f.session("coder"), "completed")
	if got := f.nativeTools(1); !slices.Equal(got, want) || len(offeredDeliveries(got)) != 3 {
		t.Fatalf("resumed with %v, want %v", got, want)
	}
	events := f.log(t, f.session("coder"))
	sent := deliveriesOf(t, events)
	if len(sent) != 2 || sent[0].Message != "devam ettim" || sent[1].Version != 1 {
		t.Fatalf("sent %+v", sent)
	}
	for _, d := range sent {
		if d.Source == nil || d.Source.ID != "coder" || d.Source.Name != "Coder" {
			t.Fatalf("source %+v", d.Source)
		}
	}
	if text := logText(events); strings.Contains(text, artifactMark) {
		t.Fatal("the page is in the log")
	}
}

// A room that is none of a chat's goes on after an approval without the tools
// too.
func TestResumedTurnOfALoopRoomHasNoDeliveryTools(t *testing.T) {
	f := newDeliveryFixture(t)
	openAs("rm-loop", "rm-loop.pilot", room.KindSubagent)(t, f)
	f.park(t, "coder", "t-loop")
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-t-loop", `{"decision":"once"}`); w.Code != http.StatusAccepted {
		t.Fatalf("decision %d %s", w.Code, w.Body.String())
	}
	waitForHarnessStatus(t, f.harnessFixture, f.session("coder"), "completed")
	if got := offeredDeliveries(f.nativeTools(0)); len(got) != 0 {
		t.Fatalf("offered %v", got)
	}
}

// A resumed turn is the same turn: what it sent before the approval counts
// toward its bound.
func TestResumedSubagentTurnKeepsItsCount(t *testing.T) {
	f := newDeliveryFixture(t, toolTurn(tools.ToolNotifyUser, `{"message":"altıncı"}`))
	f.park(t, "coder", "t-count")
	at := time.Now().UTC()
	for i := range tools.NoticeTurnMax {
		id := fmt.Sprintf("ntc_%d", i)
		if _, err := f.events.Append(context.Background(), sessionlog.Event{SessionID: f.session("coder"), TurnID: "t-count", ItemID: id, Type: "user_notice",
			Payload: mustJSON(map[string]any{"type": "user_notice", "id": id, "message": fmt.Sprintf("haber %d", i), "at": at})}); err != nil {
			t.Fatal(err)
		}
	}
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-t-count", `{"decision":"once"}`); w.Code != http.StatusAccepted {
		t.Fatalf("decision %d %s", w.Code, w.Body.String())
	}
	waitForHarnessStatus(t, f.harnessFixture, f.session("coder"), "completed")
	events := f.log(t, f.session("coder"))
	out := toolOutputs(t, events)
	if last := out[len(out)-1]; !last.IsError || !strings.Contains(last.Output, "bu turda en çok 5") || len(deliveriesOf(t, events)) != tools.NoticeTurnMax {
		t.Fatalf("result %+v, %d sent", last, len(deliveriesOf(t, events)))
	}
}

// Deleting the room lets its participants' files go, and no one else's.
func TestRoomDeleteReleasesItsParticipantsFiles(t *testing.T) {
	f := newDeliveryFixture(t)
	writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# Rapor\n")
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{
		{tools.ToolSendFileToUser, sendFileArgs(t, "", "rapor.md")},
		{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})},
	}})
	if sent := deliveriesOf(t, f.run(t, "brand:claude", "t1")); len(sent) != 2 {
		t.Fatalf("sent %+v", sent)
	}
	var kept []string
	for _, session := range []string{f.chat, "baska-oturum"} {
		a, err := f.store.ImportFile("k.txt", strings.NewReader("kalır"), "", session)
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, a.ID)
	}
	if w := f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, ""); w.Code != http.StatusConflict || storedAttachments(t, f.store) != 4 {
		t.Fatalf("an open room: %d %s, %d stored", w.Code, w.Body.String(), storedAttachments(t, f.store))
	}
	if err := f.rooms.CloseRoom(context.Background(), f.roomID, "pilot", "bitti"); err != nil {
		t.Fatal(err)
	}
	if w := f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, ""); w.Code != http.StatusOK {
		t.Fatalf("delete %d %s", w.Code, w.Body.String())
	}
	if n := storedAttachments(t, f.store); n != 2 {
		t.Fatalf("%d stored, want the two that are not the room's", n)
	}
	for _, id := range kept {
		if _, err := f.store.Get(id); err != nil {
			t.Fatal(err)
		}
	}
}

// The CLI's own notification, file and artifact tools are closed on a queued
// turn: the gateway's are the only ones.
func TestQueuedBridgeClosesTheCLIsOwnDeliveryTools(t *testing.T) {
	f := newDeliveryFixture(t)
	f.cli.queue(goalBridgeTurn{}, goalBridgeTurn{})
	f.run(t, "brand:claude", "t1")
	f.run(t, "brand:codex", "t2")
	args := f.cli.runArgs()
	claude := args[0]
	if i := slices.Index(claude, "--tools"); i < 0 || claude[i+1] != "" {
		t.Fatalf("claude's built-in tools are open: %v", claude)
	}
	denied := ""
	if i := slices.Index(claude, "--disallowedTools"); i >= 0 {
		denied = strings.Join(claude[i+1:], ",")
	}
	for _, name := range []string{"Artifact", "SendUserFile", "PushNotification"} {
		if !strings.Contains(denied, name) {
			t.Fatalf("%s is not refused: %q", name, denied)
		}
	}
	codex := strings.Join(args[1], " ")
	for _, want := range codexBridgeIsolationArgs {
		if !strings.Contains(codex, want) {
			t.Fatalf("codex runs without %q: %s", want, codex)
		}
	}
}
