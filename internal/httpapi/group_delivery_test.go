package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/filechange"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.3e-2a: NotifyUser, SendFileToUser and Artifact on a group chat's queued
// turns. What an agent hands to the person is a message of the room, of its own
// type, that wakes and feeds nobody.

// newGroupFixture is newDeliveryFixture with the participants in a group chat.
func newGroupFixture(t *testing.T, turns ...string) *deliveryFixture {
	t.Helper()
	f := newDeliveryFixture(t, turns...)
	openAs("rm-group", "", room.KindGroup)(t, f)
	return f
}

// groupMessage is one entry of GET /v1/rooms/{id}/messages.
type groupMessage struct {
	Seq        int             `json:"seq"`
	AgentID    string          `json:"agent_id"`
	Type       string          `json:"type"`
	Content    string          `json:"content"`
	Mentions   []string        `json:"mentions"`
	TurnID     string          `json:"turn_id"`
	Files      json.RawMessage `json:"files"`
	FilesReady bool            `json:"files_ready"`
	Delivery   *deliveryEvent  `json:"delivery"`
}

func (f *deliveryFixture) messages(t *testing.T) (all []groupMessage, body string) {
	t.Helper()
	w := f.do(t, http.MethodGet, "/v1/rooms/"+f.roomID+"/messages", "")
	if w.Code != http.StatusOK {
		t.Fatalf("messages %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Messages []groupMessage `json:"messages"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Messages, w.Body.String()
}

// delivered are the room's messages that are deliveries.
func (f *deliveryFixture) delivered(t *testing.T) []groupMessage {
	t.Helper()
	all, _ := f.messages(t)
	var out []groupMessage
	for _, m := range all {
		if strings.HasPrefix(m.Type, "user_") {
			out = append(out, m)
		}
	}
	return out
}

func TestGroupDeliveriesAreRoomMessages(t *testing.T) {
	page := artifactPage(0)
	for _, tc := range []struct{ agent, name string }{{"coder", "Coder"}, {"brand:claude", "Claude"}, {"brand:codex", "Codex"}} {
		t.Run(tc.agent, func(t *testing.T) {
			f := newGroupFixture(t)
			writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# DOSYA-ICERIGI\n")
			f.script(false,
				goalBridgeCall{tools.ToolNotifyUser, toolInput(t, map[string]any{"message": "@reader yarısı bitti token=SAHTE0000SAHTE0000", "title": "Durum"})},
				goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "rapor burada", "rapor.md")},
				goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page})},
			)
			events := f.run(t, tc.agent, "t1")
			for i, r := range toolOutputs(t, events) {
				if r.IsError {
					t.Fatalf("call %d: %s", i+1, r.Output)
				}
			}

			all, body := f.messages(t)
			sent := f.delivered(t)
			if len(sent) != 3 {
				t.Fatalf("deliveries in the room: %s", body)
			}
			for _, m := range all {
				if m.Type == room.MessageTypeMessage {
					t.Fatalf("a chat message nobody sent: %s", body)
				}
			}
			notice, file, artifact := sent[0], sent[1], sent[2]
			if notice.Type != "user_notice" || file.Type != "user_file" || artifact.Type != "user_artifact" {
				t.Fatalf("types %s %s %s", notice.Type, file.Type, artifact.Type)
			}
			for _, m := range sent {
				d := m.Delivery
				if d == nil || d.Type != m.Type || d.ID == "" || d.At == nil || d.Source == nil ||
					d.Source.Kind != "agent" || d.Source.ID != tc.agent || d.Source.Name != tc.name {
					t.Fatalf("%s: %s", m.Type, body)
				}
				if m.AgentID != tc.agent || m.TurnID != "t1" || len(m.Mentions) != 0 || m.Files != nil || !m.FilesReady {
					t.Fatalf("%s: %+v", m.Type, m)
				}
			}
			if notice.Delivery.Title != "Durum" || !strings.Contains(notice.Delivery.Message, "yarısı bitti") || notice.Content != notice.Delivery.Message {
				t.Fatalf("notice %+v %+v", notice, notice.Delivery)
			}
			if file.Content != "" || file.Delivery.Caption != "rapor burada" || len(file.Delivery.Files) != 1 || file.Delivery.Files[0].Name != "rapor.md" {
				t.Fatalf("file %+v %+v", file, file.Delivery)
			}
			if artifact.Content != "" || artifact.Delivery.Title != "Haftalık rapor" || artifact.Delivery.Version != 1 || !strings.HasPrefix(artifact.Delivery.ArtifactID, "art_") {
				t.Fatalf("artifact %+v %+v", artifact, artifact.Delivery)
			}
			preview := f.do(t, http.MethodGet, "/v1/rooms/"+f.roomID, "").Body.String()
			for _, text := range []string{body, preview, logText(events)} {
				for _, secret := range []string{artifactMark, "SAHTE0000", "DOSYA-ICERIGI"} {
					if strings.Contains(text, secret) {
						t.Fatalf("%q in:\n%s", secret, text)
					}
				}
			}

			// The participant's own log has the same three.
			logged := deliveriesOf(t, events)
			if len(logged) != 3 || logged[0].ID != notice.Delivery.ID || logged[1].ID != file.Delivery.ID || logged[2].ID != artifact.Delivery.ID {
				t.Fatalf("log %+v", logged)
			}

			// The mention in the notice woke nobody, and only the turn counts.
			queued, err := f.events.QueuedTurnCommands(context.Background(), f.session("reader"))
			if err != nil || len(queued) != 0 {
				t.Fatalf("reader was woken: %+v (%v)", queued, err)
			}
			rm, err := f.rooms.Get(context.Background(), f.roomID)
			if err != nil || rm.TotalTurns != 1 {
				t.Fatalf("turns %d (%v)", rm.TotalTurns, err)
			}

			// Whoever sees the room reads the file and the page where any
			// attachment is read, the person's paired device too.
			for _, id := range []string{file.Delivery.Files[0].AttachmentID, artifact.Delivery.AttachmentID} {
				a, err := f.store.Get(id)
				if err != nil || a.Sent == nil || a.Sent.SessionID != f.session(tc.agent) || a.Sent.ConversationID != "" {
					t.Fatalf("attachment %+v (%v)", a.Sent, err)
				}
				for _, device := range []string{"", "device-1"} {
					if w := f.doAs(t, device, http.MethodGet, "/v1/attachments/"+id, ""); w.Code != http.StatusOK {
						t.Fatalf("read by %q: %d %s", device, w.Code, w.Body.String())
					}
				}
			}
		})
	}
}

