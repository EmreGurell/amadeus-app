// Package pending stores harness sessions that are parked on a human approval
// decision, so the decision can outlive the process that asked for it.
//
// This is the only implementation of Amadeus#20's fifth acceptance criterion
// ("killing and restarting the gateway must not lose a paused run"). An
// in-memory channel cannot provide that guarantee: the channel dies with the
// process, and with it the conversation the resumed run has to continue from.
// So the conversation goes to disk at the moment the loop blocks, and a
// decision arriving later - from a different process, hours after - finds
// everything it needs to rebuild the run in a single file.
//
// The file is deliberately plain JSON with plain field names: it is evidence
// about what an agent was about to do to the user's machine, and a user who
// wants to know why a session is stuck should be able to read it.
package pending

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// ErrNotFound is returned when no paused session matches.
var ErrNotFound = errors.New("pending: bekleyen oturum bulunamadı")

// Session is a paused run, complete enough to resume from nothing but this
// file.
//
// Messages is stored as raw JSON rather than as a typed conversation because
// the harness owns that type and imports this package; keeping it opaque here
// also makes the boundary honest - this package persists a conversation, it
// does not interpret one.
//
// The raw JSON fields (Messages, PendingCall.Input) come back semantically
// equal but not byte-identical: the file is written indented, so embedded raw
// JSON is re-indented with it. Nothing downstream reads those bytes as bytes -
// they are unmarshaled into structs - and a readable file was the point.
type Session struct {
	SessionID  string `json:"session_id"`
	ApprovalID string `json:"approval_id"`
	AgentID    string `json:"agent_id,omitempty"`
	AccountID  string `json:"account_id,omitempty"`
	Brand      string `json:"brand,omitempty"`
	Model      string `json:"model,omitempty"`
	// WorkDir is the root every file tool was confined to. It is restored with
	// the session because a run resumed against a different workdir would be
	// executing the approved call somewhere the user never approved.
	WorkDir string `json:"workdir,omitempty"`
	// Messages is the conversation so far, in harness.Message shape.
	Messages json.RawMessage `json:"messages,omitempty"`
	// PendingCall is the exact call the run stopped on.
	PendingCall tools.Call `json:"pending_tool_call"`
	// RemainingCalls are the calls the model asked for in the same turn, after
	// the one that stopped it.
	//
	// They have to travel with the pause. Providers require every tool_use in
	// an assistant message to come back with a matching tool_result (Anthropic
	// rejects the request outright otherwise), so a resumed run that answered
	// only the pending call would produce a conversation no provider accepts.
	RemainingCalls []tools.Call `json:"remaining_tool_calls,omitempty"`
	// Request is what the user is being asked, already classified - the
	// signatures, the risk and the summary the decision card renders. Stored
	// rather than recomputed so the listing is readable without a registry.
	Request   approval.Request `json:"request"`
	CreatedAt time.Time        `json:"created_at"`

	// claimPath is set only on the value returned by Claim. Keeping the exact
	// random path on the ownership token lets ReleaseClaim remove this claim,
	// and no other one, after the resumed run finishes.
	claimPath string
}

// Store is a directory of paused sessions, one file per session.
type Store struct {
	dir string
}

