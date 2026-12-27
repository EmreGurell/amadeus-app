package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A worker's own working directory (H6.2a). InviteAgent with isolation:"worktree"
// puts a git worktree under the invited agent; this table remembers where, so
// every turn opened for that agent runs there and not in the inviting agent's
// directory. It is a table of its own (like room_results): an older database
// only gains it. A room or agent without a row keeps the room's directory.

// Workspace states. finished only says its worker has stopped for now. removed
// (H6.2b) says the gateway took the worktree and its branch away because the
// work was merged and the tree clean: the row stays, so that nothing ever runs
// for that worker in another directory. creating is a seat taken
// for a worktree that is being made: it counts against the room's limit and is
// not usable until it turns active. broken is a seat whose worktree could not be
// taken back: it is kept (with the reason in CommitError) so that nothing is
// forgotten, counts for nothing and is never used.
const (
	WorkspaceCreating = "creating"
	WorkspaceActive   = "active"
	WorkspaceFinished = "finished"
	WorkspaceBroken   = "broken"
	WorkspaceRemoved  = "removed"
)

// ErrWorkspaceLimit: the room already holds as many live worktrees as allowed.
var ErrWorkspaceLimit = errors.New("room: worktree limit reached")

// Workspace is one worker's worktree.
type Workspace struct {
	RoomID  string
	AgentID string
	// Path is the directory the worker's turns run in: the worktree's root, or
	// the same subdirectory of it the inviting agent works in.
	Path string
	// RepoDir is the top of the main checkout the worktree belongs to.
	RepoDir string
	Branch  string
	BaseSHA string
	// HeadSHA is the last commit the gateway recorded on Branch.
	HeadSHA   string
	State     string
	CreatedAt time.Time
	UpdatedAt time.Time
	// WorktreeRoot is the worktree's own top level (a real path): git must name
	// exactly it as the top level of Path on every use.
	WorktreeRoot string
	// CommonDir is the common git directory of RepoDir (a real path).
	CommonDir string
	// CommitError is why the last commit of the worktree failed (short, empty
	// when it did not), or, for a broken record, why it could not be cleaned.
	CommitError string
}

const workspaceColumns = `room_id, agent_id, path, repo_dir, branch, base_sha, head_sha, state, created_at, updated_at, worktree_root, common_dir, commit_error`
const workspaceColumnsJoined = `w.room_id, w.agent_id, w.path, w.repo_dir, w.branch, w.base_sha, w.head_sha, w.state, w.created_at, w.updated_at, w.worktree_root, w.common_dir, w.commit_error`

func (w Workspace) complete() bool {
	return w.RoomID != "" && w.AgentID != "" && w.Path != "" && w.RepoDir != "" && w.Branch != "" && w.BaseSHA != "" && w.WorktreeRoot != "" && w.CommonDir != ""
}

const errWorkspaceIncomplete = "room: a workspace needs room, agent, path, repo dir, branch, base sha, worktree root and git dir"

func scanWorkspace(row rowScanner) (Workspace, error) {
	var w Workspace
	var createdAt, updatedAt string
	if err := row.Scan(&w.RoomID, &w.AgentID, &w.Path, &w.RepoDir, &w.Branch, &w.BaseSHA, &w.HeadSHA, &w.State, &createdAt, &updatedAt, &w.WorktreeRoot, &w.CommonDir, &w.CommitError); err != nil {
		return Workspace{}, err
	}
	w.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	w.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
	return w, nil
}