// Nothing of a delivery is in what another participant's turn is told.
func TestGroupDeliveryIsNotHistory(t *testing.T) {
	f := newGroupFixture(t)
	if _, err := f.rooms.Post(context.Background(), f.roomID, "reader", "ONCEKI-YORUM", nil); err != nil {
		t.Fatal(err)
	}
	writeSendFile(t, filepath.Join(f.workDir, "gizli-rapor.md"), "x\n")
	f.script(false,
		goalBridgeCall{tools.ToolNotifyUser, `{"message":"HABER-METNI","title":"HABER-BASLIGI"}`},
		goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "DOSYA-NOTU", "gizli-rapor.md")},
	)
	f.run(t, "coder", "t1")
	if sent := f.delivered(t); len(sent) != 2 {
		t.Fatalf("sent %+v", sent)
	}
	if w := f.do(t, http.MethodPost, "/v1/rooms/"+f.roomID+"/messages", `{"message":"@brand:claude durum ne"}`); w.Code != http.StatusOK {
		t.Fatalf("post %d %s", w.Code, w.Body.String())
	}
	queued, err := f.events.QueuedTurnCommands(context.Background(), f.session("brand:claude"))
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued %+v (%v)", queued, err)
	}
	prompt := string(queued[0].Command.Payload)
	if !strings.Contains(prompt, "ONCEKI-YORUM") {
		t.Fatalf("no history at all: %s", prompt)
	}
	for _, text := range []string{"HABER-METNI", "HABER-BASLIGI", "DOSYA-NOTU", "gizli-rapor.md"} {
		if strings.Contains(prompt, text) {
			t.Fatalf("%q in the history: %s", text, prompt)
		}
	}
	summaries, err := f.rooms.AgentSummaries(context.Background(), f.roomID)
	if err != nil || summaries["coder"].LastMessage != "" {
		t.Fatalf("coder's summary %+v (%v)", summaries["coder"], err)
	}
}

