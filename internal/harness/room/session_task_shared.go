package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// The shared task board (H6.2c): a chat's board (session_tasks, board_id = the
// chat's session id) that the workers the chat invited can see and report on.
// No new table or column: a worker's identity is its session, its board is the
// owner session of its room, and what it may write is decided here, inside the
// same transaction that writes it, not by the tool that asked.
//
// The model is assignment: the inviting side hands tasks out (AssignTasks, from
// InviteAgent's task_ids) and a worker only reports on its own (owner == its
// agent id): status and an appended note, nothing else. A worker that ends up
// (failed, interrupted, closed, left) gives its in-progress tasks back.

const (
	// MaxAssignedTasks bounds one invite's task_ids.
	MaxAssignedTasks = 20
	// WorkerNoteMaxChars bounds one note a worker appends.
	WorkerNoteMaxChars = 1000
	// maxReleaseRecords bounds the remembered releases (ReassignReleased).
	maxReleaseRecords = 512
)

var (
	// ErrTaskNotAssignable: an assignment that cannot be made as a whole
	// (TaskAssignError says which task and why).
	ErrTaskNotAssignable = errors.New("görevler atanamadı")
	// ErrNotWorker: the session is not a worker of a chat's sub-agent room, so it
	// has no board.
	ErrNotWorker = errors.New("bu oturum bir sohbetin alt ajan işçisi değil; görev panosu yok")
	// ErrWorkerInactive: the worker left its room or the room is closed.
	ErrWorkerInactive = errors.New("odadan çıkarıldın ya da oda kapandı; görev panosuna yazamazsın")
	// ErrTaskNotYours: a worker may only change a task whose owner is itself (or
	// claim a free one).
	ErrTaskNotYours = errors.New("görev sana atanmamış")
	// ErrTaskNotClaimable: a worker's claim of a free task that cannot be made
	// (open blocker, another task in progress, the chat's own work).
	ErrTaskNotClaimable = errors.New("görev alınamadı")
)

// TaskAssignError says why an assignment was refused: one problem per task, in
// the order asked. Nothing was written.
type TaskAssignError struct{ Problems []string }

func (e *TaskAssignError) Error() string {
	return ErrTaskNotAssignable.Error() + ", hiçbiri atanmadı: " + strings.Join(e.Problems, "; ")
}

func (e *TaskAssignError) Is(target error) bool { return target == ErrTaskNotAssignable }

// AssignedTask is one row an assignment wrote, with what it was before and the
// stamp it was written with (RevertAssignment's proof that nobody changed it
// since).
type AssignedTask struct {
	ID            int64
	PrevStatus    string
	PrevOwner     string
	PrevUpdatedAt string
	WrittenAt     string
}

// TaskAssignment is what AssignTasks did.
type TaskAssignment struct {
	BoardID string
	AgentID string
	// Tasks are the asked tasks as they are now (all of them, changed or not).
	Tasks []Task
	// Changed are the rows this call wrote, one the agent already held included
	// (its status and owner are then unchanged, its stamp is new).
	Changed []AssignedTask
}

// IDs are the assigned task ids, in the order asked.
func (a TaskAssignment) IDs() []int64 {
	out := make([]int64, len(a.Tasks))
	for i, t := range a.Tasks {
		out[i] = t.ID
	}
	return out
}

// TaskRelease is a worker's in-progress tasks given back.
type TaskRelease struct {
	BoardID string
	RoomID  string
	AgentID string
	IDs     []int64
}

type sharedState struct {
	on atomic.Bool
	// hook is told after the commit of every release.
	hookMu sync.RWMutex
	hook   func(context.Context, TaskRelease)
	// released remembers what each worker gave back, for ResumeAgent; lost on a
	// restart, in which case nothing is guessed.
	relMu    sync.Mutex
	released map[string][]int64
	relOrder []string
}

// SetSharedTasks turns the shared board's store side on: the releases that
// follow a worker ending up. Off (the default), no write of the board but the
// tools' own exists.
func (s *Store) SetSharedTasks(on bool) { s.shared.on.Store(on) }

// SharedTasks reports whether the shared board is on.
func (s *Store) SharedTasks() bool { return s.shared.on.Load() }

