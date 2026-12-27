package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// A task board (H2.9f): the Task tools' list (TaskCreate, TaskGet, TaskList,
// TaskUpdate), kept in rooms.db beside the chat's goal. Today a board is one
// chat's (board_id = the session id); H6.2 may make it a room's, with the
// same table and tools.
//
// Ids are short numbers that grow within a board ("1", "2", ...) and are
// never reused: a deleted task stays as a row (status deleted) that the
// board no longer shows. Dependencies are kept both ways (blocks on one task,
// blocked_by on the other) and only between tasks of one board; a loop is
// refused. Every write goes through one mutex and one transaction, so two
// writers racing both land, one after the other.

// Task statuses.
const (
	TaskPending    = "pending"
	TaskInProgress = "in_progress"
	TaskCompleted  = "completed"
	TaskDeleted    = "deleted"
)

// Board limits. Over any of them a write is refused with a plain error.
const (
	TaskBoardMax            = 200
	TaskSubjectMaxChars     = 200
	TaskDescriptionMaxChars = 4000
	TaskActiveFormMaxChars  = 200
	TaskOwnerMaxChars       = 100
)

var (
	// ErrTaskNotFound: no such task on the board (or it was deleted).
	ErrTaskNotFound = errors.New("görev bulunamadı")
	// ErrTaskBoardFull: the board already holds TaskBoardMax tasks.
	ErrTaskBoardFull = fmt.Errorf("görev listesi dolu (en çok %d görev)", TaskBoardMax)
	// ErrTaskSelfDependency: a task cannot block, or wait for, itself.
	ErrTaskSelfDependency = errors.New("görev kendine bağımlı olamaz")
	// ErrTaskCycle: the dependency would close a loop.
	ErrTaskCycle = errors.New("bağımlılık döngü oluşturur")
	// ErrTaskInvalid: a field the board cannot take (wrapped with which).
	ErrTaskInvalid = errors.New("geçersiz görev")
)

// Task is one task of a board.
type Task struct {
	BoardID     string
	ID          int64
	Subject     string
	Description string
	ActiveForm  string
	Status      string
	Owner       string
	// Blocks are the tasks waiting for this one, BlockedBy the ones this one
	// waits for, ascending, whatever their status (OpenBlockers is what still
	// holds it).
	Blocks    []int64
	BlockedBy []int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Open reports whether the task is still to be done (pending or in_progress).
func (t Task) Open() bool { return t.Status == TaskPending || t.Status == TaskInProgress }

// OpenBlockers are the tasks of board that still hold t: the ones it waits
// for that are neither completed nor deleted. A blocker done or gone no
// longer blocks.
func OpenBlockers(t Task, board []Task) []int64 {
	open := make(map[int64]bool, len(board))
	for _, b := range board {
		open[b.ID] = b.Open()
	}
	out := []int64{}
	for _, id := range t.BlockedBy {
		if open[id] {
			out = append(out, id)
		}
	}
	return out
}

// ValidTaskStatus reports whether s is a status TaskUpdate may set.
func ValidTaskStatus(s string) bool {
	switch s {
	case TaskPending, TaskInProgress, TaskCompleted, TaskDeleted:
		return true
	}
	return false
}

// NewTask is a task to add to BoardID; it starts pending.
type NewTask struct {
	BoardID     string
	Subject     string
	Description string
	ActiveForm  string
}

// TaskUpdate changes task ID of BoardID: every non-nil field is set, and the
// dependencies are added (never removed). At least one change.
type TaskUpdate struct {
	BoardID      string
	ID           int64
	Status       *string
	Subject      *string
	Description  *string
	ActiveForm   *string
	Owner        *string
	AddBlocks    []int64
	AddBlockedBy []int64
}

func (u TaskUpdate) empty() bool {
	return u.Status == nil && u.Subject == nil && u.Description == nil && u.ActiveForm == nil && u.Owner == nil &&
		len(u.AddBlocks) == 0 && len(u.AddBlockedBy) == 0
}

func invalidTask(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTaskInvalid, fmt.Sprintf(format, args...))
}

func checkTaskSubject(s string) error {
	if strings.TrimSpace(s) == "" {
		return invalidTask("subject boş olamaz")
	}
	return checkTaskLength("subject", s, TaskSubjectMaxChars)
}

func checkTaskLength(field, s string, maxChars int) error {
	if n := utf8.RuneCountInString(s); n > maxChars {
		return invalidTask("%s en çok %d karakter olabilir (%d verildi)", field, maxChars, n)
	}
	return nil
}