// The changed files stay on the turn's chat message, not on a later delivery.
func TestGroupDeliveryTakesNoChangedFiles(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	if _, err := f.rooms.PostTurn(ctx, f.roomID, "coder", "bitti", nil, "t1"); err != nil {
		t.Fatal(err)
	}
	f.script(false, goalBridgeCall{tools.ToolNotifyUser, `{"message":"haber"}`})
	f.run(t, "coder", "t1")
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: f.session("coder"), TurnID: "t1", ItemID: "w1", Type: sessionlog.ToolCompleted,
		Payload: mustJSON(router.StreamEvent{Type: "tool_result", Tool: tools.ToolWrite, FileChanges: []filechange.Change{{Path: "a.go", Insertions: 1}}})}); err != nil {
		t.Fatal(err)
	}
	all, body := f.messages(t)
	var message, delivery *groupMessage
	for i := range all {
		switch all[i].Type {
		case room.MessageTypeMessage:
			message = &all[i]
		case "user_notice":
			delivery = &all[i]
		}
	}
	if message == nil || delivery == nil || !strings.Contains(string(message.Files), "a.go") || delivery.Files != nil {
		t.Fatalf("%s", body)
	}
}

// Nobody can answer a card in a group chat: what would need one is refused at
// once and the turn ends.
func TestGroupDeliveryThatNeedsACardIsRefused(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		for _, kind := range []string{"outside the folder", "a secret's name", "an ask rule"} {
			t.Run(agent+" "+kind, func(t *testing.T) {
				f := newGroupFixture(t)
				writeSendFile(t, filepath.Join(f.workDir, ".env"), "A=1\n")
				var calls []goalBridgeCall
				switch kind {
				case "outside the folder":
					calls = []goalBridgeCall{{tools.ToolSendFileToUser, sendFileArgs(t, "", f.outside)}}
				case "a secret's name":
					calls = []goalBridgeCall{{tools.ToolSendFileToUser, sendFileArgs(t, "", ".env")}}
				case "an ask rule":
					f.deps.Engine.Rules = askRules(t)
					calls = []goalBridgeCall{
						{tools.ToolNotifyUser, `{"message":"sor"}`},
						{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})},
					}
				}
				refused := len(calls)
				if kind != "an ask rule" {
					calls = append(calls, goalBridgeCall{tools.ToolNotifyUser, `{"message":"devam"}`})
				}
				f.script(false, calls...)
				events := f.run(t, agent, "t1")
				out := toolOutputs(t, events)
				if len(out) != len(calls) {
					t.Fatalf("results %+v", out)
				}
				for _, r := range out[:refused] {
					if !r.IsError || kind == "an ask rule" && !strings.Contains(r.Output, "onay verecek kimse yok") {
						t.Fatalf("not refused: %+v", r)
					}
				}
				if len(f.broker.Pending()) != 0 || countHarnessEvents(events, sessionlog.ApprovalAsked) != 0 || storedAttachments(t, f.store) != 0 {
					t.Fatalf("a card or a copy: %s", logText(events))
				}
				// The tools are there: what needs no card went.
				if sent := f.delivered(t); len(sent) != len(calls)-refused {
					t.Fatalf("sent %+v", sent)
				}
			})
		}
	}
}

// The gap and the hour are the room's, shared by its participants.
func TestGroupNoticeLimitsAreTheRooms(t *testing.T) {
	f := newGroupFixture(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	f.deps.deliveryClock.now = func() time.Time { return now }
	for range 3 {
		f.script(false, goalBridgeCall{tools.ToolNotifyUser, `{"message":"merhaba"}`})
	}
	f.run(t, "coder", "t1")
	now = now.Add(tools.NoticeMinGap - time.Second)
	out := toolOutputs(t, f.run(t, "reader", "t2"))
	if len(f.delivered(t)) != 1 || len(out) != 1 || !out[0].IsError || !strings.Contains(out[0].Output, "1 saniye sonra") {
		t.Fatalf("the other participant %+v, room %+v", out, f.delivered(t))
	}
	now = now.Add(time.Second)
	f.run(t, "reader", "t3")
	if sent := f.delivered(t); len(sent) != 2 || sent[1].AgentID != "reader" {
		t.Fatalf("once the gap is over %+v", sent)
	}
}

func TestGroupParticipantUpdatesOnlyItsOwnArtifact(t *testing.T) {
	f := newGroupFixture(t)
	publish := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{publish}})
	f.run(t, "brand:claude", "t1")
	first := f.delivered(t)
	if len(first) != 1 {
		t.Fatalf("published %+v", first)
	}
	id := first[0].Delivery.ArtifactID
	update := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>2</p>", "action": "update", "artifact_id": id})}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{update}}, goalBridgeTurn{calls: []goalBridgeCall{update}})
	out := toolOutputs(t, f.run(t, "brand:codex", "t2"))
	if len(f.delivered(t)) != 1 || len(out) != 1 || !out[0].IsError || !strings.Contains(out[0].Output, "böyle bir artifact yok") {
		t.Fatalf("another participant's %+v", out)
	}
	f.run(t, "brand:claude", "t3")
	if sent := f.delivered(t); len(sent) != 2 || sent[1].Delivery.ArtifactID != id || sent[1].Delivery.Version != 2 {
		t.Fatalf("its own %+v", sent)
	}
}