// SetTaskReleaseHook binds the notice of a release (the tasks event); it runs
// after the transaction, outside every lock.
func (s *Store) SetTaskReleaseHook(h func(context.Context, TaskRelease)) {
	s.shared.hookMu.Lock()
	defer s.shared.hookMu.Unlock()
	s.shared.hook = h
}

func releaseKey(roomID, agentID string) string { return roomID + "\x00" + agentID }

func (s *Store) rememberRelease(roomID, agentID string, ids []int64) {
	s.shared.relMu.Lock()
	defer s.shared.relMu.Unlock()
	if s.shared.released == nil {
		s.shared.released = map[string][]int64{}
	}
	key := releaseKey(roomID, agentID)
	if _, had := s.shared.released[key]; !had {
		s.shared.relOrder = append(s.shared.relOrder, key)
	}
	s.shared.released[key] = slices.Clone(ids)
	for len(s.shared.relOrder) > maxReleaseRecords {
		delete(s.shared.released, s.shared.relOrder[0])
		s.shared.relOrder = s.shared.relOrder[1:]
	}
}

// ReleasedTasks are the tasks the worker last gave back in this process; known
// is false when nothing is recorded (never released, or the gateway restarted).
func (s *Store) ReleasedTasks(roomID, agentID string) (ids []int64, known bool) {
	s.shared.relMu.Lock()
	defer s.shared.relMu.Unlock()
	ids, known = s.shared.released[releaseKey(roomID, agentID)]
	return slices.Clone(ids), known
}

// ForgetReleased drops the record of what a worker gave back: a new invite
// starts new work, and the old release must not come back with a later resume.
func (s *Store) ForgetReleased(roomID, agentID string) { s.forgetRelease(roomID, agentID) }

func (s *Store) forgetRelease(roomID, agentID string) {
	s.shared.relMu.Lock()
	defer s.shared.relMu.Unlock()
	key := releaseKey(roomID, agentID)
	delete(s.shared.released, key)
	s.shared.relOrder = slices.DeleteFunc(s.shared.relOrder, func(k string) bool { return k == key })
}

// RestoreReleased puts back the record a ReassignReleased used up when the
// resume it was for could not be queued, so the next one finds it. A release
// recorded since is newer and stays.
func (s *Store) RestoreReleased(roomID, agentID string, out ReassignOutcome) {
	ids := append(slices.Clone(out.Assigned), out.Skipped...)
	if !out.Known || len(ids) == 0 {
		return
	}
	slices.Sort(ids)
	if _, newer := s.ReleasedTasks(roomID, agentID); !newer {
		s.rememberRelease(roomID, agentID, ids)
	}
}

// afterRelease tells the hook of a committed release.
func (s *Store) afterRelease(ctx context.Context, rel TaskRelease) {
	if rel.BoardID == "" || len(rel.IDs) == 0 {
		return
	}
	s.shared.hookMu.RLock()
	hook := s.shared.hook
	s.shared.hookMu.RUnlock()
	if hook != nil {
		hook(context.WithoutCancel(ctx), rel)
	}
}

// ownerSessionOf is the owner session of roomID: for a room a chat opened, the
// chat's own session id, which is its board's id.
func ownerSessionOf(ctx context.Context, q querier, roomID string) (string, bool, error) {
	var session string
	err := q.QueryRowContext(ctx,
		`SELECT p.session_id FROM rooms r
		 JOIN room_participants p ON p.room_id = r.id AND p.agent_id = r.created_by_agent_id
		 WHERE r.id = ?`, roomID).Scan(&session)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return session, err == nil, err
}

