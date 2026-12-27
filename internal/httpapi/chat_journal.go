package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
	"amadeus/internal/turnregistry"
)

// journalIDPattern bounds conversation_id and client_message_id: they become
// primary-key parts and URL path segments.
var journalIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// textSnapshotEvery throttles how often a growing assistant message is turned
// into a snapshot row. Token deltas themselves are never journaled.
const textSnapshotEvery = 200 * time.Millisecond

// journalTypeNotice is the one-line notice item a reader shows as such (the
// transcript's fast_warning kind, chat-journal-read.ts): an account switch
// (H3.2c).
const journalTypeNotice = "fast_warning"

// journalTypeUserNotice is the stream event of the model's notice to the
// person (H7.3a, NotifyUser). Its journal item is the notice line above
// (journalTypeNotice) with the notice's own fields (notice_id, title, at), not
// a type of its own: the desktop's journal reader (chat-journal-read.ts)
// refuses a resumed turn holding an item type it does not know (its catch-up
// reports it unprojectable and writes nothing), so a reader from before the
// clients' slice shows the message as a notice line; notice_id tells a newer
// reader it is a notice to the person.
const journalTypeUserNotice = turnregistry.EventUserNotice

// ChatJournal is the shadow transcript writer. A nil *ChatJournal is the
// disabled state: every path below checks for it first, so with the flag off
// nothing is opened, queued or written and behaviour is unchanged.
type ChatJournal struct {
	J *chatjournal.Journal

	appendErrors atomic.Uint64
	lastLog      atomic.Int64 // unix nano of the last diagnostic line
}

// NewChatJournal wraps an opened journal.
func NewChatJournal(j *chatjournal.Journal) *ChatJournal {
	if j == nil {
		return nil
	}
	return &ChatJournal{J: j}
}

// AppendErrors counts rows the journal refused for a reason other than
// overflow (closed, read-only, invalid); overflow is in J.Stats().
func (c *ChatJournal) AppendErrors() uint64 { return c.appendErrors.Load() }

// fail counts an Append error. The shadow write must never affect the turn, so
// this is all that happens: a counter and a content-free log line at most every
// 10 seconds. ErrQueueFull is already counted (and made visible as a gap row)
// by the journal itself.
func (c *ChatJournal) fail(err error) {
	if err == nil || errors.Is(err, chatjournal.ErrQueueFull) {
		return
	}
	n := c.appendErrors.Add(1)
	now := time.Now().UnixNano()
	last := c.lastLog.Load()
	if now-last > int64(10*time.Second) && c.lastLog.CompareAndSwap(last, now) {
		log.Printf("chatjournal: %d append errors (latest: %v)", n, err)
	}
}

type callItem struct {
	n    int
	rev  int
	data chatjournal.ItemData
}

type textAcc struct {
	n        int
	rev      int
	typ      string
	buf      []byte
	trunc    bool
	lastEmit time.Time
	dirty    bool
}

// journalTurn records one turn. A nil *journalTurn is valid and does nothing.
// It is driven from a single place (the handler's onEvent, under its own
// mutex), but guards its state anyway.
type journalTurn struct {
	c       *ChatJournal
	session string
	turn    string
	fence   uint64

	mu        sync.Mutex
	next      int
	calls     map[string]*callItem
	approvals map[string]*callItem
	text      *textAcc
	think     *textAcc
	// attempt holds the text and thinking items streamed since the last
	// other event: one provider request's output, taken back when the native
	// loop sends that request again (provider_retry).
	attempt  []*textAcc
	doneEv   router.StreamEvent
	sawDone  bool
	errMsg   string
	sawErr   bool
	finished bool
}

