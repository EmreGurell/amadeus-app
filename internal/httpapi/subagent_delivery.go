package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"amadeus/internal/agyacp"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// NotifyUser, SendFileToUser and Artifact on the queued turns of a main chat's
// sub-agents (H7.3e-1a): native and the Claude / Codex bridge, and a native
// turn that goes on after an approval. What a sub-agent hands to the person
// stays in its own view: the event (user_notice, user_file, user_artifact, the
// main chat's, with source) goes to the sub-agent's session log and nowhere
// else. The main chat's stream, journal and model get nothing of it; its list
// of sub-agents names the last one without its content (roomstate.LastNotice).
//
// Of the sub-agent rooms only one a main chat owns has them: its owner's session
// is a chat this gateway opened (ChatStreamSessions.hasChat), and the room was
// not opened from a session that only bears a chat's id (room.Room.Origin; the
// raw /v1/mcp endpoint takes the client's word for it). A loop's room (owned by
// an agent's own session) and a queued turn of no room do not, and neither does
// the chat itself when the queue runs a turn of it.
//
// A group chat's participants have them too (H7.3e-2a), on the same hosts, with
// what differs there in group_delivery.go: only the person opens a group room.

// deliverySourceAgent is a participant's event's source kind.
const deliverySourceAgent = "agent"

// deliveryClock is the time the deliveries go by; nil fields are the wall
// clock's.
type deliveryClock struct {
	now func() time.Time
	// after is a timer: what fires once d is over, and what lets go of it.
	after func(d time.Duration) (fired <-chan time.Time, stop func())
}

