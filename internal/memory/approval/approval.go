// Package approval is the pending-write queue behind Amadeus's onay/makbuz
// (approval/receipt) mechanism: nothing distilled from gateway activity gets
// written to the vault until a human approves it here (brainstorm decision
// 9). V1 has no adaptive routinization - every proposal waits for a
// decision. Every state change is appended to a JSONL audit log, following
// the same append-only pattern as internal/receipt.
package approval

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Kind is what a proposal would write, and where.
type Kind string

const (
	KindVaultWrite Kind = "vault_write"
	// KindVaultTaskComplete (Amadeus#10) proposes flipping one existing
	// checkbox line in a vault note from "- [ ]" to "- [x]" - unlike
	// KindVaultWrite (which creates a whole new note), ProposedContent here
	// is a small JSON payload {"path","original_line","completed_line"}
	// describing the exact edit, not the content itself. See
	// internal/httpapi's handleMemoryDecide for the approve-time logic.
	KindVaultTaskComplete Kind = "vault_task_complete"
)

// Status is a proposal's place in its (one-way) lifecycle: pending -> approved | rejected.
type Status string

const (
	StatusPending  Status = "pending"
	StatusApproved Status = "approved"
	StatusRejected Status = "rejected"
)

// ErrNotFound is returned by Decide for an unknown proposal ID.
var ErrNotFound = errors.New("approval: proposal not found")

// ErrNotPending is returned by Decide when the proposal already has a decision.
var ErrNotPending = errors.New("approval: proposal is not pending")

// Proposal is one candidate write awaiting a human decision.
type Proposal struct {
	ID              string     `json:"id"`
	Kind            Kind       `json:"kind"`
	ProposedContent string     `json:"proposed_content"`
	Status          Status     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	DecidedAt       *time.Time `json:"decided_at,omitempty"`
}

// Queue holds proposals in memory (rebuilt from the log on Load) and appends
// every state change to logPath.
type Queue struct {
	mu        sync.Mutex
	proposals map[string]*Proposal
	logPath   string
}

// NewQueue returns an empty Queue backed by logPath.
func NewQueue(logPath string) *Queue {
	return &Queue{proposals: make(map[string]*Proposal), logPath: logPath}
}

// Load rebuilds in-memory state from logPath's JSONL history (each line is a
// Proposal snapshot at the time of that event - the last line per ID wins).
func (q *Queue) Load() error {
	data, err := os.ReadFile(q.logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("approval: read log: %w", err)
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	for _, line := range splitLines(data) {
		if len(line) == 0 {
			continue
		}
		var p Proposal
		if err := json.Unmarshal(line, &p); err != nil {
			return fmt.Errorf("approval: parse log line: %w", err)
		}
		pCopy := p
		q.proposals[p.ID] = &pCopy
	}
	return nil
}

// Propose adds a new pending proposal and returns its ID.
func (q *Queue) Propose(kind Kind, content string) (string, error) {
	id, err := newID()
	if err != nil {
		return "", fmt.Errorf("approval: generate id: %w", err)
	}
	p := &Proposal{ID: id, Kind: kind, ProposedContent: content, Status: StatusPending, CreatedAt: time.Now()}

	q.mu.Lock()
	q.proposals[id] = p
	snapshot := *p
	q.mu.Unlock()

	if err := q.appendLog(snapshot); err != nil {
		return "", err
	}
	return id, nil
}

// Get returns one proposal by ID without deciding it - callers that need to
// act on a proposal's content before committing to a decision (e.g. writing
// to the vault) should Get first and only call Decide once that side effect
// succeeds, so a failed write leaves the proposal retryable as StatusPending
// instead of stranding it as "approved but never written."
func (q *Queue) Get(id string) (*Proposal, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	p, ok := q.proposals[id]
	if !ok {
		return nil, ErrNotFound
	}
	snapshot := *p
	return &snapshot, nil
}

// Pending returns all pending proposals, oldest first.
func (q *Queue) Pending() []Proposal {
	q.mu.Lock()
	defer q.mu.Unlock()

	var out []Proposal
	for _, p := range q.proposals {
		if p.Status == StatusPending {
			out = append(out, *p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// Decide transitions a pending proposal to approved or rejected.
func (q *Queue) Decide(id string, approve bool) (*Proposal, error) {
	q.mu.Lock()
	p, ok := q.proposals[id]
	if !ok {
		q.mu.Unlock()
		return nil, ErrNotFound
	}
	if p.Status != StatusPending {
		q.mu.Unlock()
		return nil, ErrNotPending
	}

	now := time.Now()
	if approve {
		p.Status = StatusApproved
	} else {
		p.Status = StatusRejected
	}
	p.DecidedAt = &now
	snapshot := *p
	q.mu.Unlock()

	if err := q.appendLog(snapshot); err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (q *Queue) appendLog(p Proposal) error {
	if err := os.MkdirAll(filepath.Dir(q.logPath), 0o755); err != nil {
		return fmt.Errorf("approval: mkdir: %w", err)
	}
	f, err := os.OpenFile(q.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("approval: open log: %w", err)
	}
	defer f.Close()

	line, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("approval: marshal: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("approval: write log: %w", err)
	}
	return nil
}

func newID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func splitLines(data []byte) [][]byte {
	var lines [][]byte
	start := 0
	for i, b := range data {
		if b == '\n' {
			lines = append(lines, data[start:i])
			start = i + 1
		}
	}
	if start < len(data) {
		lines = append(lines, data[start:])
	}
	return lines
}
