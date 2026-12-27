package httpapi

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"amadeus/internal/harness/tools"
)

// Artifacts (H7.3d-1) in the attachment store: each version of one is a sent
// file (attachments_sent.go) whose metadata also names the artifact and the
// version, and each artifact has a record of its own beside them
// (artifactRecord, in artifactRecordsDir): whose it is and the last version
// number given. The record is what numbers are taken from (fix round 1,
// finding 2): a version's file may go at any time - released, over the sent
// files' bounds - and its number must not be given to another page then, the
// chat's journal still naming the first. An artifact whose files are all gone
// lives on in its record and takes its next version.
//
// The file is written first and the record after it, each in one step (a
// temporary file renamed), so a gateway that stops in between leaves a record
// that is behind its file: opening the store makes every record at least what
// the files say (reconcileArtifactsLocked), and makes a missing one from them.
// A record goes as a file does, sentFileRetention after any version was last
// made or opened; records of artifacts without files are bounded in number.
//
// The records are read once, when the store opens; only the store writes them.

const artifactRecordsDir = ".artifacts"

// artifactMetadata names the artifact a sent file is a version of.
type artifactMetadata struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// artifactRecord is what is kept of an artifact: the chat it belongs to, the
// last version number given and when one of its versions was last made or
// opened.
type artifactRecord struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id,omitempty"`
	SessionID      string    `json:"session_id,omitempty"`
	Version        int       `json:"version"`
	LastAccess     time.Time `json:"last_access"`
}

var artifactIDPattern = regexp.MustCompile(`^art_[0-9a-f]{16}$`)

func newArtifactID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate artifact id: %w", err)
	}
	return "art_" + hex.EncodeToString(b[:]), nil
}

// inChat says whether the artifact is the chat's: by the conversation where
// both sides name one, else by the gateway session. A chat's first turn may
// have no conversation id yet, and a chat that moved to another account goes on
// in another session.
func (r artifactRecord) inChat(conversationID, sessionID string) bool {
	if r.ConversationID != "" && conversationID != "" {
		return r.ConversationID == conversationID
	}
	return r.SessionID != "" && r.SessionID == sessionID
}

func (s *AttachmentStore) artifactRecordPath(id string) string {
	return filepath.Join(s.root, artifactRecordsDir, id+".json")
}

// writeArtifactLocked keeps r, on disk first. s.mu is held.
func (s *AttachmentStore) writeArtifactLocked(r artifactRecord) error {
	encoded, err := json.Marshal(r)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.root, artifactRecordsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create artifact records: %w", err)
	}
	if err := writeAtomicFile(dir, s.artifactRecordPath(r.ID), encoded, 0o600); err != nil {
		return fmt.Errorf("store artifact record: %w", err)
	}
	s.artifacts[r.ID] = r
	return nil
}

func (s *AttachmentStore) removeArtifactLocked(id string) error {
	if err := os.Remove(s.artifactRecordPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove artifact record: %w", err)
	}
	delete(s.artifacts, id)
	return nil
}

// loadArtifacts reads the records as the store opens. One that cannot be read
// no longer says which numbers were given: its artifact is kept at the last
// one there may be, so it gets no new version (an update is told to publish a
// new artifact).
func (s *AttachmentStore) loadArtifacts() error {
	s.artifacts = make(map[string]artifactRecord)
	dir := filepath.Join(s.root, artifactRecordsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			// Left by a gateway that stopped while it wrote a record.
			_ = os.Remove(filepath.Join(dir, entry.Name()))
			continue
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !artifactIDPattern.MatchString(id) {
			continue
		}
		var r artifactRecord
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil || json.Unmarshal(data, &r) != nil || r.ID != id || r.Version < 1 {
			r = artifactRecord{ID: id, Version: tools.ArtifactVersionsMax}
		}
		s.artifacts[id] = r
	}
	return nil
}

// reconcileArtifactsLocked brings the records up to what the sent files say
// (never down): a missing one is made, one behind is moved on. s.mu is held.
func (s *AttachmentStore) reconcileArtifactsLocked() error {
	newest, opened := map[string]*sentFileMetadata{}, map[string]time.Time{}
	for _, f := range s.sent {
		a := f.sent.Artifact
		if a == nil || !artifactIDPattern.MatchString(a.ID) {
			continue
		}
		if newest[a.ID] == nil || newest[a.ID].Artifact.Version < a.Version {
			newest[a.ID] = f.sent
		}
		if f.sent.LastAccess.After(opened[a.ID]) {
			opened[a.ID] = f.sent.LastAccess
		}
	}
	for id, sent := range newest {
		r := s.artifacts[id]
		was := r
		r.ID = id
		if r.Version < sent.Artifact.Version || (r.ConversationID == "" && r.SessionID == "") {
			r.Version = max(r.Version, sent.Artifact.Version)
			r.ConversationID, r.SessionID = sent.ConversationID, sent.SessionID
		}
		if opened[id].After(r.LastAccess) {
			r.LastAccess = opened[id]
		}
		if r == was {
			continue
		}
		if err := s.writeArtifactLocked(r); err != nil {
			return err
		}
	}
	return nil
}