// beginJournal starts recording a turn and queues its user_message. It returns
// nil (no recording) when the journal is off, the request carries no usable
// conversation_id, or it is a malformed id: a shadow write never rejects a chat.
func (d chatStreamDeps) beginJournal(body chatStreamRequest, turnID string) *journalTurn {
	c := d.journal
	if c == nil || !journalIDPattern.MatchString(body.ConversationID) {
		return nil
	}
	cmid := body.ClientMessageID
	if !journalIDPattern.MatchString(cmid) {
		cmid = ""
	}
	shown := body.Prompt
	if body.DisplayPrompt != "" {
		shown = body.DisplayPrompt
	}
	text, cut := chatjournal.Bound(shown, chatjournal.MaxUserBytes)
	t := &journalTurn{c: c, session: body.ConversationID, turn: turnID, fence: c.J.Fence(),
		calls: map[string]*callItem{}, approvals: map[string]*callItem{}}
	if body.compact() || body.goalTurn != nil || body.hookTurn != nil {
		// A compaction turn has no user message: the user typed nothing, and
		// the fixed instruction the CLI got is not part of the conversation.
		// Its compact item and terminal row are the whole turn. Neither has
		// a goal turn (H7.1b): its continue message is the gateway's, and the
		// turn opens with its one-line notice item instead.
		return t
	}
	data := chatjournal.UserMessageData{Text: text, SkillIDs: body.SkillIDs, Truncated: cut,
		AttachmentIDs: boundIDs(body.Attachments), RoomDeliveredSeq: body.RoomDeliveredSeq}
	if body.autoResumed {
		data.Input = json.RawMessage(chatResumeInputMarker)
	} else if body.wakeup != nil && body.wakeup.subagent {
		data.Input = json.RawMessage(subagentWakeInputMarker)
	} else if body.wakeup != nil {
		data.Input = json.RawMessage(chatWakeupInputMarker)
	}
	c.fail(c.J.Append(chatjournal.Entry{Session: t.session, Fence: t.fence, Kind: chatjournal.KindUserMessage, TurnID: turnID,
		ClientMessageID: cmid, Data: data}))
	return t
}

// Bounds for lists copied from a request or event into a row.
const (
	maxListedIDs   = 32
	maxListedBytes = 512
)

// boundIDs keeps a short, bounded copy of an id list.
func boundIDs(in []string) []string {
	if len(in) > maxListedIDs {
		in = in[:maxListedIDs]
	}
	var out []string
	for _, s := range in {
		s, _ = chatjournal.Bound(s, maxListedBytes)
		out = append(out, s)
	}
	return out
}

func (t *journalTurn) itemID(n int) string { return "turn:" + t.turn + ":" + strconv.Itoa(n) }

func (t *journalTurn) emit(n, rev int, d chatjournal.ItemData) {
	t.c.fail(t.c.J.Append(chatjournal.Entry{Session: t.session, Fence: t.fence, Kind: chatjournal.KindItem, TurnID: t.turn,
		ItemID: t.itemID(n), Revision: rev, Data: d}))
}

func (t *journalTurn) newItem(d chatjournal.ItemData) *callItem {
	t.next++
	c := &callItem{n: t.next, rev: 1, data: d}
	t.emit(c.n, c.rev, c.data)
	return c
}

// flushText turns an open accumulator into its final snapshot.
func (t *journalTurn) flushText(a **textAcc) {
	acc := *a
	if acc == nil {
		return
	}
	if acc.dirty {
		t.emitText(acc)
	}
	*a = nil
}

func (t *journalTurn) emitText(acc *textAcc) {
	acc.rev++
	acc.dirty = false
	acc.lastEmit = time.Now()
	t.emit(acc.n, acc.rev, chatjournal.ItemData{Type: acc.typ, Status: chatjournal.StatusCompleted, Text: string(acc.buf), Truncated: acc.trunc})
}

func (t *journalTurn) accumulate(a **textAcc, typ, delta string) {
	acc := *a
	if acc == nil {
		t.next++
		acc = &textAcc{n: t.next, typ: typ}
		*a = acc
		t.attempt = append(t.attempt, acc)
	}
	if room := chatjournal.MaxTextBytes - len(acc.buf); len(delta) > room {
		delta, _ = chatjournal.Bound(delta, room)
		acc.trunc = true
	}
	acc.buf = append(acc.buf, delta...)
	acc.dirty = true
	if time.Since(acc.lastEmit) >= textSnapshotEvery {
		t.emitText(acc)
	}
}

func (t *journalTurn) closeText() {
	t.flushText(&t.text)
	t.flushText(&t.think)
	t.attempt = nil
}

// dropAttempt takes back what a failed provider request streamed (H3.1f-2):
// the native loop sends the request again (provider_retry) and the next
// attempt streams its answer from the start. A text or thinking item already
// written gets a last revision marked canceled with no text, which readers
// leave out (chat-journal-read.ts); one never written is just forgotten.
func (t *journalTurn) dropAttempt() {
	for _, acc := range t.attempt {
		if acc.rev == 0 {
			continue
		}
		acc.rev++
		t.emit(acc.n, acc.rev, chatjournal.ItemData{Type: acc.typ, Status: chatjournal.StatusCanceled})
	}
	t.text, t.think, t.attempt = nil, nil, nil
}

