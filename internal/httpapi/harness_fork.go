package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"amadeus/internal/harness"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/sessionlog"
)

// Branching a native session (H2.8d):
//
//	POST /v1/harness/sessions/{session_id}/fork  {"turn_id"?, "new_session_id"?}
//
// opens a new session whose conversation is the parent's up to and including
// a completed turn (the last one when turn_id is empty). The parent is not
// changed. The branch goes on with ordinary POST /v1/harness/turns under its
// own session id; nothing else carries over (session grants, read record,
// checkpoints, room membership, budget and turn counters, request log rows):
// those are keyed by session id and the branch starts with none.
//
// Only a native session can branch here: its conversation is the gateway's
// (conversation.Store). A CLI or bridge session's conversation is the CLI's.
//
// The branch's log starts with session.created carrying
// {"forked_from": {"session_id", "turn_id"}}. The parent's log gets nothing:
// the log accepts only known event types (sessionlog.validateEvent, also on
// replay), so a new type would make every older reader of the same database
// fail on the parent's events, and an existing type would be counted by the
// parent's projection. The link is kept on the branch's side, where it is
// written once and never changes.
//
// The copied messages lose their turn stamps (harness.ForkMessages), and the
// branch's log has none of the parent's turns: on a branch only the turns
// that ran on it, and its end, can be named.
//
// The parent is not locked while it is copied. The checks below refuse a
// parent with a turn queued, running or waiting for approval; a turn that
// starts right after them cannot tear the copy, because the conversation
// file is replaced atomically and the cut goes by the turns stamped on its
// messages (harness.ForkMessages), which a later turn does not move. Holding
// the parent's run lock instead would make a worker claiming its next turn
// in that moment spend one of its attempts.
//
// The conversation and the log are read at two moments, so they are read as
// one snapshot (readForkSnapshot): the log's state is taken before the
// conversation is loaded and again after the log is read, and the pair is
// used only when nothing moved in between.

const maxHarnessForkBody = 4 << 10

type harnessForkRequest struct {
	TurnID       string `json:"turn_id"`
	NewSessionID string `json:"new_session_id"`
}

type harnessForkOrigin struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id,omitempty"`
}

type harnessForkResponse struct {
	SessionID  string            `json:"session_id"`
	ForkedFrom harnessForkOrigin `json:"forked_from"`
	Messages   int               `json:"messages"`
}

// forkError is a refusal with the status and the short reason the client
// sees.
type forkError struct {
	status int
	msg    string
}

func (e *forkError) Error() string { return e.msg }

func refuseFork(status int, msg string) error { return &forkError{status: status, msg: msg} }

func handleHarnessFork(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if !deps.ready() {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	var body harnessForkRequest
	data, err := io.ReadAll(io.LimitReader(req.Body, maxHarnessForkBody+1))
	if err != nil || len(data) > maxHarnessForkBody {
		writeError(w, http.StatusBadRequest, "istek gövdesi okunamadı")
		return
	}
	if len(strings.TrimSpace(string(data))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "geçersiz JSON: "+err.Error())
			return
		}
	}
	res, err := deps.ForkSession(req.Context(), req.PathValue("session_id"), body.TurnID, body.NewSessionID)
	var refused *forkError
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, res)
	case errors.As(err, &refused):
		writeError(w, refused.status, refused.msg)
	default:
		log.Printf("httpapi: oturum dallanması: %v", err)
		writeError(w, http.StatusInternalServerError, "dal açılamadı")
	}
}

// forkHistory is what the session log says about a session's turns.
type forkHistory struct {
	// order is each started turn's position, by its first turn.started.
	order map[string]int
	// completed holds the turns that ended with turn.completed.
	completed map[string]bool
	// cli holds the completed turns whose turn.completed names the CLI's
	// own session (cli_session_id): a CLI or bridge turn, whose
	// conversation the CLI keeps, not the gateway.
	cli map[string]bool
	// latestCompleted is the turn of the newest turn.completed.
	latestCompleted string
	// compactedBy lists the turns that compacted the conversation.
	compactedBy []string
	// branch: the session is a branch (its session.created names
	// forked_from). Its log holds only its own turns, so the parent's turns
	// it carries cannot be named; only they and the end can.
	branch bool
}