// expireArtifactsLocked removes the records of artifacts no version of which
// was made or opened for sentFileRetention. s.mu is held.
func (s *AttachmentStore) expireArtifactsLocked(now time.Time) error {
	for id, r := range s.artifacts {
		if now.Sub(r.LastAccess) >= sentFileRetention {
			if err := s.removeArtifactLocked(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// boundArtifactsLocked removes records of artifacts that have no file left,
// the ones used longest ago first, until there are at most bound records. The
// files are held to the same number, so there are always enough of those. An
// id that goes is never made again, and so neither are its numbers. s.mu is
// held.
func (s *AttachmentStore) boundArtifactsLocked(bound int) error {
	if len(s.artifacts) <= bound {
		return nil
	}
	gone := maps.Clone(s.artifacts)
	for _, f := range s.sent {
		if a := f.sent.Artifact; a != nil {
			delete(gone, a.ID)
		}
	}
	order := slices.SortedFunc(maps.Values(gone), func(a, b artifactRecord) int {
		return cmp.Or(a.LastAccess.Compare(b.LastAccess), cmp.Compare(a.ID, b.ID))
	})
	for _, r := range order {
		if len(s.artifacts) <= bound {
			break
		}
		if err := s.removeArtifactLocked(r.ID); err != nil {
			return err
		}
	}
	return nil
}

// nextArtifactVersionLocked is the version a new one of artifactID ("" for a
// new artifact) would get in the chat, or why there can be none. s.mu is held.
func (s *AttachmentStore) nextArtifactVersionLocked(artifactID, conversationID, sessionID string) (int, error) {
	if artifactID == "" {
		count := 0
		for _, r := range s.artifacts {
			if r.inChat(conversationID, sessionID) {
				count++
			}
		}
		if count >= tools.ArtifactChatMax {
			return 0, tools.ErrArtifactChatFull
		}
		return 1, nil
	}
	r, ok := s.artifacts[artifactID]
	switch {
	case !ok || !r.inChat(conversationID, sessionID):
		return 0, tools.ErrArtifactUnknown
	case r.Version >= tools.ArtifactVersionsMax:
		return 0, tools.ErrArtifactVersions
	}
	return r.Version + 1, nil
}

// CheckArtifact says why ImportArtifact would refuse now.
func (s *AttachmentStore) CheckArtifact(artifactID, conversationID, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.nextArtifactVersionLocked(artifactID, conversationID, sessionID)
	return err
}

// ImportArtifact stores body as the next version of artifactID, an artifact of
// this chat, or as the first of a new one when it is "" (ImportFile otherwise).
// The number is taken under the lock the file is stored under.
func (s *AttachmentStore) ImportArtifact(artifactID, title string, body io.Reader, conversationID, sessionID string) (Attachment, error) {
	if !s.acquireUploadSlot() {
		return Attachment{}, errAttachmentUploadLimit
	}
	defer s.releaseUploadSlot()
	sent := &sentFileMetadata{ConversationID: conversationID, SessionID: sessionID, LastAccess: s.clock().UTC(), Artifact: &artifactMetadata{ID: artifactID}}
	return s.storeAttached(func(string) string { return tools.ArtifactFileName(title) }, "", body, image.Config{}, sent)
}

// WithdrawArtifact takes back a version that was stored and never published:
// nobody saw its number, so the next one gets it, unless a later one was given
// meanwhile. The record goes back first: a gateway that stops in between has
// the file say the number was given.
func (s *AttachmentStore) WithdrawArtifact(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.sent[id]
	if !ok || f.sent.Artifact == nil {
		return nil
	}
	if err := s.takeBackArtifactLocked(f.sent.Artifact); err != nil {
		return err
	}
	return s.removeSentLocked(id)
}

// numberArtifactLocked gives a version about to be stored its number, and the
// first one of an artifact its id. s.mu is held.
func (s *AttachmentStore) numberArtifactLocked(sent *sentFileMetadata) error {
	a := sent.Artifact
	version, err := s.nextArtifactVersionLocked(a.ID, sent.ConversationID, sent.SessionID)
	if err != nil {
		return err
	}
	if a.ID == "" {
		if a.ID, err = newArtifactID(); err != nil {
			return err
		}
	}
	a.Version = version
	return nil
}

// recordArtifactLocked keeps the number of a version just stored; the artifact
// follows its chat to the session and the conversation the version names. s.mu
// is held.
func (s *AttachmentStore) recordArtifactLocked(sent *sentFileMetadata) error {
	r := s.artifacts[sent.Artifact.ID]
	return s.writeArtifactLocked(artifactRecord{ID: sent.Artifact.ID, Version: sent.Artifact.Version, LastAccess: sent.LastAccess,
		ConversationID: cmp.Or(sent.ConversationID, r.ConversationID), SessionID: cmp.Or(sent.SessionID, r.SessionID)})
}

// takeBackArtifactLocked undoes recordArtifactLocked for a, when no later
// version was given since. s.mu is held.
func (s *AttachmentStore) takeBackArtifactLocked(a *artifactMetadata) error {
	r, ok := s.artifacts[a.ID]
	if !ok || r.Version != a.Version {
		return nil
	}
	if r.Version == 1 {
		return s.removeArtifactLocked(a.ID)
	}
	r.Version--
	return s.writeArtifactLocked(r)
}