// A failed attempt's deliveries are not in the room twice.
func TestRetriedGroupTurnDoesNotRepeatDeliveries(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		t.Run(agent, func(t *testing.T) {
			f := newGroupFixture(t)
			writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# Rapor\n")
			calls := []goalBridgeCall{
				{tools.ToolNotifyUser, `{"message":"başladım"}`},
				{tools.ToolSendFileToUser, sendFileArgs(t, "rapor", "rapor.md")},
				{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})},
			}
			again := append(slices.Clone(calls), goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>yeni</p>", "title": "Yeni"})})
			f.script(true, calls...)
			f.script(false, again...)
			cmd := f.command(t, agent, f.session(agent), "t1")
			if err := <-f.attempt(t, cmd, 1, 3); err == nil {
				t.Fatal("the first attempt did not fail")
			}
			before := f.delivered(t)
			if len(before) != 3 {
				t.Fatalf("first attempt %+v", before)
			}
			if err := <-f.attempt(t, cmd, 2, 3); err != nil {
				t.Fatal(err)
			}
			after := f.delivered(t)
			if len(after) != 4 || after[3].Delivery.Title != "Yeni" || storedAttachments(t, f.store) != 3 {
				t.Fatalf("after the retry %+v, %d stored", after, storedAttachments(t, f.store))
			}
			for i, r := range toolOutputs(t, f.log(t, f.session(agent)))[3:] {
				if r.IsError {
					t.Fatalf("retried call %d: %s", i+1, r.Output)
				}
			}
		})
	}
}

// After an approval that outlived the gateway a group turn has the tools it had,
// and what it sends is in the room.
func TestResumedGroupTurnKeepsTheDeliveryTools(t *testing.T) {
	f := newGroupFixture(t, finalTurn("tamam"), toolTurn(tools.ToolNotifyUser, `{"message":"devam ettim"}`))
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
	sent := f.delivered(t)
	if len(sent) != 1 || sent[0].Delivery.Message != "devam ettim" || sent[0].TurnID != "t-resumed" || sent[0].Delivery.Source.ID != "coder" {
		t.Fatalf("sent %+v", sent)
	}
}