func readForkHistory(ctx context.Context, events *sessionlog.Store, sessionID string) (forkHistory, error) {
	h := forkHistory{order: map[string]int{}, completed: map[string]bool{}, cli: map[string]bool{}}
	var after int64
	for {
		page, err := events.After(ctx, sessionID, after, 5000)
		if err != nil {
			return h, err
		}
		for _, e := range page {
			switch e.Type {
			case sessionlog.SessionCreated:
				var created struct {
					ForkedFrom *harnessForkOrigin `json:"forked_from"`
				}
				if json.Unmarshal(e.Payload, &created) == nil && created.ForkedFrom != nil {
					h.branch = true
				}
			case sessionlog.TurnStarted:
				if _, seen := h.order[e.TurnID]; !seen {
					h.order[e.TurnID] = len(h.order)
				}
			case sessionlog.TurnCompleted:
				h.completed[e.TurnID] = true
				h.latestCompleted = e.TurnID
				var done struct {
					CLISessionID string `json:"cli_session_id"`
				}
				if json.Unmarshal(e.Payload, &done) == nil && done.CLISessionID != "" {
					h.cli[e.TurnID] = true
				}
			case sessionlog.ContextCompacted:
				h.compactedBy = append(h.compactedBy, e.TurnID)
			}
			after = e.Seq
		}
		if len(page) < 5000 {
			return h, nil
		}
	}
}

// compactedAfter reports a turn after turnID that compacted the conversation
// and whose result was saved: it completed, or its messages are in the
// conversation (a native turn stopped by its turn limit saves the
// conversation and still ends with turn.failed). A compaction in a turn that
// saved nothing changed nothing.
func (h forkHistory) compactedAfter(turnID string, stamped map[string]bool) bool {
	at := h.order[turnID]
	for _, c := range h.compactedBy {
		if pos, ok := h.order[c]; ok && pos > at && (h.completed[c] || stamped[c]) {
			return true
		}
	}
	return false
}

// startedAfter reports a turn that started after turnID.
func (h forkHistory) startedAfter(turnID string) bool {
	at := h.order[turnID]
	for _, pos := range h.order {
		if pos > at {
			return true
		}
	}
	return false
}

// cliBefore reports a CLI or bridge turn before turnID.
func (h forkHistory) cliBefore(turnID string) bool {
	at := h.order[turnID]
	for id := range h.cli {
		if pos, ok := h.order[id]; ok && pos < at {
			return true
		}
	}
	return false
}

func stampedTurns(messages []harness.Message) map[string]bool {
	out := map[string]bool{}
	for _, m := range messages {
		if m.TurnID != "" {
			out[m.TurnID] = true
		}
	}
	return out
}

