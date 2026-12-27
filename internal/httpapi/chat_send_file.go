package httpapi

import (
	"context"
	"io"
	"os"
	"strings"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// Files the model hands to the person (H7.3c-1, SendFileToUser) in the
// gateway's main chat, on the turns that have NotifyUser (chat_notice.go):
// native, the gateway's own goal and resume turns included, and the Claude /
// Codex bridge as mcp__amadeus__SendFileToUser.
//
// A file is copied into the attachment store as one the server made, bound to
// the chat from the start (ImportFile; how long it stays: attachments_sent.go),
// and the turn's outlet publishes one user_file event naming the copies.

// journalTypeUserFile is the stream event of files handed to the person. Its
// journal item is the notice line (journalTypeNotice) with file_id, files,
// caption and at, for journalTypeUserNotice's reason: a desktop from before the
// clients' slice refuses a resumed turn holding an item type it does not know,
// and shows this one as "Dosya gönderildi: …"; file_id tells a newer reader
// what it is.
const journalTypeUserFile = turnregistry.EventUserFile

// chatFileHost is SendFileToUser's host for a turn of sessionID, publishing
// through outlet, the turn's own; person: a person reads the turn, so a card
// can be opened. conversationID is the id the dashboard keeps the chat under,
// as the request gave it; one that is none is left out. Nil (no tool) when the
// gateway runs with -send-file=false or has no attachment store.
func chatFileHost(deps *HarnessDeps, store *AttachmentStore, sessionID, conversationID string, outlet *turnOutlet, person bool) *tools.FileHost {
	if deps == nil || deps.SendFileOff || store == nil {
		return nil
	}
	conversationID = sentConversationID(conversationID)
	return &tools.FileHost{
		SessionID: sessionID,
		Limiter:   &deps.files,
		Person:    person,
		Snapshot:  store.snapshotFile,
		Classify:  classifySentFile,
		Store: func(name string, body io.Reader) (tools.SentFile, error) {
			a, err := store.ImportFile(name, body, conversationID, sessionID)
			if err != nil {
				return tools.SentFile{}, err
			}
			return tools.SentFile{AttachmentID: a.ID, Name: a.Name, MIME: a.MIME, Size: a.Size}, nil
		},
		Release: func(ids []string) { _ = store.Release(ids) },
		Publish: func(_ context.Context, d tools.FileDelivery) error {
			return outlet.publish(userFileEvent(d))
		},
	}
}

// sentConversationID is the id the request gave its conversation, "" when it
// is not one.
func sentConversationID(id string) string {
	if !journalIDPattern.MatchString(id) {
		return ""
	}
	return id
}

// classifySentFile says why the store would not take f under name.
func classifySentFile(name string, f *os.File) error {
	_, _, err := classifyHandedFile(safeAttachmentName(name), "", f)
	return err
}

// userFileEvent is the stream event of d.
func userFileEvent(d tools.FileDelivery) router.StreamEvent {
	at := d.At.UTC()
	ev := router.StreamEvent{Type: turnregistry.EventUserFile, NoticeID: d.ID, Caption: d.Caption, At: &at}
	for _, f := range d.Files {
		ev.Files = append(ev.Files, router.UserFile{AttachmentID: f.AttachmentID, Name: f.Name, MIME: f.MIME, Size: f.Size})
	}
	return ev
}

// journalUserFile is the journal item of files handed to the person: what the
// live writer and the import both write.
func journalUserFile(id, caption string, at *time.Time, files []chatjournal.ItemFile) chatjournal.ItemData {
	id, _ = chatjournal.Bound(id, maxListedBytes)
	d := chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted,
		Text: userFileLine(files, caption), FileID: id, Files: files, Caption: caption}
	if at != nil {
		d.At = at.UTC().Format(time.RFC3339Nano)
	}
	return d
}

// userFileLine is the line a reader that does not know the item shows.
func userFileLine(files []chatjournal.ItemFile, caption string) string {
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name+" ("+tools.FileSizeText(f.Size)+")")
	}
	line := "Dosya gönderildi: " + strings.Join(names, ", ")
	if caption != "" {
		line += " - " + caption
	}
	line, _ = chatjournal.Bound(line, chatjournal.MaxNoteBytes)
	return line
}
