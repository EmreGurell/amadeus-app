package approval

import (
	"errors"
	"path/filepath"
	"testing"
)

func testLogPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "approvals.jsonl")
}

func TestProposeAddsPendingProposal(t *testing.T) {
	q := NewQueue(testLogPath(t))

	id, err := q.Propose(KindVaultWrite, "yeni bir not önerisi")
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if id == "" {
		t.Fatal("Propose returned empty id")
	}

	pending := q.Pending()
	if len(pending) != 1 || pending[0].ID != id || pending[0].Status != StatusPending {
		t.Fatalf("Pending() = %+v", pending)
	}
}

func TestGetReturnsProposalWithoutDeciding(t *testing.T) {
	q := NewQueue(testLogPath(t))
	id, _ := q.Propose(KindVaultWrite, "content")

	p, err := q.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if p.Status != StatusPending {
		t.Fatalf("Status = %v, want pending (Get must not decide)", p.Status)
	}
	if len(q.Pending()) != 1 {
		t.Fatalf("Pending() after Get = %+v, want still 1 (unchanged)", q.Pending())
	}
}

func TestGetUnknownIDReturnsErrNotFound(t *testing.T) {
	q := NewQueue(testLogPath(t))
	if _, err := q.Get("does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestDecideApprove(t *testing.T) {
	q := NewQueue(testLogPath(t))
	id, _ := q.Propose(KindVaultWrite, "content")

	p, err := q.Decide(id, true)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if p.Status != StatusApproved || p.DecidedAt == nil {
		t.Fatalf("decided proposal = %+v", p)
	}
	if len(q.Pending()) != 0 {
		t.Fatalf("Pending() should be empty after decision, got %+v", q.Pending())
	}
}

func TestDecideReject(t *testing.T) {
	q := NewQueue(testLogPath(t))
	id, _ := q.Propose(KindVaultWrite, "content")

	p, err := q.Decide(id, false)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if p.Status != StatusRejected {
		t.Fatalf("Status = %v, want rejected", p.Status)
	}
}

func TestDecideUnknownIDReturnsErrNotFound(t *testing.T) {
	q := NewQueue(testLogPath(t))
	if _, err := q.Decide("does-not-exist", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestDecideTwiceReturnsErrNotPending(t *testing.T) {
	q := NewQueue(testLogPath(t))
	id, _ := q.Propose(KindVaultWrite, "content")
	if _, err := q.Decide(id, true); err != nil {
		t.Fatalf("first Decide: %v", err)
	}
	if _, err := q.Decide(id, true); !errors.Is(err, ErrNotPending) {
		t.Fatalf("second Decide err = %v, want ErrNotPending", err)
	}
}

func TestLoadRebuildsStateFromLog(t *testing.T) {
	logPath := testLogPath(t)
	q1 := NewQueue(logPath)
	pendingID, _ := q1.Propose(KindVaultWrite, "stays pending")
	decidedID, _ := q1.Propose(KindVaultWrite, "gets approved")
	if _, err := q1.Decide(decidedID, true); err != nil {
		t.Fatalf("Decide: %v", err)
	}

	q2 := NewQueue(logPath)
	if err := q2.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}

	pending := q2.Pending()
	if len(pending) != 1 || pending[0].ID != pendingID {
		t.Fatalf("Pending() after Load = %+v, want only %s", pending, pendingID)
	}

	if _, err := q2.Decide(decidedID, false); !errors.Is(err, ErrNotPending) {
		t.Fatalf("re-deciding an already-approved proposal loaded from log: err = %v, want ErrNotPending", err)
	}
}