// cut decides what a branch of a session at turnID (its last completed turn
// when empty) starts from: the prefix of messages, the parent's turn it ends
// with, or a refusal.
//
// The log decides which turns count, never the conversation's tail: a native
// turn stopped by its turn limit saves the conversation and ends with
// turn.failed, and a turn whose conversation is saved is not completed until
// turn.completed is written after it. So the end of the conversation is cut
// back to the last completed turn, and messages of a later turn never reach a
// branch.
//
// The engine is chosen per turn (the request's agent and account), so one
// session can run native turns and then CLI or bridge turns. Those leave the
// native conversation as it was, stale. A branch is taken only where the
// native conversation is the session's history: at a turn stamped in it, with
// no CLI or bridge turn at or before it and every completed turn between the
// oldest one stamped in the prefix and it stamped too. CLI turns after the
// branch point do not matter: the prefix is what the native loop held at
// that turn, the same as a branch from any earlier turn.
func (h forkHistory) cut(messages []harness.Message, turnID string) ([]harness.Message, string, error) {
	if turnID == "" {
		turnID = h.latestCompleted
		if turnID == "" {
			return nil, "", refuseFork(http.StatusConflict, "oturumda tamamlanmış tur yok; dallanacak bir nokta yok")
		}
	} else {
		if _, started := h.order[turnID]; !started {
			if h.branch {
				return nil, "", refuseFork(http.StatusNotFound, "bu oturumda böyle bir tur yok; bu oturum bir dal: atasından taşıdığı turlar adıyla seçilemez, yalnız dalda koşmuş turlar ve son seçilebilir")
			}
			return nil, "", refuseFork(http.StatusNotFound, "bu oturumda böyle bir tur yok")
		}
		if !h.completed[turnID] {
			return nil, "", refuseFork(http.StatusConflict, "tur tamamlanmamış (sürüyor, kesildi ya da başarısız oldu); yalnız tamamlanmış turdan dallanılır")
		}
	}
	if h.cli[turnID] {
		return nil, "", refuseFork(http.StatusConflict, "tur CLI ya da bridge motoruyla koştu; konuşmasını CLI tutuyor, gateway'in native konuşmasında yok")
	}
	if h.cliBefore(turnID) {
		return nil, "", refuseFork(http.StatusConflict, "oturumda bu turdan önce CLI ya da bridge motoruyla koşmuş bir tur var; native konuşma o turu içermediği için dal eksik olurdu")
	}
	stamped := stampedTurns(messages)
	prefix, err := harness.ForkMessages(messages, turnID, h.order)
	if errors.Is(err, harness.ErrForkTurnNotInConversation) {
		switch {
		case h.compactedAfter(turnID, stamped):
			err = harness.ErrForkTurnCompacted
		case len(stamped) > 0:
			return nil, "", refuseFork(http.StatusConflict, "tur native konuşmada kayıtlı değil: konuşma bu tura göre bayat (tur başka bir motorla koşmuş olabilir) ya da tur, tur kimlikleri kaydedilmeden önce yazılmış")
		case turnID != h.latestCompleted:
			return nil, "", refuseFork(http.StatusConflict, "tur konuşmada işaretli değil (tur kimlikleri kaydedilmeden önceki konuşma); bu oturum yalnız sondan dallanabilir")
		case h.startedAfter(turnID):
			// A conversation saved before turns were stamped is the state
			// after some turn's save. Only when no turn started after the
			// last completed one is that turn known to be the saver: a later
			// one may have saved too (a turn-limit stop) or be between its
			// save and its turn.completed.
			return nil, "", refuseFork(http.StatusConflict, "konuşma tur kimlikleri kaydedilmeden önce yazılmış ve son tamamlanmış turdan sonra başka bir tur başlamış; konuşmanın sonunun tamamlanmış tura ait olduğu doğrulanamıyor")
		default:
			prefix, err = harness.ForkMessages(messages, "", nil)
		}
	}
	if err != nil {
		return nil, "", forkMessagesError(err)
	}
	if len(stamped) > 0 {
		if err := h.checkNoGap(messages[:len(prefix)], turnID); err != nil {
			return nil, "", err
		}
	}
	return prefix, turnID, nil
}

// checkNoGap refuses a prefix that skips a completed turn: one between the
// oldest turn stamped in prefix and turnID whose messages are not in it. Such
// a turn ran on another engine (a CLI or bridge turn the log does not mark as
// one), and the native conversation went on without it. Turns before the
// oldest stamp are out of reach: summarized by a compaction or saved before
// turns were stamped.
func (h forkHistory) checkNoGap(prefix []harness.Message, turnID string) error {
	in := stampedTurns(prefix)
	oldest := -1
	for id := range in {
		if pos, ok := h.order[id]; ok && (oldest < 0 || pos < oldest) {
			oldest = pos
		}
	}
	at := h.order[turnID]
	for id := range h.completed {
		if pos, ok := h.order[id]; ok && pos > oldest && pos < at && !in[id] {
			return refuseFork(http.StatusConflict, "native konuşma bu turdan önce tamamlanmış bir turu içermiyor (o tur başka bir motorla koşmuş); dal eksik olurdu")
		}
	}
	return nil
}