const taskColumns = `board_id, id, subject, description, active_form, status, owner, blocks, blocked_by, created_at, updated_at`

// CreateTask adds a pending task to its board, with the next id.
// ErrTaskBoardFull when the board already holds TaskBoardMax tasks.
func (s *Store) CreateTask(ctx context.Context, n NewTask) (Task, error) {
	if s.db == nil {
		return Task{}, ErrClosed
	}
	if n.BoardID == "" {
		return Task{}, errors.New("room: board id is required")
	}
	if err := checkTaskSubject(n.Subject); err != nil {
		return Task{}, err
	}
	if err := checkTaskLength("description", n.Description, TaskDescriptionMaxChars); err != nil {
		return Task{}, err
	}
	if err := checkTaskLength("activeForm", n.ActiveForm, TaskActiveFormMaxChars); err != nil {
		return Task{}, err
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	var live int
	var top sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN status != ? THEN 1 END), MAX(id) FROM session_tasks WHERE board_id = ?`,
		TaskDeleted, n.BoardID).Scan(&live, &top); err != nil {
		return Task{}, err
	}
	if live >= TaskBoardMax {
		return Task{}, ErrTaskBoardFull
	}
	now := time.Now()
	t := Task{
		BoardID: n.BoardID, ID: top.Int64 + 1, Subject: n.Subject, Description: n.Description, ActiveForm: n.ActiveForm,
		Status: TaskPending, Blocks: []int64{}, BlockedBy: []int64{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := insertTask(ctx, tx, t); err != nil {
		return Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return t, nil
}

// BoardTask is task id of boardID; ErrTaskNotFound when there is none or it
// was deleted.
func (s *Store) BoardTask(ctx context.Context, boardID string, id int64) (Task, error) {
	if s.db == nil {
		return Task{}, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskColumns+` FROM session_tasks WHERE board_id = ? AND id = ? AND status != ?`,
		boardID, id, TaskDeleted)
	if err != nil {
		return Task{}, err
	}
	list, err := scanTasks(rows)
	if err != nil {
		return Task{}, err
	}
	if len(list) == 0 {
		return Task{}, fmt.Errorf("%w: %d", ErrTaskNotFound, id)
	}
	return list[0], nil
}

// BoardTasks are boardID's tasks that are not deleted, by id.
func (s *Store) BoardTasks(ctx context.Context, boardID string) ([]Task, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+taskColumns+` FROM session_tasks WHERE board_id = ? AND status != ? ORDER BY id`,
		boardID, TaskDeleted)
	if err != nil {
		return nil, err
	}
	return scanTasks(rows)
}

// UpdateTask applies u and returns the task as written. The whole update
// lands or none of it: an unknown id (task or dependency), a dependency on
// itself, a loop or a field over its limit leaves the board as it was.
func (s *Store) UpdateTask(ctx context.Context, u TaskUpdate) (Task, error) {
	if s.db == nil {
		return Task{}, ErrClosed
	}
	if u.BoardID == "" {
		return Task{}, errors.New("room: board id is required")
	}
	if u.empty() {
		return Task{}, invalidTask("değişecek bir alan yok")
	}
	if u.Status != nil && !ValidTaskStatus(*u.Status) {
		return Task{}, invalidTask("bilinmeyen durum %q (pending, in_progress, completed ya da deleted)", *u.Status)
	}
	if u.Subject != nil {
		if err := checkTaskSubject(*u.Subject); err != nil {
			return Task{}, err
		}
	}
	for _, f := range []struct {
		name string
		v    *string
		max  int
	}{{"description", u.Description, TaskDescriptionMaxChars}, {"activeForm", u.ActiveForm, TaskActiveFormMaxChars}, {"owner", u.Owner, TaskOwnerMaxChars}} {
		if f.v != nil {
			if err := checkTaskLength(f.name, *f.v, f.max); err != nil {
				return Task{}, err
			}
		}
	}
	for _, id := range append(slices.Clone(u.AddBlocks), u.AddBlockedBy...) {
		if id == u.ID {
			return Task{}, ErrTaskSelfDependency
		}
	}

	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` FROM session_tasks WHERE board_id = ? AND status != ? ORDER BY id`,
		u.BoardID, TaskDeleted)
	if err != nil {
		return Task{}, err
	}
	board, err := scanTasks(rows)
	if err != nil {
		return Task{}, err
	}
	byID := make(map[int64]*Task, len(board))
	for i := range board {
		byID[board[i].ID] = &board[i]
	}
	t, ok := byID[u.ID]
	if !ok {
		return Task{}, fmt.Errorf("%w: %d", ErrTaskNotFound, u.ID)
	}
	for _, id := range append(slices.Clone(u.AddBlocks), u.AddBlockedBy...) {
		if _, ok := byID[id]; !ok {
			return Task{}, fmt.Errorf("%w: bağımlılık %d", ErrTaskNotFound, id)
		}
	}

	changed := map[int64]bool{u.ID: true}
	// waitsOn: from task x, the tasks it waits for (blocked_by), over the
	// board as it is being changed.
	reaches := func(from, to int64) bool {
		seen := map[int64]bool{}
		stack := []int64{from}
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if x == to {
				return true
			}
			if seen[x] {
				continue
			}
			seen[x] = true
			if n, ok := byID[x]; ok {
				stack = append(stack, n.BlockedBy...)
			}
		}
		return false
	}
	// addEdge: waiter waits for blocker.
	addEdge := func(waiter, blocker int64) error {
		w, b := byID[waiter], byID[blocker]
		if slices.Contains(w.BlockedBy, blocker) {
			return nil
		}
		// A loop when the blocker already waits, directly or not, for the waiter.
		if reaches(blocker, waiter) {
			return fmt.Errorf("%w: %d ile %d", ErrTaskCycle, waiter, blocker)
		}
		w.BlockedBy = sortedWith(w.BlockedBy, blocker)
		b.Blocks = sortedWith(b.Blocks, waiter)
		changed[waiter], changed[blocker] = true, true
		return nil
	}
	for _, id := range u.AddBlockedBy {
		if err := addEdge(u.ID, id); err != nil {
			return Task{}, err
		}
	}
	for _, id := range u.AddBlocks {
		if err := addEdge(id, u.ID); err != nil {
			return Task{}, err
		}
	}
	if u.Status != nil {
		t.Status = *u.Status
	}
	if u.Subject != nil {
		t.Subject = *u.Subject
	}
	if u.Description != nil {
		t.Description = *u.Description
	}
	if u.ActiveForm != nil {
		t.ActiveForm = *u.ActiveForm
	}
	if u.Owner != nil {
		t.Owner = *u.Owner
	}
	now := time.Now()
	for id := range changed {
		n := byID[id]
		n.UpdatedAt = now
		blocks, _ := json.Marshal(n.Blocks)
		blockedBy, _ := json.Marshal(n.BlockedBy)
		if _, err := tx.ExecContext(ctx, `UPDATE session_tasks SET subject = ?, description = ?, active_form = ?, status = ?, owner = ?,
			blocks = ?, blocked_by = ?, updated_at = ? WHERE board_id = ? AND id = ?`,
			n.Subject, n.Description, n.ActiveForm, n.Status, n.Owner, string(blocks), string(blockedBy), now.Format(timeFormat),
			n.BoardID, n.ID); err != nil {
			return Task{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Task{}, err
	}
	return *t, nil
}

func sortedWith(list []int64, id int64) []int64 {
	out := append(slices.Clone(list), id)
	slices.Sort(out)
	return out
}

func insertTask(ctx context.Context, tx *sql.Tx, t Task) error {
	stamp := t.CreatedAt.Format(timeFormat)
	_, err := tx.ExecContext(ctx, `INSERT INTO session_tasks (`+taskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, '[]', '[]', ?, ?)`,
		t.BoardID, t.ID, t.Subject, t.Description, t.ActiveForm, t.Status, t.Owner, stamp, stamp)
	return err
}

func scanTasks(rows *sql.Rows) ([]Task, error) {
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var (
			t                 Task
			blocks, blockedBy string
			created, updated  string
		)
		if err := rows.Scan(&t.BoardID, &t.ID, &t.Subject, &t.Description, &t.ActiveForm, &t.Status, &t.Owner,
			&blocks, &blockedBy, &created, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(blocks), &t.Blocks); err != nil || t.Blocks == nil {
			t.Blocks = []int64{}
		}
		if err := json.Unmarshal([]byte(blockedBy), &t.BlockedBy); err != nil || t.BlockedBy == nil {
			t.BlockedBy = []int64{}
		}
		t.CreatedAt, _ = time.Parse(timeFormat, created)
		t.UpdatedAt, _ = time.Parse(timeFormat, updated)
		out = append(out, t)
	}
	return out, rows.Err()
}