// workerRoomBoard is the board of the room roomID when agentID is a worker in
// it: the room is a chat's sub-agent room and the agent is not its owner. ok is
// false for every other room and agent (group rooms, loop rooms, the owner).
func workerRoomBoard(ctx context.Context, q querier, roomID, agentID string) (board, status string, ok bool, err error) {
	var kind, origin, creator string
	if err := q.QueryRowContext(ctx, `SELECT kind, origin, created_by_agent_id, status FROM rooms WHERE id = ?`, roomID).
		Scan(&kind, &origin, &creator, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	if kind != KindSubagent || origin != OriginChat || creator == agentID {
		return "", status, false, nil
	}
	board, found, err := ownerSessionOf(ctx, q, roomID)
	if err != nil || !found {
		return "", status, false, err
	}
	return board, status, true, nil
}

// workerRef is a worker as its session names it.
type workerRef struct {
	RoomID, AgentID, BoardID string
	// Active: still in its room and the room open.
	Active bool
}

// resolveWorker finds the worker a session is. The identity is the session's:
// a tool call carries none of its own.
func resolveWorker(ctx context.Context, q querier, sessionID string) (workerRef, error) {
	if sessionID == "" {
		return workerRef{}, ErrNotWorker
	}
	var roomID, agentID string
	var leftAt sql.NullString
	err := q.QueryRowContext(ctx, `SELECT room_id, agent_id, left_at FROM room_participants WHERE session_id = ? ORDER BY joined_at DESC LIMIT 1`, sessionID).
		Scan(&roomID, &agentID, &leftAt)
	if errors.Is(err, sql.ErrNoRows) {
		return workerRef{}, ErrNotWorker
	}
	if err != nil {
		return workerRef{}, err
	}
	if SessionIDFor(roomID, agentID) != sessionID {
		return workerRef{}, ErrNotWorker
	}
	board, status, ok, err := workerRoomBoard(ctx, q, roomID, agentID)
	if err != nil {
		return workerRef{}, err
	}
	if !ok {
		return workerRef{}, ErrNotWorker
	}
	return workerRef{RoomID: roomID, AgentID: agentID, BoardID: board, Active: !leftAt.Valid && status == StatusOpen}, nil
}

func scanTasksTx(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]Task, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskColumns+` FROM session_tasks WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	return scanTasks(rows)
}

// AssignTasks gives tasks ids of boardID to agentID, all or none: each must be
// on the board, neither completed nor deleted, ownerless or already the
// agent's, and without an open blocker. They become in_progress with the agent
// as owner (a task it already holds only gets a new stamp), in one transaction; any problem leaves the board as it was and is
// named, task by task, in the TaskAssignError.
func (s *Store) AssignTasks(ctx context.Context, boardID, agentID string, ids []int64) (TaskAssignment, error) {
	if s.db == nil {
		return TaskAssignment{}, ErrClosed
	}
	if boardID == "" || agentID == "" {
		return TaskAssignment{}, errors.New("room: board id and agent id are required")
	}
	if utf8.RuneCountInString(agentID) > TaskOwnerMaxChars {
		return TaskAssignment{}, invalidTask("ajan kimliği en çok %d karakter olabilir", TaskOwnerMaxChars)
	}
	if len(ids) == 0 || len(ids) > MaxAssignedTasks {
		return TaskAssignment{}, invalidTask("task_ids 1 ile %d arasında kimlik alır (%d verildi)", MaxAssignedTasks, len(ids))
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if id < 1 || seen[id] {
			return TaskAssignment{}, invalidTask("task_ids yinelenmeyen pozitif kimlikler olmalı (%d)", id)
		}
		seen[id] = true
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return TaskAssignment{}, err
	}
	defer tx.Rollback()
	all, err := scanTasksTx(ctx, tx, `board_id = ?`, boardID)
	if err != nil {
		return TaskAssignment{}, err
	}
	var live []Task
	byID := make(map[int64]Task, len(all))
	for _, t := range all {
		byID[t.ID] = t
		if t.Status != TaskDeleted {
			live = append(live, t)
		}
	}
	var problems []string
	for _, id := range ids {
		t, found := byID[id]
		switch {
		case !found:
			problems = append(problems, fmt.Sprintf("#%d: panoda böyle bir görev yok", id))
		case t.Status == TaskDeleted:
			problems = append(problems, fmt.Sprintf("#%d: silinmiş", id))
		case t.Status == TaskCompleted:
			problems = append(problems, fmt.Sprintf("#%d: tamamlanmış", id))
		case t.Owner != "" && t.Owner != agentID:
			problems = append(problems, fmt.Sprintf("#%d: başka ajana atanmış (%s)", id, t.Owner))
		default:
			if open := OpenBlockers(t, live); len(open) > 0 {
				problems = append(problems, fmt.Sprintf("#%d: açık engeli var (bekliyor: #%s)", id, joinIDs(open, ", #")))
			}
		}
	}
	if len(problems) > 0 {
		return TaskAssignment{}, &TaskAssignError{Problems: problems}
	}
	now := time.Now().Format(timeFormat)
	out := TaskAssignment{BoardID: boardID, AgentID: agentID}
	for _, id := range ids {
		t := byID[id]
		// A task the agent already holds is handed out again too: it only gets a
		// new stamp, so a release that belongs to the agent's earlier work
		// (releaseTx's cutoff) leaves it alone.
		if _, err := tx.ExecContext(ctx, `UPDATE session_tasks SET status = ?, owner = ?, updated_at = ? WHERE board_id = ? AND id = ?`,
			TaskInProgress, agentID, now, boardID, id); err != nil {
			return TaskAssignment{}, err
		}
		out.Changed = append(out.Changed, AssignedTask{ID: id, PrevStatus: t.Status, PrevOwner: t.Owner,
			PrevUpdatedAt: t.UpdatedAt.Format(timeFormat), WrittenAt: now})
		t.Status, t.Owner = TaskInProgress, agentID
		t.UpdatedAt, _ = time.Parse(timeFormat, now)
		out.Tasks = append(out.Tasks, t)
	}
	if err := tx.Commit(); err != nil {
		return TaskAssignment{}, err
	}
	return out, nil
}

func joinIDs(ids []int64, sep string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, sep)
}

// RevertAssignment undoes what AssignTasks wrote: each changed row goes back
// to its status and owner, but only if it still is as the assignment left it
// (same stamp, same owner, in progress). A row that changed in between is not
// touched.
func (s *Store) RevertAssignment(ctx context.Context, a TaskAssignment) error {
	if s.db == nil {
		return ErrClosed
	}
	if len(a.Changed) == 0 {
		return nil
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range a.Changed {
		if _, err := tx.ExecContext(ctx, `UPDATE session_tasks SET status = ?, owner = ?, updated_at = ?
			WHERE board_id = ? AND id = ? AND updated_at = ? AND owner = ? AND status = ?`,
			c.PrevStatus, c.PrevOwner, c.PrevUpdatedAt, a.BoardID, c.ID, c.WrittenAt, a.AgentID, TaskInProgress); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// WorkerBoard is a worker's view of its chat's board.
type WorkerBoard struct {
	BoardID string
	RoomID  string
	AgentID string
	Tasks   []Task
}

// WorkerBoardTasks is the board of the chat the worker of session sessionID
// was invited by (its tasks that are not deleted). The board is the room's, not
// anything the caller names; ErrNotWorker for a session that is no chat's
// worker.
func (s *Store) WorkerBoardTasks(ctx context.Context, sessionID string) (WorkerBoard, error) {
	if s.db == nil {
		return WorkerBoard{}, ErrClosed
	}
	w, err := resolveWorker(ctx, s.db, sessionID)
	if err != nil {
		return WorkerBoard{}, err
	}
	tasks, err := s.BoardTasks(ctx, w.BoardID)
	if err != nil {
		return WorkerBoard{}, err
	}
	return WorkerBoard{BoardID: w.BoardID, RoomID: w.RoomID, AgentID: w.AgentID, Tasks: tasks}, nil
}

// WorkerTaskUpdate is what a worker may change on one of its tasks: its
// status (pending hands the task back) and a note. The worker is the session's.
type WorkerTaskUpdate struct {
	SessionID string
	ID        int64
	Status    *string
	Note      *string
}

// WorkerUpdated is the task a worker changed and whose board it is. Claimed:
// the worker took a free task with this call.
type WorkerUpdated struct {
	BoardID string
	RoomID  string
	AgentID string
	Task    Task
	Claimed bool
}

// WorkerUpdateTask applies u as the worker of u.SessionID, or refuses it with
// nothing written: the worker must be in its open room, the task must be its
// own (owner == its agent id), the status one of pending, in_progress,
// completed, and the note one line of at most WorkerNoteMaxChars appended to
// the description (which keeps its own cap). pending also clears the owner.
//
// Self-claim (H6.2d): in_progress on a pending task with no owner takes it (owner
// = the worker) in the same write, when it has no open blocker and the worker
// holds no other in-progress task. The check and the write share the one
// transaction under taskMu, so of two workers claiming one task exactly one wins
// and the other reads the new owner in its refusal.
func (s *Store) WorkerUpdateTask(ctx context.Context, u WorkerTaskUpdate) (WorkerUpdated, error) {
	if s.db == nil {
		return WorkerUpdated{}, ErrClosed
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return WorkerUpdated{}, err
	}
	defer tx.Rollback()
	w, err := resolveWorker(ctx, tx, u.SessionID)
	if err != nil {
		return WorkerUpdated{}, err
	}
	if !w.Active {
		return WorkerUpdated{}, ErrWorkerInactive
	}
	if u.Status == nil && u.Note == nil {
		return WorkerUpdated{}, invalidTask("değişecek bir alan yok (status ya da note)")
	}
	if u.Status != nil {
		switch *u.Status {
		case TaskPending, TaskInProgress, TaskCompleted:
		case TaskDeleted:
			return WorkerUpdated{}, invalidTask("işçi görev silemez")
		default:
			return WorkerUpdated{}, invalidTask("bilinmeyen durum %q (pending, in_progress ya da completed)", *u.Status)
		}
	}
	var line string
	if u.Note != nil {
		note := strings.Join(strings.Fields(*u.Note), " ")
		if note == "" {
			return WorkerUpdated{}, invalidTask("note boş olamaz")
		}
		if err := checkTaskLength("note", note, WorkerNoteMaxChars); err != nil {
			return WorkerUpdated{}, err
		}
		line = "[" + w.AgentID + "] " + note
	}
	tasks, err := scanTasksTx(ctx, tx, `board_id = ? AND id = ? AND status != ?`, w.BoardID, u.ID, TaskDeleted)
	if err != nil {
		return WorkerUpdated{}, err
	}
	if len(tasks) == 0 {
		return WorkerUpdated{}, fmt.Errorf("%w: %d", ErrTaskNotFound, u.ID)
	}
	t := tasks[0]
	claimed := false
	if t.Owner != w.AgentID {
		wantsStart := u.Status != nil && *u.Status == TaskInProgress
		switch {
		case t.Owner == "" && t.Status == TaskInProgress:
			return WorkerUpdated{}, fmt.Errorf("%w: #%d sahipsiz ama sürüyor; sohbetin kendi işi, alınamaz", ErrTaskNotClaimable, u.ID)
		case t.Owner == "" && t.Status == TaskPending && wantsStart:
			if err := checkClaim(ctx, tx, w, t); err != nil {
				return WorkerUpdated{}, err
			}
			t.Owner = w.AgentID
			claimed = true
		default:
			who := "kimseye"
			if t.Owner != "" {
				who = "başkasına (" + t.Owner + ")"
			}
			return WorkerUpdated{}, fmt.Errorf("%w: #%d %s atanmış", ErrTaskNotYours, u.ID, who)
		}
	}
	if line != "" {
		if t.Description != "" {
			t.Description += "\n"
		}
		t.Description += line
		if n := utf8.RuneCountInString(t.Description); n > TaskDescriptionMaxChars {
			return WorkerUpdated{}, invalidTask("not eklenince açıklama %d karakteri aşar (en çok %d); daha kısa yaz ya da notu bırak", n, TaskDescriptionMaxChars)
		}
	}
	if u.Status != nil {
		t.Status = *u.Status
		if t.Status == TaskPending {
			t.Owner = ""
		}
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE session_tasks SET description = ?, status = ?, owner = ?, updated_at = ? WHERE board_id = ? AND id = ?`,
		t.Description, t.Status, t.Owner, now.Format(timeFormat), w.BoardID, t.ID); err != nil {
		return WorkerUpdated{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorkerUpdated{}, err
	}
	t.UpdatedAt = now
	return WorkerUpdated{BoardID: w.BoardID, RoomID: w.RoomID, AgentID: w.AgentID, Task: t, Claimed: claimed}, nil
}