// ForkSession opens newSessionID (generated when empty) as a branch of
// sessionID at turnID (its last completed turn when empty). Refusals are
// *forkError. It is the gateway's branching primitive, independent of HTTP,
// so a later native main chat can branch through it too.
func (d *HarnessDeps) ForkSession(ctx context.Context, sessionID, turnID, newSessionID string) (harnessForkResponse, error) {
	var none harnessForkResponse
	sessionID, turnID, newSessionID = strings.TrimSpace(sessionID), strings.TrimSpace(turnID), strings.TrimSpace(newSessionID)
	if err := conversation.CheckSessionID(sessionID); err != nil {
		return none, refuseFork(http.StatusBadRequest, "geçersiz session_id")
	}
	if newSessionID == "" {
		newSessionID = "fork-" + sessionlog.NewID()
	} else if err := conversation.CheckSessionID(newSessionID); err != nil {
		return none, refuseFork(http.StatusBadRequest, "geçersiz new_session_id: yalnız harf, rakam, '.', '_' ve '-' kullanılabilir")
	}
	if newSessionID == sessionID {
		return none, refuseFork(http.StatusConflict, "new_session_id kullanımda")
	}

	// The new id is held for the whole fork: no turn can run under it (the
	// worker and the direct stream take the same lock) before its
	// conversation and its session.created are both written.
	if !d.startSession(newSessionID) {
		return none, refuseFork(http.StatusConflict, "new_session_id kullanımda")
	}
	defer d.finishSession(newSessionID)

	if err := d.checkForkIdle(ctx, sessionID); err != nil {
		return none, err
	}

	messages, history, err := d.readForkSnapshot(ctx, sessionID)
	if err != nil {
		return none, err
	}

	prefix, forkedTurn, err := history.cut(messages, turnID)
	if err != nil {
		return none, err
	}

	if err := d.checkForkTargetUnused(ctx, newSessionID); err != nil {
		return none, err
	}
	if err := d.Conversations.Create(newSessionID, prefix); err != nil {
		if errors.Is(err, conversation.ErrExists) {
			return none, refuseFork(http.StatusConflict, "new_session_id kullanımda")
		}
		return none, err
	}
	origin := harnessForkOrigin{SessionID: sessionID, TurnID: forkedTurn}
	if _, err := d.Events.Append(ctx, sessionlog.Event{
		SessionID: newSessionID, Type: sessionlog.SessionCreated, ActorKind: sessionlog.ActorServer,
		Payload: mustJSON(map[string]any{"forked_from": origin}),
	}); err != nil {
		// Without its session.created the branch would look like an
		// ordinary new session that happens to have a conversation.
		if removeErr := d.Conversations.Remove(newSessionID); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
		return none, err
	}
	return harnessForkResponse{SessionID: newSessionID, ForkedFrom: origin, Messages: len(prefix)}, nil
}

// forkSnapshotAttempts bounds how often readForkSnapshot reads again when
// the session moved under it.
const forkSnapshotAttempts = 3

// afterForkConversationLoad is a test seam: it runs between the load of the
// parent's conversation and the read of its log.
var afterForkConversationLoad func(sessionID string)

// forkLogState is what tells whether a session's log or queue moved: the
// seq of its newest event and its oldest queued or running command (its
// inbox seq, status and attempts).
type forkLogState struct {
	seq             int64
	commandSeq      int64
	commandStatus   string
	commandAttempts int
}

func (d *HarnessDeps) readForkLogState(ctx context.Context, sessionID string) (forkLogState, error) {
	var st forkLogState
	p, err := d.Events.ReadProjection(ctx, sessionID)
	switch {
	case err == nil:
		st.seq = p.LastSeq
	case !errors.Is(err, sessionlog.ErrNotFound):
		return st, err
	}
	item, active, err := d.Events.ActiveCommand(ctx, sessionID)
	if err != nil {
		return st, err
	}
	if active {
		st.commandSeq, st.commandStatus, st.commandAttempts = item.Seq, item.Status, item.Attempts
	}
	return st, nil
}

