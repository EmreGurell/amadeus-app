package approval

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"amadeus/internal/harness/tools"
)

// Entry is one persisted "always allow" decision.
//
// AgentID scopes the grant (OA-06, 2026-09-13 audit) - empty is the
// pre-OA-06 shape: a signature with no agent_id at all applies globally,
// exactly as every entry did before this field existed, and stays that way
// forever (no migration silently upgrades or narrows it - see Allows/Grant's
// own docs for why). Every entry Grant writes from here on always carries a
// real AgentID: "an always decision belongs to the agent it was made for" is
// the new default, not an opt-in.
//
// Deliberately NOT also scoped by workdir/project in this pass - that is a
// real UX tradeoff (does an agent moved to a new project re-approve
// everything?) worth its own decision, not a corner cut into this one
// silently. The schema and file format below still have room for it later
// (a new field, additive) without another breaking migration.
type Entry struct {
	AgentID   string    `json:"agent_id,omitempty"`
	Signature string    `json:"signature"`
	GrantedAt time.Time `json:"granted_at"`
	// Summary is the command or path that was in front of the user when they
	// granted it. Kept so the file stays reviewable months later: a bare
	// signature like "Bash:git push" does not remind anyone what they said
	// yes to.
	Summary string `json:"summary,omitempty"`
}

// entryKey composes Allowlist's internal lookup key. \x1f (unit separator)
// cannot appear in either an agent id or a signature (both are built from
// identifiers and colon-joined tool names - see Classify/RuntimeContext),
// so it cannot collide two distinct (agentID, signature) pairs onto the
// same key the way a plain "+" or ":" join might.
func entryKey(agentID, signature string) string {
	return agentID + "\x1f" + signature
}

// Allowlist holds the "always" decisions across sessions.
//
// Plain JSON on disk rather than a database table, and deliberately so: this
// is a file the user is expected to open, read and prune. An approval store
// nobody can inspect becomes an approval store nobody trusts.
type Allowlist struct {
	saveMu  sync.Mutex
	mu      sync.RWMutex
	path    string
	entries map[string]Entry
}

// LoadAllowlist reads path, treating a missing file as an empty list. A
// corrupt file is an error rather than a silent reset: quietly discarding
// permissions the user granted would make the gate ask again for everything,
// and quietly discarding them the other way would be worse.
func LoadAllowlist(path string) (*Allowlist, error) {
	a := &Allowlist{path: path, entries: make(map[string]Entry)}
	if path == "" {
		return a, nil
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approval: allowlist read: %w", err)
	}

	var list []Entry
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("approval: allowlist %s bozuk: %w", path, err)
	}
	for _, e := range list {
		if e.Signature != "" {
			a.entries[entryKey(e.AgentID, e.Signature)] = e
		}
	}
	return a, nil
}

// Allows reports whether signature has a standing permission for agentID -
// either a grant scoped to this exact agent, or a pre-OA-06 global entry
// (empty AgentID), which still applies to every agent, unchanged. agentID
// may be empty (an identity-less bridge session, e.g. the raw MCP endpoint
// without an agent_id query param) - such a session can only ever match a
// global entry, never another agent's scoped one.
//
// Tool names were renamed in H1.2 (bash -> Bash, write_file -> Write, ...).
// The file is never rewritten for that: an entry stored under the legacy
// spelling still matches the same call, because both spellings of the
// signature are looked up.
func (a *Allowlist) Allows(agentID, signature string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, variant := range signatureVariants(signature) {
		if _, ok := a.entries[entryKey(agentID, variant)]; ok {
			return true
		}
		if agentID != "" {
			if _, ok := a.entries[entryKey("", variant)]; ok {
				return true
			}
		}
	}
	return false
}

// signatureVariants is the canonical signature plus its legacy (pre-H1.2)
// spelling when the tool has one.
func signatureVariants(signature string) []string {
	canonical := tools.CanonicalSignature(signature)
	if legacy := tools.LegacySignature(canonical); legacy != "" {
		return []string{canonical, legacy}
	}
	return []string{canonical}
}

// Grant records a standing permission scoped to agentID and persists the
// list. Every grant made through this method from OA-06 on carries a real
// agentID - "" is reserved for entries already on disk before this field
// existed, never written fresh (an explicit empty agentID here would create
// a NEW global entry, defeating the point; callers needing that historical
// shape use LoadAllowlist's own migration path instead, which there isn't
// one of, on purpose - see Entry's doc).
func (a *Allowlist) Grant(agentID, signature, summary string) error {
	if signature == "" {
		return errors.New("approval: empty signature")
	}
	// New grants are always written under the current tool name, even when
	// the request came from a pending session saved before H1.2.
	signature = tools.CanonicalSignature(signature)
	a.mu.Lock()
	a.entries[entryKey(agentID, signature)] = Entry{AgentID: agentID, Signature: signature, GrantedAt: time.Now(), Summary: summary}
	a.mu.Unlock()
	return a.save()
}

// Revoke removes the standing permission scoped to agentID+signature - a
// global (pre-OA-06) entry is revoked by passing "" for agentID, the same
// way it reads back from List.
//
// Both spellings of the signature (current and pre-H1.2 legacy) are removed:
// revoking "Bash:go test" must not leave an older "bash:go test" entry
// silently granting the same call.
func (a *Allowlist) Revoke(agentID, signature string) error {
	a.mu.Lock()
	delete(a.entries, entryKey(agentID, signature))
	for _, variant := range signatureVariants(signature) {
		delete(a.entries, entryKey(agentID, variant))
	}
	a.mu.Unlock()
	return a.save()
}

// List returns every standing permission, sorted by signature (then
// AgentID, so multiple agents' grants for the same signature stay in a
// stable relative order) - the file and any listing stay stable and
// diffable.
func (a *Allowlist) List() []Entry {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]Entry, 0, len(a.entries))
	for _, e := range a.entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Signature != out[j].Signature {
			return out[i].Signature < out[j].Signature
		}
		return out[i].AgentID < out[j].AgentID
	})
	return out
}

// save writes the list atomically. A half-written allowlist after a crash
// could either lose permissions or, worse, leave a truncated JSON file that
// fails to load and blocks the next session entirely.
func (a *Allowlist) save() error {
	// Serialize snapshots and rename so an older save cannot overwrite newer grants.
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	if a.path == "" {
		return nil // in-memory only, used by tests and by --no-persist runs
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o755); err != nil {
		return fmt.Errorf("approval: allowlist mkdir: %w", err)
	}

	data, err := json.MarshalIndent(a.List(), "", "  ")
	if err != nil {
		return fmt.Errorf("approval: allowlist marshal: %w", err)
	}
	data = append(data, '\n')

	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("approval: allowlist write: %w", err)
	}
	if err := os.Rename(tmp, a.path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("approval: allowlist rename: %w", err)
	}
	return nil
}
