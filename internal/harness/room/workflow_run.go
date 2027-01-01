package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Background runs of the Workflow tool (H7.4d). A row is made when a run
// starts and holds its answer once it ended; an ended row nobody has read wakes
// its chat the way a sub-agent's result does (UncollectedResults lists both).

const (
	// WorkflowRunning is the only status that can still change; the others are
	// ResultOK, ResultFailed and ResultInterrupted (stopped: it wakes nobody).
	WorkflowRunning = "running"
	// workflowRunRoom stands for a room id in the key of a run's wake.
	workflowRunRoom = "workflow-run"
	// workflowRunKeep is how long an ended run's answer is kept.
	workflowRunKeep = 7 * 24 * time.Hour
)

const workflowRunTable = `CREATE TABLE IF NOT EXISTS workflow_runs (
	run_id     TEXT PRIMARY KEY,
	chat_id    TEXT NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL,
	output     TEXT NOT NULL DEFAULT '',
	collected  INTEGER NOT NULL DEFAULT 0,
	wake_tries INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
)`

// WorkflowRun is one background run.
type WorkflowRun struct {
	ID, ChatID, Title, Status, Output string
	Collected                         bool
	CreatedAt, UpdatedAt              time.Time
}

const workflowRunColumns = `run_id, chat_id, title, status, output, collected, wake_tries, created_at, updated_at`

func scanWorkflowRun(row rowScanner) (run WorkflowRun, tries int, err error) {
	var createdAt, updatedAt string
	var collected int
	if err := row.Scan(&run.ID, &run.ChatID, &run.Title, &run.Status, &run.Output, &collected, &tries, &createdAt, &updatedAt); err != nil {
		return WorkflowRun{}, 0, err
	}
	run.Collected = collected != 0
	run.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	run.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
	return run, tries, nil
}

// StartWorkflowRun records a run of the chat and drops answers nobody needs any more.
func (s *Store) StartWorkflowRun(ctx context.Context, id, chatID, title string) error {
	if s.db == nil {
		return ErrClosed
	}
	now := time.Now()
	rows, err := s.db.QueryContext(ctx, `SELECT `+workflowRunColumns+` FROM workflow_runs WHERE status <> ?`, WorkflowRunning)
	if err != nil {
		return fmt.Errorf("room: workflow runs: %w", err)
	}
	var old []string
	for rows.Next() {
		if run, _, err := scanWorkflowRun(rows); err == nil && now.Sub(run.UpdatedAt) > workflowRunKeep {
			old = append(old, run.ID)
		}
	}
	rows.Close()
	for _, id := range old {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM workflow_runs WHERE run_id = ?`, id); err != nil {
			return fmt.Errorf("room: drop workflow run: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO workflow_runs (`+workflowRunColumns+`) VALUES (?, ?, ?, ?, '', 0, 0, ?, ?)`,
		id, chatID, title, WorkflowRunning, now.Format(timeFormat), now.Format(timeFormat)); err != nil {
		return fmt.Errorf("room: start workflow run: %w", err)
	}
	return nil
}

// FinishWorkflowRun ends a running run; one that already ended is left as it is.
func (s *Store) FinishWorkflowRun(ctx context.Context, id, status, output string) error {
	if s.db == nil {
		return ErrClosed
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE workflow_runs SET status = ?, output = ?, updated_at = ? WHERE run_id = ? AND status = ?`,
		status, output, time.Now().Format(timeFormat), id, WorkflowRunning); err != nil {
		return fmt.Errorf("room: finish workflow run: %w", err)
	}
	s.notifyResults()
	return nil
}

// FailLostWorkflowRuns ends the runs a gateway that is gone left running.
func (s *Store) FailLostWorkflowRuns(ctx context.Context, output string) error {
	if s.db == nil {
		return ErrClosed
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE workflow_runs SET status = ?, output = ?, updated_at = ? WHERE status = ?`,
		ResultFailed, output, time.Now().Format(timeFormat), WorkflowRunning); err != nil {
		return fmt.Errorf("room: lost workflow runs: %w", err)
	}
	s.notifyResults()
	return nil
}

// WorkflowRunFor is the chat's run id; another chat's is not found.
func (s *Store) WorkflowRunFor(ctx context.Context, chatID, id string) (WorkflowRun, bool, error) {
	if s.db == nil {
		return WorkflowRun{}, false, ErrClosed
	}
	run, _, err := scanWorkflowRun(s.db.QueryRowContext(ctx, `SELECT `+workflowRunColumns+` FROM workflow_runs WHERE run_id = ? AND chat_id = ?`, id, chatID))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkflowRun{}, false, nil
	}
	if err != nil {
		return WorkflowRun{}, false, fmt.Errorf("room: workflow run %s: %w", id, err)
	}
	return run, true, nil
}

// WorkflowRunsOf lists the chat's newest runs, newest first.
func (s *Store) WorkflowRunsOf(ctx context.Context, chatID string, limit int) ([]WorkflowRun, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+workflowRunColumns+` FROM workflow_runs WHERE chat_id = ? ORDER BY rowid DESC LIMIT ?`, chatID, limit)
	if err != nil {
		return nil, fmt.Errorf("room: workflow runs of %s: %w", chatID, err)
	}
	defer rows.Close()
	var out []WorkflowRun
	for rows.Next() {
		run, _, err := scanWorkflowRun(rows)
		if err != nil {
			return nil, fmt.Errorf("room: workflow runs of %s: %w", chatID, err)
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// CollectWorkflowRun says the chat has read the answer of a run that ended.
func (s *Store) CollectWorkflowRun(ctx context.Context, id string) error {
	_, err := s.markWorkflowRun(ctx, s.db, id, 1)
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Store) markWorkflowRun(ctx context.Context, db execer, id string, collected int) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	res, err := db.ExecContext(ctx, `UPDATE workflow_runs SET collected = ? WHERE run_id = ? AND status <> ? AND collected = 0`, collected, id, WorkflowRunning)
	if err != nil {
		return 0, fmt.Errorf("room: mark workflow run: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// uncollectedRuns are the ended runs that may wake their chat.
func (s *Store) uncollectedRuns(ctx context.Context) ([]WakeCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+workflowRunColumns+` FROM workflow_runs WHERE collected = 0 AND status IN (?, ?)`, ResultOK, ResultFailed)
	if err != nil {
		return nil, fmt.Errorf("room: uncollected workflow runs: %w", err)
	}
	defer rows.Close()
	var out []WakeCandidate
	for rows.Next() {
		run, tries, err := scanWorkflowRun(rows)
		if err != nil {
			return nil, fmt.Errorf("room: uncollected workflow runs: %w", err)
		}
		out = append(out, WakeCandidate{ChatID: run.ChatID, Tries: tries, Workflow: true, Title: run.Title,
			Result: Result{RoomID: workflowRunRoom, AgentID: run.ID, Status: run.Status, CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt}})
	}
	return out, rows.Err()
}