// Event records one stream event. It never blocks and never returns an error.
func (t *journalTurn) Event(ev router.StreamEvent) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}
	switch ev.Type {
	case "text":
		t.flushText(&t.think)
		t.accumulate(&t.text, chatjournal.TypeText, ev.Delta)
	case "thinking":
		t.flushText(&t.text)
		t.accumulate(&t.think, chatjournal.TypeThinking, ev.Delta)
	case "provider_retry":
		t.dropAttempt()
	case "account_switch":
		// A native main chat's request moved to another account (H3.2c):
		// the notice line the live client shows (chat-core's fast_warning).
		// The failed request's output went with the provider_retry before it.
		t.dropAttempt()
		// The accounts and the reason go in the item's input too (L1), so a
		// reloaded desktop chat writes its own line with the accounts'
		// labels; msg stays for readers that do not know them.
		msg, _ := chatjournal.Bound(ev.Message, chatjournal.MaxNoteBytes)
		t.newItem(chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: msg,
			Input: accountSwitchInput(ev)})
	case "notice":
		// A one-line notice of the turn (H3.6h: the external connectors it
		// goes on without), the same item a reader shows as a notice line.
		t.closeText()
		msg, _ := chatjournal.Bound(ev.Message, chatjournal.MaxNoteBytes)
		t.newItem(chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: msg})
	case chatEventPlanMode:
		// The model entered plan mode (H5.1f, EnterPlanMode): the same notice
		// line, with its reason, so a reloaded chat shows it too. No item type
		// of its own: readers already show this one.
		t.closeText()
		msg, _ := chatjournal.Bound(planModeNotice(ev), chatjournal.MaxNoteBytes)
		t.newItem(chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: msg})
	case chatEventGoal, chatEventTasks:
		// The chat's goal changed (H7.1a), or its task list (H2.9f): its
		// notice line ("Hedef başladı: …", "Görev eklendi: #1 …"), the same
		// item type, so a reloaded chat shows it too. A goal event with no
		// message (the goal refreshed after a closing turn's tokens were
		// counted, tools.GoalChangeTokens) is the stream's only: no line.
		if ev.Type == chatEventGoal && ev.Message == "" {
			return
		}
		t.closeText()
		msg, _ := chatjournal.Bound(ev.Message, chatjournal.MaxNoteBytes)
		t.newItem(chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: msg})
	case journalTypeUserNotice:
		// The model's notice to the person (H7.3a): an item between the text
		// before and after it, so a reloaded chat shows it where it was; the
		// notice line's type with the notice's fields (journalTypeUserNotice).
		t.closeText()
		msg, _ := chatjournal.Bound(ev.Message, chatjournal.MaxNoteBytes)
		title, _ := chatjournal.Bound(ev.Title, chatjournal.MaxNoteBytes)
		id, _ := chatjournal.Bound(ev.NoticeID, maxListedBytes)
		d := chatjournal.ItemData{Type: journalTypeNotice, Status: chatjournal.StatusCompleted, Text: msg, Title: title, NoticeID: id}
		if ev.At != nil {
			d.At = ev.At.UTC().Format(time.RFC3339Nano)
		}
		t.newItem(d)
	case journalTypeUserFile:
		// Files handed to the person (H7.3c-1): an item where they came, as
		// the notice above (journalTypeUserFile).
		t.closeText()
		files := make([]chatjournal.ItemFile, 0, len(ev.Files))
		for _, f := range ev.Files {
			files = append(files, chatjournal.ItemFile{AttachmentID: f.AttachmentID, Name: f.Name, MIME: f.MIME, Size: f.Size})
		}
		t.newItem(journalUserFile(ev.NoticeID, ev.Caption, ev.At, files))
	case journalTypeUserArtifact:
		// A page shown to the person (H7.3d-1), the same way.
		t.closeText()
		t.newItem(journalUserArtifact(ev))
	case "tool_use":
		t.closeText()
		// Executors reuse buffers: keep a private copy, but only of what fits.
		in, cut := chatjournal.BoundJSON(ev.Input, chatjournal.MaxToolInputBytes)
		in = append(json.RawMessage(nil), in...)
		c := t.newItem(chatjournal.ItemData{Type: chatjournal.TypeToolCall, Status: chatjournal.StatusRunning,
			Tool: ev.Tool, CallID: ev.CallID, Input: in, Truncated: cut})
		if ev.CallID != "" {
			t.calls[ev.CallID] = c
		}
	case "tool_result":
		t.closeText()
		c := t.calls[ev.CallID]
		if c == nil {
			c = &callItem{data: chatjournal.ItemData{Type: chatjournal.TypeToolCall, Tool: ev.Tool, CallID: ev.CallID}}
			t.next++
			c.n = t.next
			if ev.CallID != "" {
				t.calls[ev.CallID] = c
			}
		}
		out, cut := chatjournal.Bound(ev.Output, chatjournal.MaxOutputBytes)
		c.data.Output, c.data.IsError, c.data.Code = out, ev.IsError, ev.Code
		c.data.Truncated = c.data.Truncated || cut
		c.data.Status = chatjournal.StatusCompleted
		if ev.IsError {
			c.data.Status = chatjournal.StatusError
		}
		c.rev++
		t.emit(c.n, c.rev, c.data)
	case "approval_request":
		t.closeText()
		sum, _ := chatjournal.Bound(ev.Summary, chatjournal.MaxNoteBytes)
		in, cut := chatjournal.BoundJSON(ev.Input, chatjournal.MaxToolInputBytes)
		in = append(json.RawMessage(nil), in...)
		var once *bool
		if ev.OnceOnly != nil {
			v := *ev.OnceOnly
			once = &v
		}
		c := t.newItem(chatjournal.ItemData{Type: chatjournal.TypeApproval, Status: chatjournal.StatusPending,
			ApprovalID: ev.ApprovalID, Tool: ev.Tool, Summary: sum, Risk: ev.Risk, CallID: ev.CallID,
			Input: in, Signatures: boundIDs(ev.Signatures), OnceOnly: once, Truncated: cut})
		if ev.ApprovalID != "" {
			t.approvals[ev.ApprovalID] = c
		}
	case "approval.decided", "approval_decided": // the stream says the dotted form; the underscore is kept for older callers
		if c := t.approvals[ev.ApprovalID]; c != nil {
			c.data.Status, c.data.Decision, c.data.Mode = chatjournal.StatusDecided, ev.Decision, ev.Mode
			c.rev++
			t.emit(c.n, c.rev, c.data)
		}
	case "error":
		t.closeText()
		msg, _ := chatjournal.Bound(ev.Message, chatjournal.MaxOutputBytes)
		d := chatjournal.ItemData{Type: chatjournal.TypeError, Status: chatjournal.StatusError, Message: msg, Code: ev.Code,
			ErrorClass: ev.ErrorClass, RetrySource: ev.RetrySource, LimitWindow: ev.LimitWindow, Account: ev.Account, Brand: ev.Brand}
		if ev.RetryAt.Year() > 1 {
			d.RetryAt = ev.RetryAt.UTC().Format(time.RFC3339)
		}
		if ev.HasFallback != nil {
			v := *ev.HasFallback
			d.HasFallback = &v
		}
		t.newItem(d)
		if ev.Terminal {
			t.sawErr, t.errMsg = true, msg
		}
	case "user_message":
		// The model started on a message given to the running turn: a user
		// row of this turn, after the text streamed before it.
		t.closeText()
		text, cut := chatjournal.Bound(ev.Delta, chatjournal.MaxUserBytes)
		id := ev.InputID
		if !journalIDPattern.MatchString(id) {
			id = ""
		}
		t.c.fail(t.c.J.Append(chatjournal.Entry{Session: t.session, Fence: t.fence, Kind: chatjournal.KindUserMessage, TurnID: t.turn,
			Data: chatjournal.UserMessageData{Text: text, Truncated: cut, MidTurn: true, InputID: id}}))
	case "done":
		t.closeText()
		t.doneEv, t.sawDone = ev, true
	case "session":
		t.newItem(chatjournal.ItemData{Type: "session", CLISessionID: ev.CLISessionID})
	case "compact":
		t.closeText()
		t.newItem(chatjournal.ItemData{Type: chatjournal.TypeCompact, Status: chatjournal.StatusCompleted,
			CompactTrigger: ev.CompactTrigger, PreTokens: ev.PreTokens, PostTokens: ev.PostTokens})
	case "waiting_account":
		t.closeText()
		t.newItem(chatjournal.ItemData{Type: "waiting_account", Status: chatjournal.StatusPending, Brand: ev.Brand,
			RetryAt: ev.RetryAt.UTC().Format(time.RFC3339)})
	case "image_generation":
		t.closeText()
		d := chatjournal.ItemData{Type: "image_generation", Status: ev.Status}
		if ev.Attachment != nil {
			d.AttachmentID, d.AttachmentName, d.AttachmentMIME = ev.Attachment.ID, ev.Attachment.Name, ev.Attachment.MIME
		}
		t.newItem(d)
	}
}