// NewStore opens (and creates) the directory sessions are kept in.
func NewStore(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("pending: dizin gerekli")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("pending: dizin oluşturulamadı: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Dir reports where sessions are stored.
func (s *Store) Dir() string { return s.dir }

// Save writes sess, replacing any earlier state for the same session.
//
// Written to a temporary file and renamed into place: a process killed
// mid-write is precisely the scenario this store exists for, and a half-written
// file would turn "resume the run" into "lose the run and report corruption".
func (s *Store) Save(sess Session) error {
	name, err := fileName(sess.SessionID)
	if err != nil {
		return err
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = time.Now()
	}

	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return fmt.Errorf("pending: oturum serileştirilemedi: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("pending: geçici dosya açılamadı: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeded

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("pending: yazılamadı: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("pending: izinler ayarlanamadı: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("pending: kapatılamadı: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(s.dir, name)); err != nil {
		return fmt.Errorf("pending: yerine taşınamadı: %w", err)
	}
	return nil
}

// Load reads one session by its id.
func (s *Store) Load(sessionID string) (Session, error) {
	name, err := fileName(sessionID)
	if err != nil {
		return Session{}, err
	}
	return readFile(filepath.Join(s.dir, name))
}

// ByApproval finds the session parked on approvalID.
//
// This is the lookup a decision arriving after a restart uses: the client only
// ever knew the approval id, and the in-memory broker that could have
// translated it died with the old process.
func (s *Store) ByApproval(approvalID string) (Session, error) {
	if strings.TrimSpace(approvalID) == "" {
		return Session{}, ErrNotFound
	}
	sessions, _ := s.List()
	for _, sess := range sessions {
		if sess.ApprovalID == approvalID {
			return sess, nil
		}
	}
	return Session{}, ErrNotFound
}

// Claim atomically takes ownership of a paused session.
//
// The rename stays in the store directory, so two processes racing for the
// same session cannot both win: once one rename succeeds, the source no
// longer exists. The claimed file remains until ReleaseClaim so an in-flight
// resume is not presented as a pending decision by List.
func (s *Store) Claim(sessionID string) (Session, error) {
	name, err := fileName(sessionID)
	if err != nil {
		return Session{}, err
	}

	claim, err := os.CreateTemp(s.dir, ".claimed-"+name+"-*")
	if err != nil {
		return Session{}, fmt.Errorf("pending: claim dosyası oluşturulamadı: %w", err)
	}
	claimPath := claim.Name()
	if err := claim.Close(); err != nil {
		os.Remove(claimPath)
		return Session{}, fmt.Errorf("pending: claim dosyası kapatılamadı: %w", err)
	}
	defer func() {
		if claimPath != "" {
			_ = os.Remove(claimPath)
		}
	}()

	if err := os.Rename(filepath.Join(s.dir, name), claimPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Session{}, ErrNotFound
		}
		return Session{}, fmt.Errorf("pending: oturum sahiplenilemedi: %w", err)
	}

	sess, err := readFile(claimPath)
	if err != nil {
		return Session{}, err
	}
	sess.claimPath = claimPath
	claimPath = ""
	return sess, nil
}

// ReleaseClaim removes the ownership file returned by Claim. It is
// idempotent so cleanup remains safe when error paths converge.
func (s *Store) ReleaseClaim(sess Session) error {
	if sess.claimPath == "" {
		return fmt.Errorf("pending: oturum sahiplenilmemiş")
	}
	if err := os.Remove(sess.claimPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("pending: claim silinemedi: %w", err)
	}
	return nil
}

// RestoreClaim puts a synchronously failed resume back into the pending list.
// The human decision has not been accepted in that case, so deleting the
// ownership file would turn a temporary roster/provider assembly error into
// permanent loss of the paused run.
func (s *Store) RestoreClaim(sess Session) error {
	if sess.claimPath == "" {
		return fmt.Errorf("pending: oturum sahiplenilmemiş")
	}
	name, err := fileName(sess.SessionID)
	if err != nil {
		return err
	}
	if err := os.Rename(sess.claimPath, filepath.Join(s.dir, name)); err != nil {
		return fmt.Errorf("pending: claim geri yüklenemedi: %w", err)
	}
	return nil
}

// Delete retires a session. A missing file is not an error - the decision has
// been applied either way, and two callers racing to clean up is normal.
func (s *Store) Delete(sessionID string) error {
	name, err := fileName(sessionID)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("pending: silinemedi: %w", err)
	}
	return nil
}

// List returns every paused session, oldest first.
//
// It returns both results and an error: an unreadable file names itself in the
// error while every healthy session is still returned. Failing the whole
// listing would hide good sessions behind one bad file, and skipping silently
// would make a paused run disappear without a word - which is the exact
// failure this store exists to prevent. Callers that want best-effort
// behaviour use the slice and log the error.
func (s *Store) List() ([]Session, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("pending: dizin okunamadı: %w", err)
	}

	var (
		out    []Session
		broken []string
	)
	for _, e := range entries {
		if !isSessionEntry(e) {
			continue
		}
		sess, err := readFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			broken = append(broken, e.Name())
			continue
		}
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })

	if len(broken) > 0 {
		return out, fmt.Errorf("pending: okunamayan dosyalar: %s", strings.Join(broken, ", "))
	}
	return out, nil
}

