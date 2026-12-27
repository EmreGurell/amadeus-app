package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// A sub-agent's structured result (H6.1a). The row belongs to one invite of one
// agent in one room: InviteAgent with a result_schema declares it, the agent's
// ReturnResult fills it in, and WaitAgent reads it. It lives in its own table,
// so an old database only gains a table and no existing row is touched.

// MessageTypeResult is the room message that announces a finished (or failed)
// result. It rides the same transcript and the same chat polling as an ordinary
// message, but it is not chat: it wakes nobody and is not "the last message".
const MessageTypeResult = "result"

// Result statuses. A pending row is the only one that can still change.
const (
	ResultPending = "pending"
	ResultOK      = "ok"
	ResultFailed  = "failed"
	// ResultInterrupted: the agent's turn was stopped (by the person or by the
	// agent that invited it). Closed for good; a new invite opens it again.
	ResultInterrupted = "interrupted"
	// ResultClosed: the inviting agent closed the agent (CloseAgent) before it
	// returned anything. Closed for good; a new invite opens it again.
	ResultClosed = "closed"
)

// MaxPartialBytes bounds the last output kept with a failed result.
const MaxPartialBytes = 16 << 10

var (
	// ErrResultNotDeclared: the agent was not invited with a result_schema.
	ErrResultNotDeclared = errors.New("room: this agent was not invited with a result_schema")
	// ErrResultClosed: the result was already returned or already failed.
	ErrResultClosed = errors.New("room: the result is already closed")
	// ErrResultSchemaDiffers: the same invite was repeated with another schema.
	ErrResultSchemaDiffers = errors.New("room: this invite was already made with a different result_schema")
	// ErrResultInviteRefReused: the same invite call came again with another
	// schema or task, which a replay never does.
	ErrResultInviteRefReused = errors.New("room: this invite call was already made with a different result_schema or task")
	// ErrResultNotStopped: a resume of a result that is still pending, that is
	// one a turn is (or is about to be) working on.
	ErrResultNotStopped = errors.New("room: the result is still pending, not interrupted or failed")
	// ErrResultPending: a new invite while the previous one has no result yet.
	ErrResultPending = errors.New("room: this agent has not returned the result of its previous invite yet; call WaitAgent for it first")
)