// Finish writes the terminal row. Pending text snapshots go out first, and the
// terminal row makes the writer commit at once, so the journal reflects the end
// of the turn without waiting for a batch window.
func (t *journalTurn) Finish(ctx context.Context, err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}
	t.finished = true
	t.closeText()

	reason := chatjournal.TermDone
	var msg string
	var abort *chatTurnAbortError
	switch cause := turnbudget.Error(ctx); {
	case errors.Is(cause, turnbudget.ErrTimeout):
		reason = chatjournal.TermTimeout
	case errors.As(err, &abort) || errors.As(context.Cause(ctx), &abort):
		// An internal error the gateway cancelled the turn on (a failed bind)
		// is a failure, not the person's stop (H7.1d-2 fix 2).
		reason, msg = chatjournal.TermError, t.errMsg
		if msg == "" {
			msg, _ = chatjournal.Bound(abort.Error(), chatjournal.MaxOutputBytes)
		}
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		reason = chatjournal.TermStopped
	case err != nil || t.sawErr:
		reason, msg = chatjournal.TermError, t.errMsg
	}
	d := chatjournal.TerminalData{Reason: reason, Message: msg}
	if t.sawDone {
		d.InputTokens, d.OutputTokens, d.CostUSD = t.doneEv.InputTokens, t.doneEv.OutputTokens, t.doneEv.CostUSD
		d.CLISessionID, d.FastModeState, d.FastModeDisabledReason = t.doneEv.CLISessionID, t.doneEv.FastModeState, t.doneEv.FastModeDisabledReason
		d.ContextTokens, d.ContextWindow = t.doneEv.ContextTokens, t.doneEv.ContextWindow
		d.ContextBreakdown = journalContextBreakdown(t.doneEv.ContextBreakdown)
	}
	t.c.fail(t.c.J.Append(chatjournal.Entry{Session: t.session, Fence: t.fence, Kind: chatjournal.KindTerminal, TurnID: t.turn, Data: d}))
}

