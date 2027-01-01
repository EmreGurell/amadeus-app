package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Layer is one of the memory's three layers (H4.1).
type Layer string

const (
	// LayerShared is what every non-isolated agent sees: the store root's
	// MEMORY.md and USER.md.
	LayerShared Layer = "shared"
	// LayerProject belongs to one chat project (chat_project_id).
	LayerProject Layer = "project"
	// LayerAgent belongs to one agent id.
	LayerAgent Layer = "agent"
)

// ErrInvalidScope is returned for a Scope whose layer or key cannot name a
// directory of the store: an unknown layer, an agent key that is empty or a
// brand chat's, a project key that is not a positive decimal id.
var ErrInvalidScope = errors.New("memory: invalid scope")

// Scope names one layer's files: the layer and, for the agent and project
// layers, whose. Build it with Shared, AgentScope or ProjectScope; a Scope
// built by hand is checked again on every read and write.
type Scope struct {
	Layer Layer
	// Key is the agent id (LayerAgent) or the decimal chat project id
	// (LayerProject); empty for LayerShared.
	Key string
}

// Shared is the shared layer's scope.
func Shared() Scope { return Scope{Layer: LayerShared} }

// AgentScope is agentID's layer. Not available (false) for an empty id or a
// brand chat's ("brand:claude", ...): a chat without an agent has no agent
// layer, it sees only the shared and project layers.
func AgentScope(agentID string) (Scope, bool) {
	if agentID == "" || strings.HasPrefix(agentID, "brand:") {
		return Scope{}, false
	}
	return Scope{Layer: LayerAgent, Key: agentID}, true
}

// ProjectScope is chat project id's layer; not available for id <= 0.
func ProjectScope(id int) (Scope, bool) {
	if id <= 0 {
		return Scope{}, false
	}
	return Scope{Layer: LayerProject, Key: strconv.Itoa(id)}, true
}

// Files lists the layer's pinned files in block order (FileArchive is not
// one). Only the shared layer has
// USER.md: the user profile is one per user, not per agent or project.
func (sc Scope) Files() []File {
	if sc.Layer == LayerShared {
		return []File{FileUser, FileMemory}
	}
	return []File{FileMemory}
}

// KeyFor is the digest key of f in this scope's layer ("shared/MEMORY").
// The key names the layer, not whose it is: a session sees one agent and one
// project, so the layer alone is unambiguous within it.
func (sc Scope) KeyFor(f File) string { return string(sc.Layer) + "/" + string(f) }

// LayerBudget returns the character budget of f in layer.
func LayerBudget(layer Layer, f File) (int, error) {
	switch {
	case f == FileArchive:
		return BudgetArchive, nil
	case f == FileMemory && layer == LayerShared:
		return BudgetMemory, nil
	case f == FileUser && layer == LayerShared:
		return BudgetUser, nil
	case f == FileMemory && layer == LayerAgent:
		return BudgetAgentMemory, nil
	case f == FileMemory && layer == LayerProject:
		return BudgetProjectMemory, nil
	case f == FileMemory || f == FileUser:
		return 0, fmt.Errorf("%w: %q yalnız ortak katmanda", ErrUnknownFile, f)
	default:
		return 0, fmt.Errorf("%w: %q", ErrUnknownFile, f)
	}
}

// plainName is the agent ids kept as they are as a directory name: short,
// lower case, starting with a letter or digit. Upper case is left out so two
// ids differing only in case can never meet on a case-insensitive file
// system, and the dot so no plain name can look like a digest name.
var plainName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// SafeName is the directory name of an agent id. Agent ids have no character
// rule in the code (agents.go checks only reserved names and duplicates), so
// an id never reaches the path as it is unless it is a plainName; any other id
// becomes "h." and 32 hex characters of its SHA-256. The dot keeps the two
// forms apart (no plain name has one), lower-case hex keeps digest names
// apart on a case-insensitive file system, and no name is empty, ".", ".."
// or contains a separator or NUL.
func SafeName(agentID string) string {
	if plainName.MatchString(agentID) {
		return agentID
	}
	sum := sha256.Sum256([]byte(agentID))
	return "h." + hex.EncodeToString(sum[:16])
}

// scopeDir is the directory of sc's files, or ErrInvalidScope.
func (s *Store) scopeDir(sc Scope) (string, error) {
	switch sc.Layer {
	case LayerShared:
		if sc.Key != "" {
			return "", fmt.Errorf("%w: ortak katmanın anahtarı olmaz", ErrInvalidScope)
		}
		return s.dir, nil
	case LayerAgent:
		if _, ok := AgentScope(sc.Key); !ok {
			return "", fmt.Errorf("%w: ajan katmanı yok", ErrInvalidScope)
		}
		return filepath.Join(s.dir, "agents", SafeName(sc.Key)), nil
	case LayerProject:
		id, err := strconv.Atoi(sc.Key)
		if err != nil || id <= 0 || strconv.Itoa(id) != sc.Key {
			return "", fmt.Errorf("%w: proje kimliği %q", ErrInvalidScope, sc.Key)
		}
		return filepath.Join(s.dir, "projects", sc.Key), nil
	default:
		return "", fmt.Errorf("%w: katman %q", ErrInvalidScope, sc.Layer)
	}
}

