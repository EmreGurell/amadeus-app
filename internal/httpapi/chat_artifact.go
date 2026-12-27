package httpapi

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// Pages the model shows the person (H7.3d-1, Artifact) in the gateway's main
// chat, on the turns that have SendFileToUser (chat_send_file.go). A version is
// stored as a sent file of the chat (attachments_artifact.go) and the turn's
// outlet publishes one user_artifact event naming it. The page is read back
// through GET /v1/attachments/{id} like any attachment, under its rules for
// markup; there is no endpoint that serves it as a page.

// journalTypeUserArtifact is the stream event of a page shown to the person.
// Its journal item is the notice line (journalTypeNotice) with artifact_id and
// the rest, for journalTypeUserFile's reason.
const journalTypeUserArtifact = turnregistry.EventUserArtifact

// artifactOrder keeps a chat's versions in order (fix round 1, finding 3): the
// bridge's MCP server runs calls at the same time, and a version stored first
// must be published first. One call of a chat at a time is between the two;
// chats do not wait for each other. Its zero value is ready.
type artifactOrder struct {
	mu    sync.Mutex
	chats map[string]*artifactTurn
}

type artifactTurn struct {
	// held has room for one: sending takes the turn, so a wait can be left.
	held chan struct{}
	// refs: the holder and those waiting (under artifactOrder.mu).
	refs int
}

// take waits for sessionID's turn; done gives it to the next. When ctx ends
// first, there is no turn and nothing to give back.
func (o *artifactOrder) take(ctx context.Context, sessionID string) (done func(), err error) {
	o.mu.Lock()
	if o.chats == nil {
		o.chats = make(map[string]*artifactTurn)
	}
	c := o.chats[sessionID]
	if c == nil {
		c = &artifactTurn{held: make(chan struct{}, 1)}
		o.chats[sessionID] = c
	}
	c.refs++
	o.mu.Unlock()
	leave := func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if c.refs--; c.refs == 0 {
			delete(o.chats, sessionID)
		}
	}
	select {
	case c.held <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
	return func() {
		<-c.held
		leave()
	}, nil
}

// waiting is how many calls hold sessionID's turn or wait for it.
func (o *artifactOrder) waiting(sessionID string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.chats[sessionID]; c != nil {
		return c.refs
	}
	return 0
}

// chatArtifactHost is Artifact's host for a turn of sessionID; the arguments
// are chatFileHost's. Nil (no tool) when the gateway runs with -artifact=false
// or has no attachment store.
func chatArtifactHost(deps *HarnessDeps, store *AttachmentStore, sessionID, conversationID string, outlet *turnOutlet, person bool) *tools.ArtifactHost {
	if deps == nil || deps.ArtifactOff || store == nil {
		return nil
	}
	conversationID = sentConversationID(conversationID)
	return &tools.ArtifactHost{
		SessionID: sessionID,
		Limiter:   &deps.artifacts,
		Person:    person,
		Snapshot:  store.snapshotFile,
		Classify:  classifySentFile,
		Check:     func(artifactID string) error { return store.CheckArtifact(artifactID, conversationID, sessionID) },
		Store: func(artifactID, title string, body io.Reader) (tools.StoredArtifact, error) {
			a, err := store.ImportArtifact(artifactID, title, body, conversationID, sessionID)
			if err != nil {
				return tools.StoredArtifact{}, err
			}
			return tools.StoredArtifact{ArtifactID: a.Sent.Artifact.ID, Version: a.Sent.Artifact.Version, AttachmentID: a.ID, Size: a.Size}, nil
		},
		Order:   func(ctx context.Context) (func(), error) { return deps.artifactOrder.take(ctx, sessionID) },
		Release: func(attachmentID string) { _ = store.WithdrawArtifact(attachmentID) },
		Publish: func(_ context.Context, a tools.Artifact) error {
			return outlet.publish(userArtifactEvent(a))
		},
	}
}

// userArtifactEvent is the stream event of a.
func userArtifactEvent(a tools.Artifact) router.StreamEvent {
	at := a.At.UTC()
	return router.StreamEvent{Type: turnregistry.EventUserArtifact, NoticeID: a.ID, ArtifactID: a.ArtifactID, Version: a.Version,
		Title: a.Title, AttachmentID: a.AttachmentID, Size: a.Size, At: &at}
}

// journalUserArtifact is the journal item of a page shown to the person, given
// as its event: what the live writer and the import both write.
func journalUserArtifact(ev router.StreamEvent) chatjournal.ItemData {
	id, _ := chatjournal.Bound(ev.NoticeID, maxListedBytes)
	line, _ := chatjournal.Bound(fmt.Sprintf("Artifact hazır: %s (sürüm %d)", ev.Title, ev.Version), chatjournal.MaxNoteBytes)
	d := chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: line, Title: ev.Title,
		ArtifactID: ev.ArtifactID, Version: ev.Version, AttachmentID: ev.AttachmentID, Size: ev.Size, PublishID: id}
	if ev.At != nil {
		d.At = ev.At.UTC().Format(time.RFC3339Nano)
	}
	return d
}