// readForkSnapshot reads the parent's conversation and its log as of one
// moment: the log's state before the conversation is loaded and after the
// log is read must be the same, or it reads again, a few times, and then
// refuses the session as busy.
//
// With the state unchanged, the log read is exactly the log at that state:
// an event and the projection's seq are written in one transaction and seqs
// only grow. The conversation, loaded inside the same span, is either the
// file as of that log or one a turn already started in that log saved since
// (the gateway saves a native conversation only inside a turn, between its
// turn.started and its terminal event, and neither of those happened in the
// span). The cut is safe for both: for that unfinished turn the log is
// ahead, its messages are past the last completed turn's stamp
// (harness.ForkMessages stops there); an unstamped conversation with it
// saved has its stamps and no stamp of the last completed turn, and one
// without it saved has a turn started after the last completed one: either
// is refused. What could not happen any more is a turn that started and
// completed between the two reads, named by the log as the last completed
// turn of a conversation that does not hold it.
func (d *HarnessDeps) readForkSnapshot(ctx context.Context, sessionID string) ([]harness.Message, forkHistory, error) {
	for attempt := 0; attempt < forkSnapshotAttempts; attempt++ {
		before, err := d.readForkLogState(ctx, sessionID)
		if err != nil {
			return nil, forkHistory{}, err
		}
		messages, err := d.Conversations.Load(sessionID)
		if errors.Is(err, conversation.ErrNotFound) {
			if _, projErr := d.Events.ReadProjection(ctx, sessionID); projErr == nil {
				return nil, forkHistory{}, refuseFork(http.StatusConflict, "oturumun kayıtlı native konuşması yok: konuşmayı CLI tutuyor (CLI ya da bridge motoru) ya da henüz tamamlanmış turu yok")
			} else if !errors.Is(projErr, sessionlog.ErrNotFound) {
				return nil, forkHistory{}, projErr
			}
			return nil, forkHistory{}, refuseFork(http.StatusNotFound, "oturum bulunamadı")
		}
		if err != nil {
			return nil, forkHistory{}, err
		}
		if afterForkConversationLoad != nil {
			afterForkConversationLoad(sessionID)
		}
		history, err := readForkHistory(ctx, d.Events, sessionID)
		if err != nil {
			return nil, forkHistory{}, err
		}
		after, err := d.readForkLogState(ctx, sessionID)
		if err != nil {
			return nil, forkHistory{}, err
		}
		if before == after {
			return messages, history, nil
		}
	}
	return nil, forkHistory{}, refuseFork(http.StatusConflict, "oturum meşgul: konuşma okunurken oturumda turlar ilerledi; biraz sonra yeniden dene")
}

// checkForkIdle refuses a session with a turn queued or running, or with an
// approval waiting: its saved conversation is about to change, and a branch
// taken now would not be the state the user sees once it settles.
func (d *HarnessDeps) checkForkIdle(ctx context.Context, sessionID string) error {
	approvalWaiting := refuseFork(http.StatusConflict, "oturumda onay bekleyen bir tur var; karar verildikten sonra yeniden dene")
	turnRunning := refuseFork(http.StatusConflict, "oturumda süren ya da sırada bekleyen bir tur var; bitince yeniden dene")
	if d.Pending != nil {
		if _, err := d.Pending.Load(sessionID); err == nil {
			return approvalWaiting
		} else if !errors.Is(err, pending.ErrNotFound) {
			return err
		}
	}
	for _, p := range d.Broker.Pending() {
		if p.SessionID == sessionID {
			return approvalWaiting
		}
	}
	d.runningMu.Lock()
	_, running := d.running[sessionID]
	d.runningMu.Unlock()
	if running {
		return turnRunning
	}
	if _, active, err := d.Events.ActiveCommand(ctx, sessionID); err != nil {
		return err
	} else if active {
		return turnRunning
	}
	p, err := d.Events.ReadProjection(ctx, sessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.PendingApprovals > 0 || p.Status == "waiting_approval" {
		return approvalWaiting
	}
	if p.Status == "running" {
		return turnRunning
	}
	return nil
}

// checkForkTargetUnused refuses a new id that already names a session: one
// with a conversation, events in the log or a command in the queue.
func (d *HarnessDeps) checkForkTargetUnused(ctx context.Context, sessionID string) error {
	used := refuseFork(http.StatusConflict, "new_session_id kullanımda")
	if _, err := d.Conversations.Load(sessionID); err == nil {
		return used
	} else if !errors.Is(err, conversation.ErrNotFound) {
		return err
	}
	if _, err := d.Events.ReadProjection(ctx, sessionID); err == nil {
		return used
	} else if !errors.Is(err, sessionlog.ErrNotFound) {
		return err
	}
	if _, active, err := d.Events.ActiveCommand(ctx, sessionID); err != nil {
		return err
	} else if active {
		return used
	}
	return nil
}

func forkMessagesError(err error) error {
	switch {
	case errors.Is(err, harness.ErrForkTurnCompacted):
		return refuseFork(http.StatusConflict, "tur, konuşmanın sıkıştırılıp özetlenen kısmında kaldı; iletileri artık konuşmada yok")
	case errors.Is(err, harness.ErrForkIncompleteToolCall):
		return refuseFork(http.StatusConflict, "konuşmanın bu noktasında sonucu olmayan bir araç çağrısı var; dallanılamaz")
	}
	return err
}