// checkClaim says whether worker w may take the free pending task t: no open
// blocker, and no other task of its own in progress.
func checkClaim(ctx context.Context, tx *sql.Tx, w workerRef, t Task) error {
	board, err := scanTasksTx(ctx, tx, `board_id = ? AND status != ?`, w.BoardID, TaskDeleted)
	if err != nil {
		return err
	}
	if open := OpenBlockers(t, board); len(open) > 0 {
		return fmt.Errorf("%w: #%d açık engeli var (bekliyor: #%s); engeller bitince al", ErrTaskNotClaimable, t.ID, joinIDs(open, ", #"))
	}
	var held []int64
	for _, o := range board {
		if o.Owner == w.AgentID && o.Status == TaskInProgress && o.ID != t.ID {
			held = append(held, o.ID)
		}
	}
	if len(held) > 0 {
		return fmt.Errorf("%w: #%d alınamaz, üzerinde #%s sürüyor; önce onu bitir ya da pending yapıp panoya geri ver (aynı anda tek görev alınır)",
			ErrTaskNotClaimable, t.ID, joinIDs(held, ", #"))
	}
	return nil
}

// AgentTasks are the tasks of the chat's board that agentID of room roomID
// holds: the completed ones and the open ones (pending or in progress), by id.
// Both empty for an agent that has none, or in a room that is no chat's.
func (s *Store) AgentTasks(ctx context.Context, roomID, agentID string) (completed, open []int64, err error) {
	if s.db == nil {
		return nil, nil, ErrClosed
	}
	board, _, ok, err := workerRoomBoard(ctx, s.db, roomID, agentID)
	if err != nil || !ok {
		return nil, nil, err
	}
	tasks, err := s.BoardTasks(ctx, board)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range tasks {
		switch {
		case t.Owner != agentID:
		case t.Status == TaskCompleted:
			completed = append(completed, t.ID)
		case t.Open():
			open = append(open, t.ID)
		}
	}
	return completed, open, nil
}