// Conversations returns the saved conversation (Session.Messages) of every
// paused session, claimed ones included: a claimed session is a resume in
// flight that will read the same conversation. For callers that must keep
// what those conversations refer to (the media store's sweep); any file that
// cannot be read is an error, never skipped, so such a caller can stay on
// the safe side.
//
// A file that vanishes between ReadDir and the read (claimed, restored,
// released or retired meanwhile) may have moved to a name the listing has
// not seen, so the whole directory is scanned again; after
// conversationsAttempts scans without one consistent view it is an error.
func (s *Store) Conversations() ([]json.RawMessage, error) {
	for attempt := 0; attempt < conversationsAttempts; attempt++ {
		out, moved, err := s.conversationsOnce()
		if err != nil || !moved {
			return out, err
		}
	}
	return nil, fmt.Errorf("pending: dizin %d denemede tutarlı okunamadı", conversationsAttempts)
}

// conversationsAttempts bounds the rescans of Conversations.
const conversationsAttempts = 5

// conversationsListedHook, when set by a test, runs after each ReadDir of
// Conversations and before any listed file is read.
var conversationsListedHook func()

// conversationsOnce is one scan of Conversations; moved reports that a
// listed file was gone by the time it was read, so the scan is incomplete.
func (s *Store) conversationsOnce() (out []json.RawMessage, moved bool, err error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("pending: dizin okunamadı: %w", err)
	}
	if conversationsListedHook != nil {
		conversationsListedHook()
	}
	for _, e := range entries {
		claimed := !e.IsDir() && strings.HasPrefix(e.Name(), ".claimed-")
		if !isSessionEntry(e) && !claimed {
			continue
		}
		sess, err := readFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, true, nil
			}
			if claimed {
				// Claim creates its file empty and renames the session
				// over it; an empty one is a claim still being taken. Its
				// session is still under its own name (listed after the
				// ".claimed-" entries), or the read of it finds it moved.
				info, serr := os.Stat(filepath.Join(s.dir, e.Name()))
				if serr == nil && info.Size() == 0 {
					continue
				}
				if errors.Is(serr, os.ErrNotExist) {
					return nil, true, nil
				}
			}
			return nil, false, err
		}
		if len(sess.Messages) > 0 {
			out = append(out, sess.Messages)
		}
	}
	return out, false, nil
}

func isSessionEntry(e os.DirEntry) bool {
	return !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".json")
}

func readFile(path string) (Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Session{}, ErrNotFound
		}
		return Session{}, fmt.Errorf("pending: okunamadı: %w", err)
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return Session{}, fmt.Errorf("pending: %s çözümlenemedi: %w", filepath.Base(path), err)
	}
	return sess, nil
}

// fileName turns a session id into the file that holds it, rejecting anything
// that is not a plain name.
//
// Session ids arrive from clients, and this is the one place they touch the
// filesystem: an id of "../../.ssh/authorized_keys" would otherwise let a
// caller choose which file the gateway overwrites. Whitelisting the characters
// is the check, not escaping them.
func fileName(sessionID string) (string, error) {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return "", fmt.Errorf("pending: oturum kimliği gerekli")
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == '~':
		default:
			return "", fmt.Errorf("pending: geçersiz oturum kimliği %q", sessionID)
		}
	}
	// "." and ".." pass the character check but are not names.
	if strings.Trim(id, ".") == "" {
		return "", fmt.Errorf("pending: geçersiz oturum kimliği %q", sessionID)
	}
	return id + ".json", nil
}