// Result is one declared sub-agent result.
type Result struct {
	RoomID  string
	AgentID string
	// Schema is the normalized (compact, sorted) JSON Schema.
	Schema string
	// TaskHash tells one invite from the next: the same hash is the same invite
	// repeated.
	TaskHash string
	Status   string
	// Value is the accepted result, set when Status is ResultOK.
	Value json.RawMessage
	// Error and Partial are set when Status is ResultFailed.
	Error   string
	Partial string
	// Invalid counts rejected ReturnResult calls; Reminders the "finish with
	// ReturnResult" turns the gateway has opened (at most one).
	Invalid   int
	Reminders int
	// InviteRef is the invite call that declared the row; the same call again
	// leaves it alone.
	InviteRef string
	// Attempt counts how often the same invite was resumed (ResumeAgent); 0 is
	// the first run. It keeps one invite's reminder keys apart.
	Attempt int
	// Collected (H6.1d) says the result reached the parent already (a WaitAgent
	// returned it) or was written off, so it wakes nobody. A new invite and a
	// resume start it false again; a row from before the column is true.
	Collected bool
	// Released says the gateway gave the result up as a wake and left it to the
	// client's delivery of pending room messages (a copy of its message is
	// there); it wakes nobody either.
	Released  bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ResultKey names one result of one invite attempt exactly, so a late write
// about an old attempt cannot touch a newer one.
type ResultKey struct {
	RoomID, AgentID, InviteRef string
	Attempt                    int
}

// Key is the row's ResultKey.
func (r Result) Key() ResultKey {
	return ResultKey{RoomID: r.RoomID, AgentID: r.AgentID, InviteRef: r.InviteRef, Attempt: r.Attempt}
}

const resultColumns = `room_id, agent_id, schema, task_hash, status, result, error, partial, invalid_count, reminders, invite_ref, attempt, created_at, updated_at, collected`

func scanResult(row rowScanner) (Result, error) {
	var r Result
	var value, createdAt, updatedAt string
	var collected int
	if err := row.Scan(&r.RoomID, &r.AgentID, &r.Schema, &r.TaskHash, &r.Status, &value, &r.Error, &r.Partial,
		&r.Invalid, &r.Reminders, &r.InviteRef, &r.Attempt, &createdAt, &updatedAt, &collected); err != nil {
		return Result{}, err
	}
	r.Collected, r.Released = collected == 1, collected == 2
	if value != "" {
		r.Value = json.RawMessage(value)
	}
	r.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	r.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
	return r, nil
}

// ResultsChanged returns a channel that is closed the next time any result
// changes. Take it BEFORE reading the state you wait on, so a change between
// the read and the wait cannot be missed.
func (s *Store) ResultsChanged() <-chan struct{} {
	s.resultMu.Lock()
	defer s.resultMu.Unlock()
	if s.resultCh == nil {
		s.resultCh = make(chan struct{})
	}
	return s.resultCh
}

func (s *Store) notifyResults() {
	s.resultMu.Lock()
	defer s.resultMu.Unlock()
	if s.resultCh != nil {
		close(s.resultCh)
		s.resultCh = nil
	}
}

// DeclareResult is DeclareResultFor under a fresh invite call id: always a new
// invite.
func (s *Store) DeclareResult(ctx context.Context, roomID, agentID, schema, taskHash string) error {
	return s.DeclareResultFor(ctx, roomID, agentID, schema, taskHash, NewID())
}

// DeclareResultFor records that agentID was invited into roomID by the call
// inviteRef, expecting a result of the given schema. The SAME call again (a
// replayed turn) changes nothing, however far the result has got, as long as it
// carries the same schema and task; with another schema or task it is an error.
// A different call is a new invite: while the last result is still pending it is
// refused unless it is the same job; once the last one is closed (ok, failed or
// interrupted) it starts a new result (one invite, one result), replacing the
// earlier one. inviteRef is required.
func (s *Store) DeclareResultFor(ctx context.Context, roomID, agentID, schema, taskHash, inviteRef string) error {
	if s.db == nil {
		return ErrClosed
	}
	if roomID == "" || agentID == "" || schema == "" || taskHash == "" || inviteRef == "" {
		return errors.New("room: declare result needs a room, an agent, a schema, a task hash and an invite ref")
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: declare result: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().Format(timeFormat)
	row, err := scanResult(tx.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM room_results WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `INSERT INTO room_results (`+resultColumns+`) VALUES (?, ?, ?, ?, ?, '', '', '', 0, 0, ?, 0, ?, ?, 0)`,
			roomID, agentID, schema, taskHash, ResultPending, inviteRef, now, now); err != nil {
			return fmt.Errorf("room: declare result: %w", err)
		}
	case err != nil:
		return fmt.Errorf("room: declare result: %w", err)
	case row.InviteRef == inviteRef:
		if row.Schema != schema || row.TaskHash != taskHash {
			return ErrResultInviteRefReused
		}
		return nil
	case row.Status == ResultPending:
		if row.TaskHash != taskHash {
			return ErrResultPending
		}
		if row.Schema != schema {
			return ErrResultSchemaDiffers
		}
		return nil
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE room_results SET schema = ?, task_hash = ?, status = ?, result = '', error = '', partial = '',
			invalid_count = 0, reminders = 0, attempt = 0, collected = 0, result_seq = 0, wake_tries = 0, invite_ref = ?, created_at = ?, updated_at = ? WHERE room_id = ? AND agent_id = ?`,
			schema, taskHash, ResultPending, inviteRef, now, now, roomID, agentID); err != nil {
			return fmt.Errorf("room: declare result: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("room: declare result: %w", err)
	}
	s.notifyResults()
	return nil
}

// ResultFor returns agentID's result row in roomID.
func (s *Store) ResultFor(ctx context.Context, roomID, agentID string) (Result, bool, error) {
	if s.db == nil {
		return Result{}, false, ErrClosed
	}
	r, err := scanResult(s.db.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM room_results WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, fmt.Errorf("room: result of %s in %s: %w", agentID, roomID, err)
	}
	return r, true, nil
}

// ResultsFor returns every declared result of roomID, oldest invite first.
func (s *Store) ResultsFor(ctx context.Context, roomID string) ([]Result, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+resultColumns+` FROM room_results WHERE room_id = ? ORDER BY created_at, agent_id`, roomID)
	if err != nil {
		return nil, fmt.Errorf("room: results of %s: %w", roomID, err)
	}
	defer rows.Close()
	var out []Result
	for rows.Next() {
		r, err := scanResult(rows)
		if err != nil {
			return nil, fmt.Errorf("room: results of %s: %w", roomID, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ResultForSession returns the result row of the participant whose own session
// is sessionID: how a sub-agent's turn finds out whether it owes a result.
func (s *Store) ResultForSession(ctx context.Context, sessionID string) (Result, bool, error) {
	if s.db == nil {
		return Result{}, false, ErrClosed
	}
	r, err := scanResult(s.db.QueryRowContext(ctx, `SELECT r.room_id, r.agent_id, r.schema, r.task_hash, r.status, r.result, r.error, r.partial,
		r.invalid_count, r.reminders, r.invite_ref, r.attempt, r.created_at, r.updated_at, r.collected
		FROM room_results r JOIN room_participants p ON p.room_id = r.room_id AND p.agent_id = r.agent_id
		WHERE p.session_id = ? ORDER BY r.updated_at DESC LIMIT 1`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, fmt.Errorf("room: result for session %s: %w", sessionID, err)
	}
	return r, true, nil
}

// ParticipantForSession returns the membership whose own session is sessionID.
func (s *Store) ParticipantForSession(ctx context.Context, sessionID string) (Participant, bool, error) {
	if s.db == nil {
		return Participant{}, false, ErrClosed
	}
	var roomID, agentID string
	err := s.db.QueryRowContext(ctx, `SELECT room_id, agent_id FROM room_participants WHERE session_id = ? ORDER BY joined_at DESC LIMIT 1`, sessionID).Scan(&roomID, &agentID)
	if errors.Is(err, sql.ErrNoRows) {
		return Participant{}, false, nil
	}
	if err != nil {
		return Participant{}, false, fmt.Errorf("room: participant for session %s: %w", sessionID, err)
	}
	return participant(ctx, s.db, roomID, agentID)
}

// TruncatePartial cuts s to MaxPartialBytes on a rune boundary.
func TruncatePartial(s string) string {
	if len(s) <= MaxPartialBytes {
		return s
	}
	cut := MaxPartialBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// pendingResult reads the row inside tx and says why it cannot change when it
// is not pending.
func pendingResult(ctx context.Context, tx *sql.Tx, roomID, agentID string) (Result, error) {
	row, err := scanResult(tx.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM room_results WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrResultNotDeclared
	}
	if err != nil {
		return Result{}, err
	}
	if row.Status != ResultPending {
		return Result{}, ErrResultClosed
	}
	return row, nil
}

// postResultMessage announces a result in the transcript; a closed room keeps
// the row's state but takes no new message.
func postResultMessage(ctx context.Context, tx *sql.Tx, roomID, agentID, content string) (Message, error) {
	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return Message{}, err
	}
	if status != StatusOpen {
		return Message{}, nil
	}
	seq, err := nextSeq(ctx, tx, roomID)
	if err != nil {
		return Message{}, err
	}
	now := time.Now()
	if err := insertMessage(ctx, tx, roomID, seq, agentID, MessageTypeResult, content, nil, "", now); err != nil {
		return Message{}, err
	}
	// The row knows its message, so the client's delivery can tell whose it is.
	if _, err := tx.ExecContext(ctx, `UPDATE room_results SET result_seq = ? WHERE room_id = ? AND agent_id = ?`, seq, roomID, agentID); err != nil {
		return Message{}, err
	}
	return Message{RoomID: roomID, Seq: seq, AgentID: agentID, Type: MessageTypeResult, Content: content, CreatedAt: now}, nil
}

// CompleteResult stores a validated result and announces it. The caller has
// already checked value against the schema.
func (s *Store) CompleteResult(ctx context.Context, roomID, agentID string, value json.RawMessage) (Message, error) {
	if s.db == nil {
		return Message{}, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Message{}, fmt.Errorf("room: complete result: %w", err)
	}
	defer tx.Rollback()
	if status, err := roomStatus(ctx, tx, roomID); err != nil {
		return Message{}, err
	} else if status != StatusOpen {
		return Message{}, fmt.Errorf("%w: %s (status=%s)", ErrRoomClosed, roomID, status)
	}
	if _, err := pendingResult(ctx, tx, roomID, agentID); err != nil {
		return Message{}, err
	}
	compact := string(value)
	if _, err := tx.ExecContext(ctx, `UPDATE room_results SET status = ?, result = ?, updated_at = ? WHERE room_id = ? AND agent_id = ?`,
		ResultOK, compact, time.Now().Format(timeFormat), roomID, agentID); err != nil {
		return Message{}, fmt.Errorf("room: complete result: %w", err)
	}
	msg, err := postResultMessage(ctx, tx, roomID, agentID, "Sonuç verildi\n"+compact)
	if err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, fmt.Errorf("room: complete result: %w", err)
	}
	s.notifyResults()
	return msg, nil
}

// closeResult closes a pending row as failed or interrupted inside tx.
func closeResult(ctx context.Context, tx *sql.Tx, roomID, agentID, status, errText, partial string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE room_results SET status = ?, error = ?, partial = ?, updated_at = ? WHERE room_id = ? AND agent_id = ?`,
		status, errText, TruncatePartial(partial), time.Now().Format(timeFormat), roomID, agentID); err != nil {
		return err
	}
	_, err := postResultMessage(ctx, tx, roomID, agentID, "Sonuç alınamadı: "+firstLine(errText))
	return err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if runes := []rune(line); len(runes) > 200 {
		return string(runes[:199]) + "…"
	}
	return line
}

// RejectResult counts one invalid ReturnResult call. At maxInvalid the result
// fails with errText and the last object given as its partial. It reports
// whether that happened and how many calls have been rejected so far.
func (s *Store) RejectResult(ctx context.Context, roomID, agentID, partial, errText string, maxInvalid int) (failed bool, count int, err error) {
	if s.db == nil {
		return false, 0, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("room: reject result: %w", err)
	}
	defer tx.Rollback()
	var released TaskRelease
	row, err := pendingResult(ctx, tx, roomID, agentID)
	if err != nil {
		return false, 0, err
	}
	count = row.Invalid + 1
	if _, err := tx.ExecContext(ctx, `UPDATE room_results SET invalid_count = ?, updated_at = ? WHERE room_id = ? AND agent_id = ?`,
		count, time.Now().Format(timeFormat), roomID, agentID); err != nil {
		return false, 0, fmt.Errorf("room: reject result: %w", err)
	}
	if count >= maxInvalid {
		if err := closeResult(ctx, tx, roomID, agentID, ResultFailed, errText, partial); err != nil {
			return false, 0, fmt.Errorf("room: reject result: %w", err)
		}
		failed = true
		if released, err = s.releaseIfShared(ctx, tx, roomID, agentID, time.Time{}); err != nil {
			return false, 0, fmt.Errorf("room: reject result: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, 0, fmt.Errorf("room: reject result: %w", err)
	}
	s.afterRelease(ctx, released)
	if failed {
		s.notifyResults()
	}
	return failed, count, nil
}

// FailResult closes a still-pending result as failed. It reports whether it
// changed anything: a result that is already closed stays as it is.
func (s *Store) FailResult(ctx context.Context, roomID, agentID, errText, partial string) (bool, error) {
	return s.CloseResult(ctx, roomID, agentID, ResultFailed, errText, partial)
}

// CloseResult closes a still-pending result as ResultFailed, ResultInterrupted or
// ResultClosed (errText says why, partial is the agent's last output). It reports whether it
// changed anything: a closed or undeclared result stays as it is.
func (s *Store) CloseResult(ctx context.Context, roomID, agentID, status, errText, partial string) (bool, error) {
	return s.CloseResultAt(ctx, roomID, agentID, status, errText, partial, time.Time{})
}

// CloseResultAt is CloseResult for a turn that ended at endedAt: the tasks the
// worker gives back with it are only the ones last written before that moment
// (releaseTx), so a close that runs late cannot take what a later invite or
// resume handed out. For the same reason a result declared or resumed after
// endedAt is not this turn's and stays pending. The zero time closes and gives
// back everything.
func (s *Store) CloseResultAt(ctx context.Context, roomID, agentID, status, errText, partial string, endedAt time.Time) (bool, error) {
	if s.db == nil {
		return false, ErrClosed
	}
	if status != ResultFailed && status != ResultInterrupted && status != ResultClosed {
		return false, fmt.Errorf("room: a result cannot be closed as %q", status)
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, fmt.Errorf("room: close result: %w", err)
	}
	defer tx.Rollback()
	row, err := pendingResult(ctx, tx, roomID, agentID)
	if err != nil {
		if errors.Is(err, ErrResultClosed) || errors.Is(err, ErrResultNotDeclared) {
			return false, nil
		}
		return false, err
	}
	// updated_at of an untouched pending row is when it was declared or resumed.
	// A rejected try or a claimed reminder moves it too, but leaves its count.
	if untouched := row.Invalid == 0 && row.Reminders == 0; untouched && !endedAt.IsZero() && row.UpdatedAt.After(endedAt) {
		return false, nil
	}
	if err := closeResult(ctx, tx, roomID, agentID, status, errText, partial); err != nil {
		return false, fmt.Errorf("room: close result: %w", err)
	}
	// A worker whose result ended up gives its in-progress tasks back (shared board only).
	released, err := s.releaseIfShared(ctx, tx, roomID, agentID, endedAt)
	if err != nil {
		return false, fmt.Errorf("room: close result: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("room: close result: %w", err)
	}
	s.afterRelease(ctx, released)
	s.notifyResults()
	return true, nil
}

// ResumeResult reopens a stopped result for the same invite: an interrupted or
// failed row becomes pending again
// under the same invite_ref, schema and task, with its attempt counter raised,
// its correction and reminder allowances renewed and the old error and partial
// cleared. It is the claim of a resume: of any number of callers only the one
// that finds the row stopped reopens it, the rest get ErrResultNotStopped. An
// accepted or closed result cannot be resumed (ErrResultClosed).
func (s *Store) ResumeResult(ctx context.Context, roomID, agentID string) (Result, error) {
	if s.db == nil {
		return Result{}, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("room: resume result: %w", err)
	}
	defer tx.Rollback()
	row, err := scanResult(tx.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM room_results WHERE room_id = ? AND agent_id = ?`, roomID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrResultNotDeclared
	}
	if err != nil {
		return Result{}, fmt.Errorf("room: resume result: %w", err)
	}
	switch row.Status {
	case ResultFailed, ResultInterrupted:
	case ResultPending:
		return Result{}, ErrResultNotStopped
	default:
		return Result{}, ErrResultClosed
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE room_results SET status = ?, result = '', error = '', partial = '',
		invalid_count = 0, reminders = 0, attempt = attempt + 1, collected = 0, result_seq = 0, wake_tries = 0, updated_at = ? WHERE room_id = ? AND agent_id = ?`,
		ResultPending, now.Format(timeFormat), roomID, agentID); err != nil {
		return Result{}, fmt.Errorf("room: resume result: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Result{}, fmt.Errorf("room: resume result: %w", err)
	}
	row.Status, row.Value, row.Error, row.Partial = ResultPending, nil, "", ""
	row.Invalid, row.Reminders, row.Attempt, row.Collected, row.Released = 0, 0, row.Attempt+1, false, false
	row.UpdatedAt = now
	s.notifyResults()
	return row, nil
}

// Reminder states (the reminders column). The reminder turn is queued between
// the two writes, and the queue is another database, so a crash can land
// between them: ReminderClaimed says "decided, maybe not queued yet" and the
// recovery path (which queues under a fixed key) settles it.
const (
	ReminderNone    = 0
	ReminderClaimed = 1
	ReminderSent    = 2
)

// ClaimReminder takes the one "finish with ReturnResult" turn a result is
// allowed: none -> claimed. It is atomic and durable: of any number of callers,
// across a restart, exactly one gets true, and only while the result is pending.
func (s *Store) ClaimReminder(ctx context.Context, roomID, agentID string) (bool, error) {
	return s.moveReminder(ctx, roomID, agentID, ReminderNone, ReminderClaimed)
}

// MarkReminderSent records that the reminder turn is in the queue: claimed ->
// sent. False when the row was not in the claimed state.
func (s *Store) MarkReminderSent(ctx context.Context, roomID, agentID string) (bool, error) {
	return s.moveReminder(ctx, roomID, agentID, ReminderClaimed, ReminderSent)
}

func (s *Store) moveReminder(ctx context.Context, roomID, agentID string, from, to int) (bool, error) {
	if s.db == nil {
		return false, ErrClosed
	}
	res, err := s.db.ExecContext(ctx, `UPDATE room_results SET reminders = ?, updated_at = ?
		WHERE room_id = ? AND agent_id = ? AND status = ? AND reminders = ?`,
		to, time.Now().Format(timeFormat), roomID, agentID, ResultPending, from)
	if err != nil {
		return false, fmt.Errorf("room: reminder %d -> %d: %w", from, to, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// PendingResults lists every result still waiting, whatever its room: what a
// restart walks to settle results whose turn ended while the gateway was down.
func (s *Store) PendingResults(ctx context.Context) ([]Result, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+resultColumns+` FROM room_results WHERE status = ? ORDER BY created_at, room_id, agent_id`, ResultPending)
	if err != nil {
		return nil, fmt.Errorf("room: pending results: %w", err)
	}
	defer rows.Close()
	var out []Result
	for rows.Next() {
		r, err := scanResult(rows)
		if err != nil {
			return nil, fmt.Errorf("room: pending results: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