// releaseTx gives back the in-progress tasks agentID of room roomID holds, in
// tx. Only a worker of a chat's sub-agent room has any; for every other room
// and agent it does nothing (BoardID stays empty).
//
// before binds the release to the work it belongs to: when set (the moment the
// turn it speaks for ended) only a task last written strictly before it is
// given back. A later invite or resume stamps its tasks after that moment, so
// a release that runs late leaves them alone; a tie keeps the task (the safe
// side). A task has no turn or invite id and no column may be added, so the
// stamp is its identity. The zero time releases everything (left, room closed,
// start).
//
// What was given back is remembered (ReleasedTasks) while tx still holds the
// write lock, so two releases are recorded in the order they happened. An empty
// release says nothing about what the worker held: it neither makes nor
// replaces a record. Should the commit fail the tasks are still owned, and
// ReassignReleased skips what is not free.
func (s *Store) releaseTx(ctx context.Context, tx *sql.Tx, roomID, agentID string, before time.Time) (TaskRelease, error) {
	board, _, ok, err := workerRoomBoard(ctx, tx, roomID, agentID)
	if err != nil || !ok {
		return TaskRelease{}, err
	}
	held, err := scanTasksTx(ctx, tx, `board_id = ? AND owner = ? AND status = ?`, board, agentID, TaskInProgress)
	if err != nil {
		return TaskRelease{}, err
	}
	rel := TaskRelease{BoardID: board, RoomID: roomID, AgentID: agentID}
	now := time.Now().Format(timeFormat)
	for _, t := range held {
		if !before.IsZero() && !t.UpdatedAt.Before(before) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE session_tasks SET status = ?, owner = '', updated_at = ? WHERE board_id = ? AND id = ?`,
			TaskPending, now, board, t.ID); err != nil {
			return TaskRelease{}, err
		}
		rel.IDs = append(rel.IDs, t.ID)
	}
	if len(rel.IDs) > 0 {
		s.rememberRelease(roomID, agentID, rel.IDs)
	}
	return rel, nil
}

// releaseIfShared is releaseTx while the shared board is on.
func (s *Store) releaseIfShared(ctx context.Context, tx *sql.Tx, roomID, agentID string, before time.Time) (TaskRelease, error) {
	if !s.shared.on.Load() {
		return TaskRelease{}, nil
	}
	return s.releaseTx(ctx, tx, roomID, agentID, before)
}

// ReleaseWorkerTasks gives back the in-progress tasks of a worker explicitly:
// what the gateway does for a worker whose turn was stopped or failed without a
// result row, and at start. The ids released, none for an agent that is no
// chat's worker.
func (s *Store) ReleaseWorkerTasks(ctx context.Context, roomID, agentID string) ([]int64, error) {
	return s.ReleaseWorkerTasksBefore(ctx, roomID, agentID, time.Time{})
}

// ReleaseWorkerTasksBefore is ReleaseWorkerTasks for the work that ended at
// before: only tasks last written strictly before it are given back (see
// releaseTx). The zero time gives back everything.
func (s *Store) ReleaseWorkerTasksBefore(ctx context.Context, roomID, agentID string, before time.Time) ([]int64, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	s.taskMu.Lock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		s.taskMu.Unlock()
		return nil, err
	}
	rel, err := s.releaseTx(ctx, tx, roomID, agentID, before)
	if err == nil {
		err = tx.Commit()
	} else {
		_ = tx.Rollback()
	}
	s.taskMu.Unlock()
	if err != nil {
		return nil, err
	}
	s.afterRelease(ctx, rel)
	return rel.IDs, nil
}

// ReleaseWorkerTasksOfSession is ReleaseWorkerTasks for the worker a session
// is; ErrNotWorker when it is none.
func (s *Store) ReleaseWorkerTasksOfSession(ctx context.Context, sessionID string) ([]int64, error) {
	return s.ReleaseWorkerTasksOfSessionBefore(ctx, sessionID, time.Time{})
}

// ReleaseWorkerTasksOfSessionBefore is ReleaseWorkerTasksBefore for the worker
// a session is.
func (s *Store) ReleaseWorkerTasksOfSessionBefore(ctx context.Context, sessionID string, before time.Time) ([]int64, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	w, err := resolveWorker(ctx, s.db, sessionID)
	if err != nil {
		return nil, err
	}
	return s.ReleaseWorkerTasksBefore(ctx, w.RoomID, w.AgentID, before)
}

// ReassignOutcome is what ResumeAgent's reassignment did.
type ReassignOutcome struct {
	// Known: the release was recorded in this process. When false nothing was
	// reassigned, because which tasks the worker held cannot be told safely.
	Known    bool
	Assigned []int64
	// Skipped are recorded tasks that are no longer free (taken, done, deleted,
	// blocked), left alone.
	Skipped []int64
	// Assignment is the change, for RevertAssignment.
	Assignment TaskAssignment
}

// ReassignReleased hands a resumed worker back the tasks it gave back, the ones
// still free (pending, ownerless, not blocked); each is judged on its own. The
// record is used up; RestoreReleased puts it back if the resume fails after all.
func (s *Store) ReassignReleased(ctx context.Context, roomID, agentID string) (ReassignOutcome, error) {
	if s.db == nil {
		return ReassignOutcome{}, ErrClosed
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return ReassignOutcome{}, err
	}
	defer tx.Rollback()
	// Read and used up under the write lock, as releaseTx writes it.
	ids, known := s.ReleasedTasks(roomID, agentID)
	if !known {
		return ReassignOutcome{}, nil
	}
	out := ReassignOutcome{Known: true}
	board, _, ok, err := workerRoomBoard(ctx, tx, roomID, agentID)
	if err != nil || !ok {
		return out, err
	}
	all, err := scanTasksTx(ctx, tx, `board_id = ?`, board)
	if err != nil {
		return out, err
	}
	var live []Task
	byID := map[int64]Task{}
	for _, t := range all {
		byID[t.ID] = t
		if t.Status != TaskDeleted {
			live = append(live, t)
		}
	}
	now := time.Now().Format(timeFormat)
	out.Assignment = TaskAssignment{BoardID: board, AgentID: agentID}
	for _, id := range ids {
		t, found := byID[id]
		if !found || t.Status != TaskPending || t.Owner != "" || len(OpenBlockers(t, live)) > 0 {
			out.Skipped = append(out.Skipped, id)
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE session_tasks SET status = ?, owner = ?, updated_at = ? WHERE board_id = ? AND id = ?`,
			TaskInProgress, agentID, now, board, id); err != nil {
			return out, err
		}
		out.Assignment.Changed = append(out.Assignment.Changed, AssignedTask{ID: id, PrevStatus: t.Status, PrevOwner: t.Owner,
			PrevUpdatedAt: t.UpdatedAt.Format(timeFormat), WrittenAt: now})
		t.Status, t.Owner = TaskInProgress, agentID
		out.Assignment.Tasks = append(out.Assignment.Tasks, t)
		out.Assigned = append(out.Assigned, id)
	}
	s.forgetRelease(roomID, agentID)
	if err := tx.Commit(); err != nil {
		s.RestoreReleased(roomID, agentID, out)
		return ReassignOutcome{Known: true}, err
	}
	return out, nil
}

