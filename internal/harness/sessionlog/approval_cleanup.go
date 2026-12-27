package sessionlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
)

const approvalCanceled = "canceled"

func isTerminalTurn(typ Type) bool {
	return typ == TurnCompleted || typ == TurnInterrupted || typ == TurnFailed
}

func isTerminalStatus(status string) bool {
	return status == "completed" || status == "interrupted" || status == "failed"
}

// Decisions precede the terminal event so even a paginated reader that stops
// at turn completion sees every closure. Both writes share the caller's tx.
func cancelTurnApprovals(ctx context.Context, tx *sql.Tx, terminal Event) error {
	rows, err := tx.QueryContext(ctx, `SELECT p.item_id FROM projection_pending_approvals p
		JOIN session_events a ON a.session_id = p.session_id AND a.item_id = p.item_id
		WHERE p.session_id = ? AND a.type = ? AND a.turn_id = ?
		AND a.seq = (SELECT MAX(seq) FROM session_events
			WHERE session_id = p.session_id AND item_id = p.item_id AND type = ?)
		ORDER BY a.seq`, terminal.SessionID, ApprovalAsked, terminal.TurnID, ApprovalAsked)
	if err != nil {
		return fmt.Errorf("sessionlog: find turn approvals: %w", err)
	}
	var events []Event
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		events = append(events, canceledApproval(terminal, id))
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return appendApprovalClosures(ctx, tx, events)
}

func canceledApproval(terminal Event, approvalID string) Event {
	payload, _ := json.Marshal(map[string]string{
		"decision": approvalCanceled, "reason": string(terminal.Type),
	})
	return normalizeEvent(Event{
		SessionID: terminal.SessionID, TurnID: terminal.TurnID, ItemID: approvalID,
		Type: ApprovalDecided, ActorKind: ActorServer,
		CausationEventID: terminal.EventID, CorrelationID: terminal.CorrelationID,
		Payload: payload, CreatedAt: terminal.CreatedAt,
	})
}

func appendApprovalClosures(ctx context.Context, tx *sql.Tx, events []Event) error {
	for i := range events {
		if err := appendEvent(ctx, tx, &events[i]); err != nil {
			return err
		}
		if err := applyProjection(ctx, tx, events[i]); err != nil {
			return err
		}
	}
	return nil
}

// RepairStaleApprovals only opens an existing database; preview uses SQLite's
// read-only mode and never migrates it. Run apply against a backup first.
func RepairStaleApprovals(ctx context.Context, path string, apply bool) ([]Event, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	mode := "ro"
	if apply {
		mode = "rw"
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	events, err := staleApprovalClosures(ctx, tx)
	if err != nil || !apply {
		return events, err
	}
	if err := appendApprovalClosures(ctx, tx, events); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return events, nil
}

func staleApprovalClosures(ctx context.Context, tx *sql.Tx) ([]Event, error) {
	// Match the approval's own terminal turn, even when the session has since
	// started another turn. An unrelated active/restartable approval stays open.
	rows, err := tx.QueryContext(ctx, `SELECT p.session_id, p.item_id, a.turn_id,
		t.event_id, t.type, t.correlation_id FROM projection_pending_approvals p
		JOIN session_events a ON a.session_id = p.session_id AND a.item_id = p.item_id
			AND a.type = ? AND a.seq = (SELECT MAX(seq) FROM session_events
				WHERE session_id = p.session_id AND item_id = p.item_id AND type = ?)
		JOIN session_events t ON t.session_id = a.session_id AND t.turn_id = a.turn_id
			AND t.seq = (SELECT MIN(seq) FROM session_events
				WHERE session_id = a.session_id AND turn_id = a.turn_id AND seq > a.seq
				AND type IN (?, ?, ?))
		ORDER BY p.session_id, a.seq`, ApprovalAsked, ApprovalAsked, TurnCompleted, TurnInterrupted, TurnFailed)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: find stale approvals: %w", err)
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var terminal Event
		var id string
		if err := rows.Scan(&terminal.SessionID, &id, &terminal.TurnID, &terminal.EventID,
			&terminal.Type, &terminal.CorrelationID); err != nil {
			return nil, err
		}
		events = append(events, canceledApproval(terminal, id))
	}
	return events, rows.Err()
}

// UnfinishedTurns uses durable starts: a later projection must not hide an old orphan.
func (s *Store) UnfinishedTurns(ctx context.Context) ([]TurnRef, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("sessionlog: store is closed")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.session_id, c.turn_id
        FROM session_events c WHERE c.type = ? AND c.turn_id != '' AND NOT EXISTS (
            SELECT 1 FROM session_events t WHERE t.session_id = c.session_id AND t.turn_id = c.turn_id
            AND t.type IN (?, ?, ?)) ORDER BY c.session_id, c.turn_id`, TurnStarted, TurnCompleted, TurnInterrupted, TurnFailed)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: list unfinished turns: %w", err)
	}
	defer rows.Close()
	var refs []TurnRef
	for rows.Next() {
		var ref TurnRef
		if err := rows.Scan(&ref.SessionID, &ref.TurnID); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}