// journalContextBreakdown is done's breakdown as stored JSON. One that would
// outgrow its row share has its detail lists trimmed from the end (memory
// files first, then MCP servers) rather than being dropped, so a reloaded chat
// still shows the fill. Categories are never trimmed: a partial set would
// misstate the fill. Only a breakdown that does not encode, or whose
// categories alone do not fit, is left out.
// accountSwitchInput is an account_switch notice's input: the accounts (ids,
// as the event carries them) and why; nil when the event names none.
func accountSwitchInput(ev router.StreamEvent) json.RawMessage {
	if ev.FromAccount == "" && ev.ToAccount == "" && ev.ErrorClass == "" {
		return nil
	}
	data, err := json.Marshal(struct {
		FromAccount string `json:"from_account,omitempty"`
		ToAccount   string `json:"to_account,omitempty"`
		ErrorClass  string `json:"error_class,omitempty"`
	}{ev.FromAccount, ev.ToAccount, ev.ErrorClass})
	if err != nil {
		return nil
	}
	return data
}

func journalContextBreakdown(b *router.ContextBreakdown) json.RawMessage {
	if b == nil {
		return nil
	}
	trimmed := *b
	for {
		data, err := json.Marshal(&trimmed)
		if err != nil {
			return nil
		}
		if len(data) <= chatjournal.MaxContextBreakdownBytes {
			return data
		}
		switch {
		case len(trimmed.MemoryFiles) > 0:
			trimmed.MemoryFiles = trimmed.MemoryFiles[:len(trimmed.MemoryFiles)-1]
		case len(trimmed.MCPServers) > 0:
			trimmed.MCPServers = trimmed.MCPServers[:len(trimmed.MCPServers)-1]
		default:
			return nil
		}
	}
}

// appendNotice writes a notice the chat got outside any turn of its own (a
// wakeup that was missed or cancelled) as a small turn of its own in the
// conversation: one item and its end, no user message, as a goal turn has none.
// It reports whether the journal took it; false for no journal, no usable
// conversation id or a journal that refused.
func (c *ChatJournal) appendNotice(conversationID, id string, ev router.StreamEvent) bool {
	if c == nil || c.J == nil || c.J.ReadOnly() || !journalIDPattern.MatchString(conversationID) {
		return false
	}
	turn := "notice:" + id
	if !journalIDPattern.MatchString(turn) {
		return false
	}
	t := &journalTurn{c: c, session: conversationID, turn: turn, fence: c.J.Fence(),
		calls: map[string]*callItem{}, approvals: map[string]*callItem{}}
	t.Event(ev)
	t.Finish(context.Background(), nil)
	return true
}