func (c deliveryClock) timer(d time.Duration) (fired <-chan time.Time, stop func()) {
	if c.after != nil {
		return c.after(d)
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// deliveryAskTimeout is how long a sub-agent's delivery waits for a person at
// its approval card before the call is refused and the turn goes on (H7.3e-1a
// fix 1). A sub-agent may run with nobody looking at it, and its owner waits.
const deliveryAskTimeout = 10 * time.Minute

// subagentDelivery is the three tools' side of one run of a queued turn. Nil is
// a turn without them; every method is safe on it.
type subagentDelivery struct {
	owner                     string // the main chat; "" for a group
	deps                      *HarnessDeps
	sessionID, roomID, turnID string
	// group: the participant is in a group chat (group_delivery.go).
	group  bool
	source router.EventSource
	outlet turnOutlet
	// earlier are the turn's deliveries already made - in the log, a group's in
	// its room -: those of an attempt that failed, or from before the approval
	// the turn stopped at.
	earlier []router.StreamEvent
	// renewed are the artifacts this run put a version of in place itself, by
	// id: an earlier attempt's version of one is shown no longer.
	renewed sync.Map
}

// subagentDelivery is sessionID's, for its turn turnID, or nil when the session
// is neither a sub-agent of a main chat nor in a group chat. An error is the
// caller's to fail on: going on without the tools would change the turn's tool
// list between its runs.
func (d *HarnessDeps) subagentDelivery(ctx context.Context, sessionID, turnID string) (*subagentDelivery, error) {
	if d.Engine == nil || d.Engine.Room == nil || d.Events == nil || turnID == "" {
		return nil, nil
	}
	rooms := d.Engine.Room
	failed := func(err error) (*subagentDelivery, error) {
		return nil, fmt.Errorf("httpapi: oturumun odası okunamadı: %w", err)
	}
	roomID, found, err := rooms.RoomForSession(ctx, sessionID)
	if err != nil {
		return failed(err)
	}
	if !found {
		return nil, nil
	}
	rm, err := rooms.Get(ctx, roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		return nil, nil
	}
	if err != nil {
		return failed(err)
	}
	group := rm.Kind == room.KindGroup
	var owner string // the main chat
	if !group {
		// A room from before origins were kept goes by its owner alone.
		if rm.Kind != room.KindSubagent || rm.Origin == room.OriginSession {
			return nil, nil
		}
		var found bool
		owner, found, err = rooms.OwnerSession(ctx, roomID)
		if err != nil {
			return failed(err)
		}
		if !found || owner == sessionID {
			return nil, nil
		}
		chat, err := d.chats.hasChat(owner)
		if err != nil {
			return nil, fmt.Errorf("httpapi: yardımcı botun sohbeti okunamadı: %w", err)
		}
		if !chat {
			return nil, nil
		}
	}
	participants, err := rooms.Participants(ctx, roomID)
	if err != nil {
		return failed(err)
	}
	s := &subagentDelivery{deps: d, sessionID: sessionID, roomID: roomID, turnID: turnID, group: group, owner: owner,
		source: router.EventSource{Kind: deliverySourceAgent}}
	for _, p := range participants {
		if p.SessionID == sessionID {
			s.source.ID, s.source.Name = p.AgentID, d.deliveryName(p.AgentID)
		}
	}
	var made []json.RawMessage
	if group {
		if made, err = rooms.TurnDeliveries(ctx, roomID, s.source.ID, turnID); err != nil {
			return failed(err)
		}
	} else {
		logged, err := d.Events.TurnDeliveries(ctx, sessionID, turnID)
		if err != nil {
			return nil, err
		}
		for _, e := range logged {
			made = append(made, e.Payload)
		}
	}
	for _, payload := range made {
		var ev router.StreamEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			return nil, fmt.Errorf("httpapi: turun önceki teslimi okunamadı: %w", err)
		}
		s.earlier = append(s.earlier, ev)
	}
	return s, nil
}

// deliveryName is the name people know a participant by.
func (d *HarnessDeps) deliveryName(agentID string) string {
	switch brand, _ := roomParticipantBrandID(agentID); brand {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case agyacp.Brand:
		return "Antigravity"
	}
	if d.Engine.Agents != nil {
		if agent, ok := d.Engine.Agents.Resolve(agentID); ok && agent.Name != "" {
			return agent.Name
		}
	}
	if tools.IsExploreWorker(d.Engine.Agents, agentID) {
		return "Arama"
	}
	return agentID
}

// reminderTurn says whether this turn is the "finish with ReturnResult" turn the
// gateway opened for the result its agent owes (subagent_result.go): its id is
// the one that reminder's key gives.
func (s *subagentDelivery) reminderTurn() bool {
	return s.deps.isReminderTurn(context.Background(), s.sessionID, s.turnID)
}

// bind puts the tools' hosts on req: the main chat's (its switches, limits and
// store), with the room as the limits' key - its participants share them - and
// the participant's own session as the owner of what is stored, in no
// conversation, so one participant cannot update another's artifact. A person
// reads the sub-agent's view and its approval strip, so a card can be opened; a
// group chat's has none, so there nothing opens one (group_delivery.go).
//
// What the turn sent before this run of it counts toward its bounds. resumed:
// the run goes on after an approval with the conversation it had. Otherwise it
// starts from the turn's beginning, perhaps again after an attempt that failed,
// whose model is not remembered: what that attempt sent - the same notice,
// files or page - answers as sent, under the id it has, and takes nothing of
// the turn's bounds or the room's hour a second time.
//
// A sub-agent's cards of the three tools end after deliveryAskTimeout, and
// nothing is stored or published once the room is being deleted
// (subagent_room_delete.go).
func (s *subagentDelivery) bind(req *engine.Request, resumed bool) {
	if s == nil {
		return
	}
	var sent struct{ notices, files, artifacts int }
	for _, ev := range s.earlier {
		switch sessionlog.Type(ev.Type) {
		case sessionlog.UserNotice:
			// A hook's warning is not one of the model's notices.
			if !tools.IsHookNotice(ev.NoticeID) {
				sent.notices++
			}
		case sessionlog.UserFile:
			sent.files += len(ev.Files)
		case sessionlog.UserArtifact:
			sent.artifacts++
		}
	}
	clock := s.deps.deliveryClock
	asking := []string{tools.ToolNotifyUser, tools.ToolSendFileToUser, tools.ToolArtifact}
	if !s.group { // the browser (H9.1f): its cards are bounded the same way
		req.SubagentBrowser, req.SubagentOf = true, s.owner
		asking = append(asking, tools.ToolBrowser, tools.ToolBrowserAct, tools.ToolComputer, tools.ToolComputerAct)
	}
	if s.group || s.reminderTurn() {
		// No person is behind a group turn or the result reminder: a card
		// would wait for nobody.
		req.NoCards = asking
	} else {
		req.AskExpiry = &approval.AskExpiry{Tools: asking, After: deliveryAskTimeout, Timer: clock.after}
	}
	// The line of a hook that could not run (H8.1b) goes where the notices do.
	warn := hookNotice(&s.outlet)
	req.HookNotice = func(ctx context.Context, n tools.Notice) error {
		return s.deliver(func() error { return warn(ctx, n) })
	}
	if h := chatNoticeHost(s.deps, s.sessionID, &s.outlet); h != nil {
		h.SessionID, h.Sent, h.Now = s.roomID, sent.notices, clock.now
		if !resumed && sent.notices > 0 {
			h.Delivered = s.noticeSent
		}
		publish := h.Publish
		h.Publish = func(ctx context.Context, n tools.Notice) error {
			return s.deliver(func() error { return publish(ctx, n) })
		}
		req.Notices = h
	}
	if h := chatFileHost(s.deps, s.deps.attachments, s.sessionID, "", &s.outlet, !s.group); h != nil {
		h.SessionID, h.Sent, h.Now = s.roomID, sent.files, clock.now
		if !resumed && sent.files > 0 {
			h.Delivered = s.filesSent
		}
		store, publish := h.Store, h.Publish
		h.Store = func(name string, body io.Reader) (f tools.SentFile, err error) {
			err = s.deliver(func() error { f, err = store(name, body); return err })
			return f, err
		}
		h.Publish = func(ctx context.Context, d tools.FileDelivery) error {
			return s.deliver(func() error { return publish(ctx, d) })
		}
		req.Files = h
	}
	if h := chatArtifactHost(s.deps, s.deps.attachments, s.sessionID, "", &s.outlet, !s.group); h != nil {
		h.SessionID, h.Sent, h.Now = s.roomID, sent.artifacts, clock.now
		if !resumed && sent.artifacts > 0 {
			h.Delivered = s.artifactSent
		}
		store, publish := h.Store, h.Publish
		h.Store = func(artifactID, title string, body io.Reader) (a tools.StoredArtifact, err error) {
			err = s.deliver(func() error { a, err = store(artifactID, title, body); return err })
			return a, err
		}
		h.Publish = func(ctx context.Context, a tools.Artifact) error {
			err := s.deliver(func() error { return publish(ctx, a) })
			if err == nil {
				s.renewed.Store(a.ArtifactID, true)
			}
			return err
		}
		req.Artifacts = h
	}
}

// deliver runs one step of a delivery while the room stands.
func (s *subagentDelivery) deliver(step func() error) error {
	return s.deps.roomDeletes.deliver(s.deps.Engine.Room, s.roomID, step)
}

// open lets the tools publish until close is called: record keeps the event,
// source filled in, and its error is the call's; a group's goes to the room
// first (keepInRoom).
func (s *subagentDelivery) open(record func(router.StreamEvent) error) (close func()) {
	if s == nil {
		return func() {}
	}
	return s.outlet.openChecked(func(ev router.StreamEvent) error {
		source := s.source
		ev.Source = &source
		if s.group {
			return s.keepInRoom(ev, record)
		}
		return record(ev)
	})
}

func (s *subagentDelivery) noticeSent(title, message string) bool {
	for _, ev := range s.earlier {
		if ev.Type == string(sessionlog.UserNotice) && ev.Title == title && ev.Message == message {
			return true
		}
	}
	return false
}

// filesSent is FileHost.Delivered: an earlier attempt's delivery of these files
// - their names, in this order, and contents - under this caption. A file not
// read yet counts by its name.
func (s *subagentDelivery) filesSent(caption string, files []tools.DeliveredFile) ([]tools.SentFile, bool) {
	for _, ev := range s.earlier {
		if ev.Type != string(sessionlog.UserFile) || ev.Caption != caption || len(ev.Files) != len(files) {
			continue
		}
		same := true
		var sent []tools.SentFile
		for i, f := range files {
			old := ev.Files[i]
			// The event has the name the store gave the file.
			same = same && old.Name == safeAttachmentName(f.Name) && s.sameContent(old.AttachmentID, old.Size, f.Body, f.Size)
			sent = append(sent, tools.SentFile{AttachmentID: old.AttachmentID, Name: old.Name, MIME: old.MIME, Size: old.Size})
		}
		if same {
			return sent, true
		}
	}
	return nil, false
}

// artifactSent is ArtifactHost.Delivered: the version an earlier attempt
// published of this title and page, as a new artifact's first one or as one of
// artifactID, which the model can go on updating. The newest such one, and none
// of an artifact this run put another version of since: going back to a page is
// an update like any other.
func (s *subagentDelivery) artifactSent(artifactID, title string, page io.ReaderAt, size int64) (tools.StoredArtifact, bool) {
	for _, old := range slices.Backward(s.earlier) {
		if old.Type != string(sessionlog.UserArtifact) || old.Title != title ||
			old.ArtifactID != artifactID && (artifactID != "" || old.Version != 1) {
			continue
		}
		if _, renewed := s.renewed.Load(old.ArtifactID); renewed || !s.sameContent(old.AttachmentID, old.Size, page, size) {
			continue
		}
		return tools.StoredArtifact{ArtifactID: old.ArtifactID, Version: old.Version, AttachmentID: old.AttachmentID, Size: old.Size}, true
	}
	return tools.StoredArtifact{}, false
}

// sameContent reports whether the stored file id, of size bytes, holds the
// bodySize bytes of body; false when it is gone. A nil body is not read yet:
// nothing speaks against it.
func (s *subagentDelivery) sameContent(id string, size int64, body io.ReaderAt, bodySize int64) bool {
	if body == nil {
		return true
	}
	if size != bodySize {
		return false
	}
	attachment, err := s.deps.attachments.Get(id)
	if err != nil {
		return false
	}
	x, err := os.Open(attachment.Path)
	if err != nil {
		return false
	}
	defer x.Close()
	y := io.NewSectionReader(body, 0, bodySize)
	p, q := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, errX := io.ReadFull(x, p)
		m, errY := io.ReadFull(y, q)
		if !bytes.Equal(p[:n], q[:m]) {
			return false
		}
		if errX != nil || errY != nil {
			ended := func(err error) bool { return err == io.EOF || err == io.ErrUnexpectedEOF }
			return ended(errX) && ended(errY)
		}
	}
}

// ReleaseSessions removes what the model handed to the person in the sessions,
// in no conversation: a deleted room's sub-agents' files and artifact versions.
// Artifact records go by their own rule (attachments_artifact.go).
func (s *AttachmentStore) ReleaseSessions(sessions []string) error {
	gone := make(map[string]bool, len(sessions))
	for _, id := range sessions {
		gone[id] = id != ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var failed error
	for id, f := range s.sent {
		if f.sent.ConversationID == "" && gone[f.sent.SessionID] {
			failed = errors.Join(failed, s.removeSentLocked(id))
		}
	}
	return failed
}