// StrandedWorker is a worker that holds in-progress tasks. Gone says it will
// not work on them: it left, its room is not open, or its result ended failed,
// interrupted or closed. A worker that is not Gone may still be stranded (its
// last turn died without a result row); only the session log can tell, which
// is the gateway's to read.
type StrandedWorker struct {
	RoomID    string
	AgentID   string
	SessionID string
	BoardID   string
	IDs       []int64
	Gone      bool
}

// StrandedWorkers lists the workers of chats' sub-agent rooms that hold
// in-progress tasks and are gone (StrandedWorker).
func (s *Store) StrandedWorkers(ctx context.Context) ([]StrandedWorker, error) {
	all, err := s.HoldingWorkers(ctx)
	if err != nil {
		return nil, err
	}
	var out []StrandedWorker
	for _, w := range all {
		if w.Gone {
			out = append(out, w)
		}
	}
	return out, nil
}

// HoldingWorkers lists every worker of a chat's sub-agent room that holds
// in-progress tasks, gone or not.
func (s *Store) HoldingWorkers(ctx context.Context) ([]StrandedWorker, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, p.agent_id, p.session_id, o.session_id, p.left_at IS NOT NULL, r.status, COALESCE(res.status, '')
		FROM rooms r
		JOIN room_participants p ON p.room_id = r.id AND p.agent_id <> r.created_by_agent_id
		JOIN room_participants o ON o.room_id = r.id AND o.agent_id = r.created_by_agent_id
		LEFT JOIN room_results res ON res.room_id = r.id AND res.agent_id = p.agent_id
		WHERE r.origin = ? AND r.kind = ?
		  AND EXISTS (SELECT 1 FROM session_tasks t WHERE t.board_id = o.session_id AND t.owner = p.agent_id AND t.status = ?)
		ORDER BY r.id, p.agent_id`, OriginChat, KindSubagent, TaskInProgress)
	if err != nil {
		return nil, err
	}
	var out []StrandedWorker
	for rows.Next() {
		var w StrandedWorker
		var left bool
		var roomStatus, resultStatus string
		if err := rows.Scan(&w.RoomID, &w.AgentID, &w.SessionID, &w.BoardID, &left, &roomStatus, &resultStatus); err != nil {
			rows.Close()
			return nil, err
		}
		w.Gone = left || roomStatus != StatusOpen || resultStatus == ResultFailed || resultStatus == ResultInterrupted || resultStatus == ResultClosed
		if w.SessionID == SessionIDFor(w.RoomID, w.AgentID) {
			out = append(out, w)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		held, err := s.heldTaskIDs(ctx, out[i].BoardID, out[i].AgentID)
		if err != nil {
			return nil, err
		}
		out[i].IDs = held
	}
	return out, nil
}

func (s *Store) heldTaskIDs(ctx context.Context, boardID, agentID string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM session_tasks WHERE board_id = ? AND owner = ? AND status = ? ORDER BY id`,
		boardID, agentID, TaskInProgress)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
