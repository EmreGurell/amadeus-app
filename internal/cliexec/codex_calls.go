package cliexec

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"amadeus/internal/router"
)

// A bridged tool call waiting on a person can be dropped by Codex while its
// process and the MCP connection stay up: its own tool timeout, or the model
// terminating the code-mode cell the call runs in. Neither reaches the MCP
// server, and `codex exec --json` gives a finished call another id and a
// terminated one no event at all. The rollout shows both (codex 0.160.1, read
// in source and seen live), under the ids the tools/call request carried:
//
//   - a finished call is an item_completed of an McpToolCall, its id _meta.callId;
//   - a cell is a custom_tool_call "exec" (its id _meta.itemId) whose output
//     says "Script running with cell ID N" once it yields; it is terminated by
//     a "wait" call with that cell_id and terminate=true, whose output says
//     "Script terminated". A cell that runs out by itself, with calls it
//     never awaited, drops those the same way: the output of its exec or wait
//     says "Script completed" or "Script failed" (codex cancels them and only
//     then reports the cell). The call's arguments are structured; the outputs
//     are text only, and only their first line, which codex writes itself, is
//     read.
//
// A yield alone ends nothing: the model can come back with wait. Anything not
// recognized is ignored, so an unknown format leaves the turn as it was
// without the watch: the connection closing withdraws.
//
// A withdrawal must come before the call's result is published, so a result on
// stdout waits (briefly) for its record. When the record does not come in time
// that order is lost, and for the rest of the turn the watch steps back as far
// as it takes to never withdraw after the result:
//
//   - finished-call records withdraw nothing any more;
//   - an ended cell still withdraws, but never a call that was already waiting
//     when a result went out unmatched (Unordered). A dropped call itself has
//     no result to be late for; but another call of the same cell may, and the
//     cell's end would withdraw that one too. Nothing in the rollout tells the
//     two apart: its timestamps are the time of writing, and it is the writing
//     that was late.

const (
	codexExecTool = "exec"
	codexWaitTool = "wait"

	codexCellRunningPrefix    = "Script running with cell ID "
	codexCellTerminatedPrefix = "Script terminated\nWall time "
	codexCellCompletedPrefix  = "Script completed\nWall time "
	codexCellFailedPrefix     = "Script failed\nWall time "

	// codex queues the rollout line before it prints the stdout event, so the
	// two are normally milliseconds apart.
	codexCallSyncWait = 500 * time.Millisecond
	codexCallSyncPoll = 10 * time.Millisecond
	// codexCallFileWait is how long a turn may run before a rollout that was
	// not found is worth a line in the log.
	codexCallFileWait = 5 * time.Second

	maxCodexCallIDLen = 128
	// maxCodexCallsTracked bounds what one turn's rollout can make the
	// gateway remember; past it new cells are not followed.
	maxCodexCallsTracked = 1024
)