// PutWorkspace records w unless the room and agent already have a record, in
// which case the earlier one is returned unchanged (created false): the first
// worktree of a worker is the only one it ever has. State and head default to
// active and the base.
func (s *Store) PutWorkspace(ctx context.Context, w Workspace) (Workspace, bool, error) {
	if s.db == nil {
		return Workspace{}, false, ErrClosed
	}
	if !w.complete() {
		return Workspace{}, false, errors.New(errWorkspaceIncomplete)
	}
	if w.State == "" {
		w.State = WorkspaceActive
	}
	if w.HeadSHA == "" {
		w.HeadSHA = w.BaseSHA
	}
	now := time.Now().Format(timeFormat)
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO room_workspaces (`+workspaceColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.RoomID, w.AgentID, w.Path, w.RepoDir, w.Branch, w.BaseSHA, w.HeadSHA, w.State, now, now, w.WorktreeRoot, w.CommonDir, "")
	if err != nil {
		return Workspace{}, false, fmt.Errorf("room: put workspace: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Workspace{}, false, fmt.Errorf("room: put workspace: %w", err)
	}
	stored, found, err := s.WorkspaceFor(ctx, w.RoomID, w.AgentID)
	if err != nil {
		return Workspace{}, false, err
	}
	if !found {
		return Workspace{}, false, errors.New("room: put workspace: the record vanished")
	}
	return stored, n == 1, nil
}

// WorkspaceFor returns the worktree of one worker.
func (s *Store) WorkspaceFor(ctx context.Context, roomID, agentID string) (Workspace, bool, error) {
	if s.db == nil {
		return Workspace{}, false, ErrClosed
	}
	w, err := scanWorkspace(s.db.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, nil
	}
	if err != nil {
		return Workspace{}, false, fmt.Errorf("room: workspace for %s/%s: %w", roomID, agentID, err)
	}
	return w, true, nil
}

// WorkspacesFor lists the worktrees of a room, oldest first.
func (s *Store) WorkspacesFor(ctx context.Context, roomID string) ([]Workspace, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE room_id = ? ORDER BY created_at, agent_id`, roomID)
	if err != nil {
		return nil, fmt.Errorf("room: workspaces for %s: %w", roomID, err)
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, fmt.Errorf("room: workspaces for %s: %w", roomID, err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// CountWorkspaces is how many live worktrees a room has: the active ones and
// the ones being created. A finished worker does not count (its disk is cleaned
// up by H6.2b, not by this limit).
func (s *Store) CountWorkspaces(ctx context.Context, roomID string) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM room_workspaces WHERE room_id = ? AND state IN (?, ?)`,
		roomID, WorkspaceActive, WorkspaceCreating).Scan(&n); err != nil {
		return 0, fmt.Errorf("room: count workspaces for %s: %w", roomID, err)
	}
	return n, nil
}

// ReserveWorkspace takes a seat for w in one transaction: it counts the room's
// live worktrees and inserts w as creating, so that two invites at once cannot
// both take the last seat. A worker that already has a record gets it back
// (created false) and no seat is taken. At the limit it returns
// ErrWorkspaceLimit.
func (s *Store) ReserveWorkspace(ctx context.Context, w Workspace, limit int) (Workspace, bool, error) {
	if s.db == nil {
		return Workspace{}, false, ErrClosed
	}
	if !w.complete() {
		return Workspace{}, false, errors.New(errWorkspaceIncomplete)
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Workspace{}, false, fmt.Errorf("room: reserve workspace: %w", err)
	}
	defer tx.Rollback()
	existing, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE room_id = ? AND agent_id = ?`, w.RoomID, w.AgentID))
	replacing := err == nil && existing.State == WorkspaceRemoved
	if err == nil && !replacing {
		return existing, false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, fmt.Errorf("room: reserve workspace: %w", err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM room_workspaces WHERE room_id = ? AND state IN (?, ?)`,
		w.RoomID, WorkspaceActive, WorkspaceCreating).Scan(&n); err != nil {
		return Workspace{}, false, fmt.Errorf("room: reserve workspace: %w", err)
	}
	if n >= limit {
		return Workspace{}, false, fmt.Errorf("%w: %d of %d", ErrWorkspaceLimit, n, limit)
	}
	w.State = WorkspaceCreating
	w.HeadSHA = w.BaseSHA
	now := time.Now().Format(timeFormat)
	if replacing {
		// The new worktree takes the place of the removed one; if it cannot be made
		// the seat goes back to removed (giveBackSeat), never to nothing.
		if _, err := tx.ExecContext(ctx, `UPDATE room_workspaces SET path = ?, repo_dir = ?, branch = ?, base_sha = ?, head_sha = ?, state = ?,
			created_at = ?, updated_at = ?, worktree_root = ?, common_dir = ?, commit_error = '', prev_state = ?
			WHERE room_id = ? AND agent_id = ? AND state = ?`,
			w.Path, w.RepoDir, w.Branch, w.BaseSHA, w.HeadSHA, w.State, now, now, w.WorktreeRoot, w.CommonDir, WorkspaceRemoved,
			w.RoomID, w.AgentID, WorkspaceRemoved); err != nil {
			return Workspace{}, false, fmt.Errorf("room: reserve workspace: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `INSERT INTO room_workspaces (`+workspaceColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.RoomID, w.AgentID, w.Path, w.RepoDir, w.Branch, w.BaseSHA, w.HeadSHA, w.State, now, now, w.WorktreeRoot, w.CommonDir, ""); err != nil {
		return Workspace{}, false, fmt.Errorf("room: reserve workspace: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, false, fmt.Errorf("room: reserve workspace: %w", err)
	}
	stored, _, err := s.WorkspaceFor(ctx, w.RoomID, w.AgentID)
	return stored, true, err
}

// ActivateWorkspace turns a seat taken by ReserveWorkspace into a usable
// worktree at path (the real path of the directory that was made).
func (s *Store) ActivateWorkspace(ctx context.Context, roomID, agentID, path string) (Workspace, error) {
	if s.db == nil {
		return Workspace{}, ErrClosed
	}
	// One transaction: a failure leaves the seat as it was (creating), which is
	// what the caller's rollback releases.
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Workspace{}, fmt.Errorf("room: activate workspace: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE room_workspaces SET path = ?, state = ?, updated_at = ?, prev_state = ''
		WHERE room_id = ? AND agent_id = ? AND state = ?`, path, WorkspaceActive, time.Now().Format(timeFormat), roomID, agentID, WorkspaceCreating)
	if err != nil {
		return Workspace{}, fmt.Errorf("room: activate workspace: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Workspace{}, fmt.Errorf("room: activate workspace: no seat reserved for %s/%s", roomID, agentID)
	}
	w, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	if err != nil {
		return Workspace{}, fmt.Errorf("room: activate workspace: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, fmt.Errorf("room: activate workspace: %w", err)
	}
	return w, nil
}

// ReleaseWorkspace gives a seat back when the worktree could not be made. Only a
// creating record goes; a usable one is never deleted here. A seat that took the
// place of a removed record goes back to it.
func (s *Store) ReleaseWorkspace(ctx context.Context, roomID, agentID string) error {
	return s.giveBackSeat(ctx, roomID, agentID, WorkspaceCreating)
}

// giveBackSeat ends a seat that did not become a worktree: a record that
// replaced a removed one returns to removed, any other is deleted.
func (s *Store) giveBackSeat(ctx context.Context, roomID, agentID string, states ...string) error {
	if s.db == nil {
		return ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: give back workspace: %w", err)
	}
	defer tx.Rollback()
	in, args := stateList(states)
	back := append([]any{WorkspaceRemoved, time.Now().Format(timeFormat), roomID, agentID, WorkspaceRemoved}, args...)
	if _, err := tx.ExecContext(ctx, `UPDATE room_workspaces SET state = ?, prev_state = '', commit_error = '', updated_at = ?
		WHERE room_id = ? AND agent_id = ? AND prev_state = ? AND state IN (`+in+`)`, back...); err != nil {
		return fmt.Errorf("room: give back workspace: %w", err)
	}
	del := append([]any{roomID, agentID}, args...)
	if _, err := tx.ExecContext(ctx, `DELETE FROM room_workspaces WHERE room_id = ? AND agent_id = ? AND state IN (`+in+`)`, del...); err != nil {
		return fmt.Errorf("room: give back workspace: %w", err)
	}
	return tx.Commit()
}

func stateList(states []string) (string, []any) {
	marks := make([]string, len(states))
	args := make([]any, len(states))
	for i, st := range states {
		marks[i], args[i] = "?", st
	}
	return strings.Join(marks, ", "), args
}

// UnsettledWorkspaces lists the seats that are still being made (after a restart:
// the ones a crash left) and the broken ones; the gateway start asks git what
// became of each (tools.RecoverWorkspaces).
func (s *Store) UnsettledWorkspaces(ctx context.Context) ([]Workspace, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE state IN (?, ?) ORDER BY created_at, room_id, agent_id`, WorkspaceCreating, WorkspaceBroken)
	if err != nil {
		return nil, fmt.Errorf("room: creating workspaces: %w", err)
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, fmt.Errorf("room: creating workspaces: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// DropUnsettledWorkspace settles a creating or broken record whose worktree has
// been taken back: deleted, or returned to removed when it had replaced a removed
// one. A usable record is never touched here.
func (s *Store) DropUnsettledWorkspace(ctx context.Context, roomID, agentID string) error {
	return s.giveBackSeat(ctx, roomID, agentID, WorkspaceCreating, WorkspaceBroken)
}

// BreakWorkspace turns a creating seat whose worktree could not be taken back into
// a broken record carrying why. The record stays, so the leftover is not
// forgotten; it is not counted and nothing runs in it.
func (s *Store) BreakWorkspace(ctx context.Context, roomID, agentID, reason string) error {
	if s.db == nil {
		return ErrClosed
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE room_workspaces SET state = ?, commit_error = ?, updated_at = ?
		WHERE room_id = ? AND agent_id = ? AND state = ?`, WorkspaceBroken, reason, time.Now().Format(timeFormat), roomID, agentID, WorkspaceCreating); err != nil {
		return fmt.Errorf("room: break workspace: %w", err)
	}
	return nil
}

// ReactivateWorkspace makes a finished worktree active again, as a turn is about
// to open in it. It takes a seat like a new worktree: the count of the room's
// other live worktrees and the change are one transaction, so at the limit it
// returns ErrWorkspaceLimit and the record stays finished. An active record is
// returned as it is; a record that is being made or is broken is refused.
func (s *Store) ReactivateWorkspace(ctx context.Context, roomID, agentID string, limit int) (Workspace, error) {
	if s.db == nil {
		return Workspace{}, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Workspace{}, fmt.Errorf("room: reactivate workspace: %w", err)
	}
	defer tx.Rollback()
	w, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, fmt.Errorf("room: reactivate workspace: no worktree for %s/%s", roomID, agentID)
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("room: reactivate workspace: %w", err)
	}
	switch w.State {
	case WorkspaceActive:
		return w, nil
	case WorkspaceFinished:
	default:
		return Workspace{}, fmt.Errorf("room: reactivate workspace: the worktree of %s is %s", agentID, w.State)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM room_workspaces WHERE room_id = ? AND agent_id <> ? AND state IN (?, ?)`,
		roomID, agentID, WorkspaceActive, WorkspaceCreating).Scan(&n); err != nil {
		return Workspace{}, fmt.Errorf("room: reactivate workspace: %w", err)
	}
	if n >= limit {
		return Workspace{}, fmt.Errorf("%w: %d of %d", ErrWorkspaceLimit, n, limit)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE room_workspaces SET state = ?, updated_at = ? WHERE room_id = ? AND agent_id = ?`,
		WorkspaceActive, time.Now().Format(timeFormat), roomID, agentID); err != nil {
		return Workspace{}, fmt.Errorf("room: reactivate workspace: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, fmt.Errorf("room: reactivate workspace: %w", err)
	}
	w.State = WorkspaceActive
	return w, nil
}

// FinishWorkspace marks a usable worktree finished, records the branch's head
// (when known) and the commit error ("" clears it).
func (s *Store) FinishWorkspace(ctx context.Context, roomID, agentID, headSHA, commitErr string) error {
	if s.db == nil {
		return ErrClosed
	}
	_, err := s.db.ExecContext(ctx, `UPDATE room_workspaces SET state = ?, head_sha = CASE WHEN ? = '' THEN head_sha ELSE ? END, commit_error = ?, updated_at = ?
		WHERE room_id = ? AND agent_id = ? AND state IN (?, ?)`, WorkspaceFinished, headSHA, headSHA, commitErr, time.Now().Format(timeFormat),
		roomID, agentID, WorkspaceActive, WorkspaceFinished)
	if err != nil {
		return fmt.Errorf("room: finish workspace: %w", err)
	}
	return nil
}

// SetWorkspaceState moves a worktree between active and finished. A non-empty
// headSHA is recorded as the branch's last known commit.
func (s *Store) SetWorkspaceState(ctx context.Context, roomID, agentID, state, headSHA string) error {
	if s.db == nil {
		return ErrClosed
	}
	if state != WorkspaceActive && state != WorkspaceFinished {
		return fmt.Errorf("room: unknown workspace state %q", state)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE room_workspaces SET state = ?, head_sha = CASE WHEN ? = '' THEN head_sha ELSE ? END, updated_at = ?
		WHERE room_id = ? AND agent_id = ? AND state IN (?, ?)`, state, headSHA, headSHA, time.Now().Format(timeFormat), roomID, agentID, WorkspaceActive, WorkspaceFinished)
	if err != nil {
		return fmt.Errorf("room: set workspace state: %w", err)
	}
	return nil
}

// WorkDirFor is the one place that says where agentID's turns in roomID run:
// the worker's own worktree when it has one, fallback (the room's or the
// sender's directory, as before) when it has none. An error is never turned
// into the fallback: a worker must not quietly run in the inviting agent's
// directory because a lookup failed.
func (s *Store) WorkDirFor(ctx context.Context, roomID, agentID, fallback string) (string, error) {
	w, found, err := s.WorkspaceFor(ctx, roomID, agentID)
	if err != nil {
		return "", err
	}
	if found {
		return w.Path, nil
	}
	return fallback, nil
}

// WorkspaceForSession returns the worktree of the participant a session id
// belongs to: the lookup the dispatch paths have, since they hold only that id.
func (s *Store) WorkspaceForSession(ctx context.Context, sessionID string) (Workspace, bool, error) {
	if s.db == nil {
		return Workspace{}, false, ErrClosed
	}
	w, err := scanWorkspace(s.db.QueryRowContext(ctx, `SELECT `+workspaceColumnsJoined+`
		FROM room_participants p JOIN room_workspaces w ON w.room_id = p.room_id AND w.agent_id = p.agent_id
		WHERE p.session_id = ?`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, nil
	}
	if err != nil {
		return Workspace{}, false, fmt.Errorf("room: workspace for session %s: %w", sessionID, err)
	}
	return w, true, nil
}

// WorkDirForSession is WorkDirFor for the paths that only know a session id.
func (s *Store) WorkDirForSession(ctx context.Context, sessionID, fallback string) (string, error) {
	w, found, err := s.WorkspaceForSession(ctx, sessionID)
	if err != nil {
		return "", err
	}
	if found {
		return w.Path, nil
	}
	return fallback, nil
}

// MarkWorkspaceRemoved records that the worker's worktree and branch are gone. Only
// a usable (active or finished) record becomes removed; one that already is stays
// so. The row is kept: a removed worker must never run in another directory.
func (s *Store) MarkWorkspaceRemoved(ctx context.Context, roomID, agentID string) error {
	if s.db == nil {
		return ErrClosed
	}
	res, err := s.db.ExecContext(ctx, `UPDATE room_workspaces SET state = ?, commit_error = '', updated_at = ?
		WHERE room_id = ? AND agent_id = ? AND state IN (?, ?)`, WorkspaceRemoved, time.Now().Format(timeFormat), roomID, agentID, WorkspaceActive, WorkspaceFinished)
	if err != nil {
		return fmt.Errorf("room: mark workspace removed: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	w, found, err := s.WorkspaceFor(ctx, roomID, agentID)
	if err != nil {
		return err
	}
	if found && w.State == WorkspaceRemoved {
		return nil
	}
	return fmt.Errorf("room: mark workspace removed: the worktree of %s/%s is not usable", roomID, agentID)
}

// WorkspaceCandidate is a usable worktree with what the cleanup needs to judge it.
type WorkspaceCandidate struct {
	Workspace
	// RoomStatus is the room's status (open, hard_closed, ...).
	RoomStatus string
	// Left: the worker is no longer a member of the room.
	Left bool
}

// CleanupCandidates lists the active and finished worktrees with their room's
// status and whether the worker has left the room. One query: the sweep does as
// much work as there are rows.
func (s *Store) CleanupCandidates(ctx context.Context) ([]WorkspaceCandidate, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+workspaceColumnsJoined+`, COALESCE(r.status, ''), COALESCE(p.left_at IS NOT NULL, 0)
		FROM room_workspaces w
		LEFT JOIN rooms r ON r.id = w.room_id
		LEFT JOIN room_participants p ON p.room_id = w.room_id AND p.agent_id = w.agent_id
		WHERE w.state IN (?, ?) ORDER BY w.created_at, w.room_id, w.agent_id`, WorkspaceActive, WorkspaceFinished)
	if err != nil {
		return nil, fmt.Errorf("room: cleanup candidates: %w", err)
	}
	defer rows.Close()
	var out []WorkspaceCandidate
	for rows.Next() {
		var c WorkspaceCandidate
		var createdAt, updatedAt string
		var left int
		if err := rows.Scan(&c.RoomID, &c.AgentID, &c.Path, &c.RepoDir, &c.Branch, &c.BaseSHA, &c.HeadSHA, &c.State, &createdAt, &updatedAt,
			&c.WorktreeRoot, &c.CommonDir, &c.CommitError, &c.RoomStatus, &left); err != nil {
			return nil, fmt.Errorf("room: cleanup candidates: %w", err)
		}
		c.CreatedAt, _ = time.Parse(timeFormat, createdAt)
		c.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
		c.Left = left != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

// ActiveWorkspaces lists the worktrees whose state is active, in every room: after
// a gateway start the ones whose turn was cut short.
func (s *Store) ActiveWorkspaces(ctx context.Context) ([]Workspace, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+workspaceColumns+` FROM room_workspaces WHERE state = ? ORDER BY created_at, room_id, agent_id`, WorkspaceActive)
	if err != nil {
		return nil, fmt.Errorf("room: active workspaces: %w", err)
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, fmt.Errorf("room: active workspaces: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkspaceRoots lists the worktree root of every record, whatever its state.
func (s *Store) WorkspaceRoots(ctx context.Context) ([]string, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT worktree_root FROM room_workspaces`)
	if err != nil {
		return nil, fmt.Errorf("room: workspace roots: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return nil, fmt.Errorf("room: workspace roots: %w", err)
		}
		out = append(out, root)
	}
	return out, rows.Err()
}
