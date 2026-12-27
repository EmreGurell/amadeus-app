package httpapi

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Files the model handed to the person (SendFileToUser) in the attachment
// store (H7.3c-1 fix 1, finding 3). They are stored as attached, so the 24
// hour cleanup of unsent uploads is not about them, and the model makes them
// at no one's request, so they are kept by rules of their own:
//
//   - each carries the chat it was sent in (sentFileMetadata);
//   - deleting the chat releases them like its other attachments: the gateway
//     has no chat to delete, the desktop sends the ids the backend queued to
//     POST /v1/attachments/release;
//   - one not opened for sentFileRetention goes (CleanupExpired, hourly);
//   - together they take at most sentFilesMaxBytes and are at most
//     sentFilesMaxCount; past either the ones opened longest ago go, when a new
//     one is stored and in the cleanup.
//
// A file let go answers 404, which the clients show as a file that is gone.
// Uploads and generated images carry no such mark: none of this counts or
// removes them.

const (
	sentFilesMaxBytes int64 = 2 << 30
	// sentFilesMaxCount bounds their number: a small file takes a directory
	// and a metadata file whatever its size. The records of artifacts
	// (attachments_artifact.go) are held to the same number.
	sentFilesMaxCount = 20_000
	sentFileRetention = 90 * 24 * time.Hour
	// sentAccessStep is how far behind a sent file's last opening may be: it
	// is written at most once in that time.
	sentAccessStep = time.Hour
	// sentSnapshotPrefix names a snapshot in the moment it has a name.
	sentSnapshotPrefix = ".tmp-snapshot-"
)

func (s *AttachmentStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// ImportFile copies body into the store as an already-attached chat file the
// server made (H7.3c-1, a file the model hands to the person), under name and
// the uploads' own rules for size, type and name, bound to the chat it is sent
// in (conversationID may be empty: the turn had none).
func (s *AttachmentStore) ImportFile(name string, body io.Reader, conversationID, sessionID string) (Attachment, error) {
	if !s.acquireUploadSlot() {
		return Attachment{}, errAttachmentUploadLimit
	}
	defer s.releaseUploadSlot()
	sent := &sentFileMetadata{ConversationID: conversationID, SessionID: sessionID, LastAccess: s.clock().UTC()}
	return s.storeAttached(func(string) string { return name }, "", body, image.Config{}, sent)
}

// snapshotFile is an empty private file on the store's disk for a file about
// to be sent. Its name is taken away at once: no one else can open it, and it
// is gone when it is closed, the gateway stopping included.
func (s *AttachmentStore) snapshotFile() (*os.File, error) {
	file, err := os.CreateTemp(s.root, sentSnapshotPrefix+"*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// cleanupSnapshot removes a snapshot left with its name by a gateway that
// stopped between the two steps of snapshotFile.
func (s *AttachmentStore) cleanupSnapshot(entry os.DirEntry, now time.Time) {
	if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) >= time.Hour {
		_ = os.Remove(filepath.Join(s.root, entry.Name()))
	}
}

// sentFile is one sent file as the store's keeping sees it: at is when it was
// last opened, or, of an artifact's versions, when any of them was.
type sentFile struct {
	id   string
	size int64
	at   time.Time
	sent *sentFileMetadata
}

// scanSentLocked reads the store's sent files (s.sent) from its directory, as
// entries lists it: when the store opens and again in the hourly cleanup. In
// between every write and removal keeps s.sent in step, so a call reads no
// directory (H7.3d-1 fix round 1, finding 4). s.mu is held.
func (s *AttachmentStore) scanSentLocked(entries []os.DirEntry) {
	s.sent = make(map[string]sentFile)
	for _, entry := range entries {
		if !entry.IsDir() || !validAttachmentID(entry.Name()) {
			continue
		}
		if meta, err := readAttachmentMetadata(filepath.Join(s.root, entry.Name())); err == nil && meta.Sent != nil {
			s.sent[entry.Name()] = sentFile{entry.Name(), meta.Size, meta.Sent.LastAccess, meta.Sent}
		}
	}
}

// sentFilesLocked are the store's sent files. The versions of an artifact
// (attachments_artifact.go) have one at between them, their record's, so they
// expire together and, with the bounds taking the lowest of them first, the
// newest is the last to go: an artifact in use keeps its page. s.mu is held.
func (s *AttachmentStore) sentFilesLocked() []sentFile {
	files := make([]sentFile, 0, len(s.sent))
	for _, f := range s.sent {
		if a := f.sent.Artifact; a != nil {
			if r, ok := s.artifacts[a.ID]; ok {
				f.at = r.LastAccess
			}
		}
		files = append(files, f)
	}
	return files
}

// removeSentLocked removes the sent file id, its view with it. s.mu is held.
func (s *AttachmentStore) removeSentLocked(id string) error {
	if err := os.RemoveAll(filepath.Join(s.root, id)); err != nil {
		return fmt.Errorf("remove sent file %s: %w", id, err)
	}
	delete(s.sent, id)
	return s.removeReadViewLocked(id)
}

// sortSentFiles puts files in the order the bound takes them: the ones opened
// longest ago first, an artifact's versions from its oldest.
func sortSentFiles(files []sentFile) {
	// A plain file counts as an artifact without an id, so files of one moment
	// have one order whatever is between them.
	artifact := func(f sentFile) artifactMetadata {
		if f.sent.Artifact == nil {
			return artifactMetadata{}
		}
		return *f.sent.Artifact
	}
	slices.SortStableFunc(files, func(a, b sentFile) int {
		x, y := artifact(a), artifact(b)
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(x.ID, y.ID), cmp.Compare(x.Version, y.Version), cmp.Compare(a.id, b.id))
	})
}

// boundSentFilesLocked removes sent files, the ones opened longest ago first,
// until they are within the bounds together, in bytes and in number, and the
// records of artifacts are too. keep, when set, is the one just stored: it
// stays. s.mu is held.
func (s *AttachmentStore) boundSentFilesLocked(keep string) error {
	maxBytes, maxFiles := sentFilesMaxBytes, sentFilesMaxCount
	if s.sentMax > 0 {
		maxBytes = s.sentMax
	}
	if s.sentMaxFiles > 0 {
		maxFiles = s.sentMaxFiles
	}
	var total int64
	for _, f := range s.sent {
		total += f.size
	}
	over := func() bool { return total > maxBytes || len(s.sent) > maxFiles }
	if over() {
		files := s.sentFilesLocked()
		sortSentFiles(files)
		for _, f := range files {
			if !over() {
				break
			}
			if f.id == keep {
				continue
			}
			if err := s.removeSentLocked(f.id); err != nil {
				return err
			}
			total -= f.size
		}
	}
	return s.boundArtifactsLocked(maxFiles)
}

// touchSent records that the sent file id was opened now.
func (s *AttachmentStore) touchSent(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.root, id)
	// Read again under the lock: the file may be gone by now.
	meta, err := readAttachmentMetadata(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	now := s.clock().UTC()
	if meta.Sent == nil || now.Sub(meta.Sent.LastAccess) < sentAccessStep {
		return nil
	}
	meta.Sent.LastAccess = now
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := writeAtomicFile(dir, filepath.Join(dir, ".metadata.json"), encoded, 0o600); err != nil {
		return err
	}
	s.sent[id] = sentFile{id, meta.Size, now, meta.Sent}
	if a := meta.Sent.Artifact; a != nil {
		if r, ok := s.artifacts[a.ID]; ok && now.After(r.LastAccess) {
			r.LastAccess = now
			return s.writeArtifactLocked(r)
		}
	}
	return nil
}