// A closed room takes no more messages: the call says so and no copy is left.
func TestClosedGroupTakesNoDelivery(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	d, req, recorder := f.boundDelivery(t, "t1")
	defer d.open(recorderSink(ctx, recorder))()
	if err := req.Notices.Publish(ctx, tools.Notice{ID: "ntc_1", Message: "açıkken", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	f.closeRoom(t)
	if err := req.Notices.Publish(ctx, tools.Notice{ID: "ntc_2", Message: "kapalıyken", At: time.Now()}); err == nil {
		t.Fatal("a closed room took a notice")
	}
	if sent := f.delivered(t); len(sent) != 1 {
		t.Fatalf("sent %+v", sent)
	}
	if logged := deliveriesOf(t, f.log(t, f.session("coder"))); len(logged) != 1 {
		t.Fatalf("logged %+v", logged)
	}
}

// A delivery the room did not take says why - to the model and in the gateway's
// log, which gets nothing of what was being sent. "The turn ended" is said only
// of a turn that did.
func TestGroupDeliveryNotKeptSaysWhy(t *testing.T) {
	const secret = "GONDERILEN-ICERIK"
	for _, tc := range []struct {
		name, want string
		// fail makes the room refuse the write.
		fail func(t *testing.T, f *deliveryFixture)
	}{
		{"a closed group", "grup kapalı, teslim edilmedi", func(t *testing.T, f *deliveryFixture) { f.closeRoom(t) }},
		{"a write that failed", "teslim edilemedi, yeniden dene", func(t *testing.T, f *deliveryFixture) {
			// The room goes between the check that it stands and the write.
			f.deps.roomDeletes.writing = func() func() {
				_ = f.rooms.Close()
				return func() {}
			}
		}},
	} {
		for _, messageType := range []string{"user_notice", "user_file", "user_artifact"} {
			t.Run(tc.name+" "+messageType, func(t *testing.T) {
				f := newGroupFixture(t)
				ctx := context.Background()
				d, req, recorder := f.boundDelivery(t, "t1")
				closeDeliveries := d.open(recorderSink(ctx, recorder))
				defer closeDeliveries()
				send := func() error {
					switch messageType {
					case "user_notice":
						return req.Notices.Publish(ctx, tools.Notice{ID: "ntc_1", Title: secret, Message: secret, At: time.Now()})
					case "user_file":
						return req.Files.Publish(ctx, tools.FileDelivery{ID: "uf_1", Caption: secret, At: time.Now(),
							Files: []tools.SentFile{{AttachmentID: "att_1", Name: secret, Size: 1}}})
					}
					return req.Artifacts.Publish(ctx, tools.Artifact{ID: "uar_1", Title: secret, At: time.Now(),
						StoredArtifact: tools.StoredArtifact{ArtifactID: "art_1", Version: 1, AttachmentID: "att_1", Size: 1}})
				}
				var logged bytes.Buffer
				previous := log.Writer()
				log.SetOutput(&logged)
				t.Cleanup(func() { log.SetOutput(previous) })
				tc.fail(t, f)

				if err := send(); err == nil || err.Error() != tc.want {
					t.Fatalf("%v, want %q", err, tc.want)
				}
				line := logged.String()
				if !strings.Contains(line, f.roomID) || !strings.Contains(line, messageType) || !strings.Contains(line, "room: ") {
					t.Fatalf("logged %q", line)
				}
				if strings.Contains(line, secret) || strings.Contains(line, f.workDir) {
					t.Fatalf("the log has what was sent: %q", line)
				}
				// With its store closed there is no room to ask about any more.
				if tc.name == "a closed group" {
					closeDeliveries()
					if err := send(); !errors.Is(err, errNoticeNoTurn) {
						t.Fatalf("after the turn: %v", err)
					}
				}
			})
		}
	}
}

// What the room has is sent, whether or not the session log took it too: the
// call succeeds and the turn's next run knows of it.
func TestGroupDeliveryGoesByTheRoom(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	d, req, _ := f.boundDelivery(t, "t1")
	defer d.open(func(router.StreamEvent) error { return errors.New("günlük yazılamıyor") })()
	if err := req.Notices.Publish(ctx, tools.Notice{ID: "ntc_1", Title: "Durum", Message: "haber", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if sent := f.delivered(t); len(sent) != 1 || len(deliveriesOf(t, f.log(t, f.session("coder")))) != 0 {
		t.Fatalf("sent %+v", sent)
	}
	next, err := f.deps.subagentDelivery(ctx, f.session("coder"), "t1")
	if err != nil || next == nil || !next.noticeSent("Durum", "haber") {
		t.Fatalf("the next run %+v (%v)", next, err)
	}
}

func TestGroupDeleteReleasesItsParticipantsFiles(t *testing.T) {
	f := newGroupFixture(t)
	writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# Rapor\n")
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{
		{tools.ToolSendFileToUser, sendFileArgs(t, "", "rapor.md")},
		{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": artifactPage(0)})},
	}})
	f.run(t, "brand:claude", "t1")
	if sent := f.delivered(t); len(sent) != 2 {
		t.Fatalf("sent %+v", sent)
	}
	kept, err := f.store.ImportFile("k.txt", strings.NewReader("kalır"), "", "baska-oturum")
	if err != nil {
		t.Fatal(err)
	}
	f.closeRoom(t)
	if w := f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, ""); w.Code != http.StatusOK {
		t.Fatalf("delete %d %s", w.Code, w.Body.String())
	}
	if _, err := f.store.Get(kept.ID); err != nil || storedAttachments(t, f.store) != 1 {
		t.Fatalf("%d stored (%v)", storedAttachments(t, f.store), err)
	}
}