func (s *Store) scopePath(sc Scope, f File) (string, error) {
	dir, err := s.scopeDir(sc)
	if err != nil {
		return "", err
	}
	if _, err := LayerBudget(sc.Layer, f); err != nil {
		return "", err
	}
	return filepath.Join(dir, string(f)+".md"), nil
}

// ErrSymlink is returned when a component of an agent or project layer's
// path below the store root - agents, <safe name>, projects, <id> or the
// layer's MEMORY.md itself - is a symlink. Reading through one would put a
// file from outside the store into a session's prompt; writing through one
// would put a file outside the store.
var ErrSymlink = errors.New("memory: symlink in a layer path")

// checkLayerPath refuses path (a file of sc) when a component of it below the
// store root is a symlink (ErrSymlink). The root itself and what is above it
// are the user's set-up and not checked. The shared layer is not checked
// either: its files keep the behaviour they had before the layers.
//
// The threat is a lasting symlink left by mistake or by a tool, not a race:
// a link created between this Lstat and the read or write that follows is
// not caught, and no attempt is made to (that would take openat-style
// descriptors throughout).
func (s *Store) checkLayerPath(sc Scope, path string) error {
	if sc.Layer == LayerShared {
		return nil
	}
	rel, err := filepath.Rel(s.dir, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("%w: %s katmanı depo kökünün altında değil", ErrInvalidScope, sc.Layer)
	}
	p := s.dir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		p = filepath.Join(p, part)
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil // nothing below a missing component exists either
		}
		if err != nil {
			return fmt.Errorf("memory: lstat %s %s: %w", sc.Layer, part, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s katmanında %q", ErrSymlink, sc.Layer, part)
		}
	}
	return nil
}

// ReadScope returns f's content in sc; a file never written reads as empty.
func (s *Store) ReadScope(sc Scope, f File) (string, error) {
	path, err := s.scopePath(sc, f)
	if err != nil {
		return "", err
	}
	if err := s.checkLayerPath(sc, path); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: read %s %s: %w", sc.Layer, f, err)
	}
	return string(data), nil
}

// WriteScope replaces f's content in sc: Apply with ActionWrite (the lock,
// the masking, the budget). Over budget is an error and the file is left
// untouched (Write's rule). The layer's directory is created on the first
// write, private to the user.
func (s *Store) WriteScope(sc Scope, f File, content string) error {
	_, err := s.Apply(sc, f, Edit{Action: ActionWrite, Content: content})
	return err
}

// UsageScope reports how much of f's budget is in use in sc.
func (s *Store) UsageScope(sc Scope, f File) (used, budget int, err error) {
	if _, err := s.scopeDir(sc); err != nil {
		return 0, 0, err
	}
	budget, err = LayerBudget(sc.Layer, f)
	if err != nil {
		return 0, 0, err
	}
	content, err := s.ReadScope(sc, f)
	if err != nil {
		return 0, budget, err
	}
	return utf8.RuneCountInString(content), budget, nil
}

// View is what one session sees of the memory: the layers its block and its
// updates are made of.
type View struct {
	// AgentID is the session's agent; empty or "brand:*" has no agent layer.
	AgentID string
	// ProjectID is the chat project; <= 0 has no project layer.
	ProjectID int
	// Isolated drops the shared layer (MEMORY.md and USER.md) from the view:
	// the agent's memory.isolated (H4.1c, set by internal/harness/engine).
	Isolated bool
	// ReadOnly leaves every layer readable and none writable: the agent's
	// memory.write_policy none (H4.1c). It does not change which layers the
	// view has, so it is not part of ID and turning it on or off never
	// re-pins a session's block.
	ReadOnly bool
}

// ID is a stable identity of the view's layers ("shared,project:5,agent:a"),
// the value a pin records so a session notices its view changed (moved to
// another project, another agent, isolated). Two views with the same layers
// have the same ID; the agent part is the SafeName, never a raw id. Never
// empty ("none" when the view has no layer): an empty ID is a pin saved
// without one.
func (v View) ID() string {
	var parts []string
	for _, sc := range v.Scopes() {
		parts = append(parts, sc.idPart())
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ",")
}

// idPart is sc's part of a View.ID.
func (sc Scope) idPart() string {
	switch sc.Layer {
	case LayerShared:
		return string(LayerShared)
	case LayerAgent:
		return string(LayerAgent) + ":" + SafeName(sc.Key)
	default:
		return string(sc.Layer) + ":" + sc.Key
	}
}

// Scopes lists the view's layers in block order: shared, project, agent.
// The least changing layer comes first.
func (v View) Scopes() []Scope {
	var out []Scope
	if !v.Isolated {
		out = append(out, Shared())
	}
	if sc, ok := ProjectScope(v.ProjectID); ok {
		out = append(out, sc)
	}
	if sc, ok := AgentScope(v.AgentID); ok {
		out = append(out, sc)
	}
	return out
}