type codexCallRecord struct {
	Type    string `json:"type"`
	Payload struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		CallID    string          `json:"call_id"`
		Name      string          `json:"name"`
		Namespace string          `json:"namespace"`
		Arguments json.RawMessage `json:"arguments"`
		Output    json.RawMessage `json:"output"`
		ThreadID  string          `json:"thread_id"`
		Item      struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"item"`
	} `json:"payload"`
}

// codexCellWait is one wait call on a known cell, until its output shows.
type codexCellWait struct {
	cellID, itemID string
	terminate      bool
}

// codexCallRollout picks ended calls out of the rollout. It keeps ids only.
type codexCallRollout struct {
	watch  *router.CodexCallWatch
	reader *codexRolloutReader

	execs map[string]string        // exec call_id -> item id
	cells map[string]string        // cell id -> item id, once yielded
	waits map[string]codexCellWait // wait call_id

	threadSince time.Time

	// mu: the stdout side shares what is below. It is held while the
	// watch withdraws, so a result that may be published (report, giveUpOrder)
	// has no withdrawal still on its way. Nothing is logged under it: a result
	// must not wait for the log. A Locker so a test can put one in that
	// synctest sees a goroutine wait on.
	mu sync.Locker
	// Finished MCP calls: as stdout reported them and as the rollout has them.
	reported, recorded int
	syncOff            bool
	fileTrouble        string // why the file cannot be read now, if so
	warned             bool
}

func newCodexCallRollout(watch *router.CodexCallWatch) *codexCallRollout {
	calls := &codexCallRollout{watch: watch, mu: new(sync.Mutex)}
	calls.reset()
	return calls
}

func (c *codexCallRollout) reset() {
	c.execs = make(map[string]string)
	c.cells = make(map[string]string)
	c.waits = make(map[string]codexCellWait)
	c.threadSince = time.Time{}
}

// codexCallLineMarks: a line without one of these is none of ours and is not
// parsed (rollout lines can be large).
var codexCallLineMarks = [][]byte{[]byte(`"McpToolCall"`), []byte(`tool_call`), []byte(`function_call`)}

func (c *codexCallRollout) processLine(line []byte) {
	marked := false
	for _, mark := range codexCallLineMarks {
		if bytes.Contains(line, mark) {
			marked = true
			break
		}
	}
	var record codexCallRecord
	if !marked || json.Unmarshal(line, &record) != nil {
		return
	}
	payload := &record.Payload
	switch {
	case record.Type == "event_msg" && payload.Type == "item_completed":
		c.itemCompleted(payload.ThreadID, payload.Item.Type, payload.Item.ID, payload.Item.Status)
	case record.Type != "response_item" || payload.Namespace != "" || !codexCallID(payload.CallID):
		return
	case payload.Type == "custom_tool_call" && payload.Name == codexExecTool:
		if codexCallID(payload.ID) && len(c.execs) < maxCodexCallsTracked {
			c.execs[payload.CallID] = payload.ID
		}
	// An output with a name is text the script sent with notify(), not the
	// tool's own result.
	case payload.Type == "custom_tool_call_output" && payload.Name == "":
		c.execOutput(payload.CallID, payload.Output)
	case payload.Type == "function_call" && payload.Name == codexWaitTool:
		c.waitCall(payload.CallID, payload.Arguments)
	case payload.Type == "function_call_output":
		c.waitOutput(payload.CallID, payload.Output)
	}
}

// itemCompleted: only this thread's own records count. A rollout can hold
// another thread's (a branch carries its parent's).
func (c *codexCallRollout) itemCompleted(threadID, itemType, id, status string) {
	if itemType != "McpToolCall" || threadID != c.reader.threadID {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recorded++
	if c.syncOff {
		return
	}
	if (status == "completed" || status == "failed") && codexCallID(id) && c.watch.CallEnded != nil {
		c.watch.CallEnded(threadID, id)
	}
}

func (c *codexCallRollout) execOutput(callID string, output json.RawMessage) {
	itemID, ok := c.execs[callID]
	if !ok {
		return
	}
	delete(c.execs, callID)
	header := codexOutputHeader(output)
	if codexCellRanOut(header) {
		c.cellEnded(itemID)
		return
	}
	if cellID, ok := codexRunningCell(header); ok && len(c.cells) < maxCodexCallsTracked {
		c.cells[cellID] = itemID
	}
}

func (c *codexCallRollout) waitCall(callID string, arguments json.RawMessage) {
	var encoded string
	var args struct {
		CellID    string `json:"cell_id"`
		Terminate bool   `json:"terminate"`
	}
	if json.Unmarshal(arguments, &encoded) != nil || json.Unmarshal([]byte(encoded), &args) != nil {
		return
	}
	if itemID, ok := c.cells[args.CellID]; ok && len(c.waits) < maxCodexCallsTracked {
		c.waits[callID] = codexCellWait{cellID: args.CellID, itemID: itemID, terminate: args.Terminate}
	}
}

func (c *codexCallRollout) waitOutput(callID string, output json.RawMessage) {
	wait, ok := c.waits[callID]
	if !ok {
		return
	}
	delete(c.waits, callID)
	header := codexOutputHeader(output)
	if _, running := codexRunningCell(header); running {
		return
	}
	// Over either way; a later cell may reuse the id after a codex restart.
	if c.cells[wait.cellID] == wait.itemID {
		delete(c.cells, wait.cellID)
	}
	terminated := wait.terminate && strings.HasPrefix(header, codexCellTerminatedPrefix)
	// A wait on a cell codex does not know fails too; that says nothing about
	// the cell's calls.
	ranOut := codexCellRanOut(header) && !bytes.Contains(output, []byte("exec cell "+wait.cellID+" not found"))
	if terminated || ranOut {
		c.cellEnded(wait.itemID)
	}
}

func (c *codexCallRollout) cellEnded(itemID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.watch.CellEnded != nil {
		c.watch.CellEnded(c.reader.threadID, itemID)
	}
}

// report counts a finished call on stdout and reports whether its record is to
// be waited for: only while some call is waiting on a person, and only while
// the order still holds.
func (c *codexCallRollout) report() bool {
	awaiting := c.watch.Awaiting != nil && c.watch.Awaiting()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reported++
	if awaiting && c.syncOff {
		c.unorderedLocked()
	}
	return awaiting && !c.syncOff
}

// waitForRecord reports whether the rollout still lacks a call stdout has
// already reported and that could matter. A file that is missing or cannot be
// read lacks it like one that lags does.
func (c *codexCallRollout) waitForRecord() bool {
	c.mu.Lock()
	lacking := !c.syncOff && c.recorded < c.reported
	c.mu.Unlock()
	return lacking && c.watch.Awaiting != nil && c.watch.Awaiting()
}

// giveUpOrder ends the ordering against stdout for the rest of the turn: the
// record did not come in time, or before the turn was cancelled, and the result
// goes out without it. Whether it came is decided here, under the lock its
// withdrawal holds, and not by what ended the wait: a record that is there has
// been acted on, and the order still holds.
func (c *codexCallRollout) giveUpOrder(canceled bool) {
	logCodexCallTrouble(c.loseOrder(canceled))
}

// loseOrder is giveUpOrder without the log; it returns what to log, if anything.
func (c *codexCallRollout) loseOrder(canceled bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.recorded >= c.reported {
		return ""
	}
	c.syncOff = true
	c.unorderedLocked()
	if canceled {
		return "" // says nothing about the file
	}
	reason := c.fileTrouble
	if reason == "" {
		reason = "çağrı tamamlanma kaydı görülmedi"
	}
	return c.warnLocked(reason)
}

func (c *codexCallRollout) unorderedLocked() {
	if c.watch.Unordered != nil {
		c.watch.Unordered()
	}
}

func (c *codexCallRollout) checkFile(now time.Time) {
	if c.reader.threadID == "" {
		return
	}
	if c.threadSince.IsZero() {
		c.threadSince = now
	}
	logCodexCallTrouble(c.noteFile(now.Sub(c.threadSince) >= codexCallFileWait))
}

// noteFile keeps what is wrong with the file, and returns what to log of it, if
// anything. A file that is not there is worth that only when overdue.
func (c *codexCallRollout) noteFile(overdue bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fileTrouble = ""
	switch {
	case c.reader.readFailed:
		c.fileTrouble = "dosya okunamadı"
		return c.warnLocked(c.fileTrouble)
	case !c.reader.fileSeen:
		c.fileTrouble = "dosya bulunamadı"
		if overdue {
			return c.warnLocked(c.fileTrouble)
		}
	}
	return ""
}

// warnLocked returns reason for the caller to log once it has let go of mu, the
// first time in a turn, and nothing after that.
func (c *codexCallRollout) warnLocked(reason string) string {
	if c.warned {
		return ""
	}
	c.warned = true
	return reason
}

// logCodexCallTrouble logs reason, if any, without the path or any content. It
// does not wait for the log, which may be slow or stuck: neither a result nor
// the watcher may be held up by it. At most one line a turn gets here.
func logCodexCallTrouble(reason string) {
	if reason == "" {
		return
	}
	go log.Printf("cliexec: codex rollout izlenemiyor (%s); bırakılan çağrının onayı bağlantı kapanınca geri çekilir", reason)
}

// codexOutputHeader is the first text of a tool output, which is either a
// string or a list of content items. For exec and wait it is the header codex
// puts before whatever the script printed.
func codexOutputHeader(output json.RawMessage) string {
	var text string
	if json.Unmarshal(output, &text) == nil {
		return text
	}
	var items []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(output, &items) != nil || len(items) == 0 || items[0].Type != "input_text" {
		return ""
	}
	return items[0].Text
}

// codexCellRanOut: the cell is over, and codex cancelled what it still ran.
func codexCellRanOut(header string) bool {
	return strings.HasPrefix(header, codexCellCompletedPrefix) || strings.HasPrefix(header, codexCellFailedPrefix)
}

func codexRunningCell(header string) (string, bool) {
	rest, ok := strings.CutPrefix(header, codexCellRunningPrefix)
	if !ok {
		return "", false
	}
	cellID, _, ok := strings.Cut(rest, "\n")
	if !ok || !codexCallID(cellID) {
		return "", false
	}
	return cellID, true
}

func codexCallID(id string) bool {
	return len(id) <= maxCodexCallIDLen && safeCodexPathComponent(id)
}
