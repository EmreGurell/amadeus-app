package memoryreview

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"amadeus/internal/harness/memory"
)

// Record statuses. A record is written "pending" BEFORE the file is touched,
// so a crash in between is found and settled at the next start.
const (
	StatusPending = "pending"
	StatusApplied = "applied"
	StatusDropped = "dropped"
	StatusUndone  = "undone"
)

// Record is one change in changes.json. It holds the line the file had and
// the line it got, never the conversation or the quote that justified it.
type Record struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Layer  string    `json:"layer"`
	Key    string    `json:"key,omitempty"` // agent id or project id of the layer
	File   string    `json:"file"`
	Action string    `json:"action"`
	Old    string    `json:"old,omitempty"` // the line before (replace, remove), the lines (merge)
	New    string    `json:"new,omitempty"` // the line after (add, replace)
	// AgentID and ProjectID are the chat's, ChatID the chat.
	AgentID   string `json:"agent_id,omitempty"`
	ProjectID int    `json:"project_id,omitempty"`
	ChatID    string `json:"chat_id,omitempty"`
	Status    string `json:"status"`
	// Before and After are the file's digests around the write.
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

func (r Record) scope() memory.Scope {
	return memory.Scope{Layer: memory.Layer(r.Layer), Key: r.Key}
}

type changesBody struct {
	Records []Record `json:"records"`
}

// Changes is changes.json: read at first use, written whole after every
// change.
type Changes struct {
	dir string
	now func() time.Time

	// commitMu is held over every change of a memory file made here, a
	// review's write or an undo, from the last look at what allows it to the
	// settled record. So a second undo finds the first one's result, a review
	// sees an undo made while its model was answering, and turning the switch
	// off waits for a write under way (barrier). Taken before mu.
	commitMu sync.Mutex
	mu       sync.Mutex
	loaded   bool
	body     changesBody
}

func newChanges(dir string, now func() time.Time) *Changes {
	return &Changes{dir: dir, now: now}
}

func (c *Changes) load() error {
	if c.loaded {
		return nil
	}
	var body changesBody
	if _, err := readJSON(c.dir, changesFile, &body); err != nil {
		return err
	}
	c.body, c.loaded = body, true
	return nil
}

func (c *Changes) save() error {
	if len(c.body.Records) > MaxRecords {
		c.body.Records = append([]Record(nil), c.body.Records[len(c.body.Records)-MaxRecords:]...)
	}
	return writeJSONAtomic(c.dir, changesFile, c.body)
}

// barrier returns once no write that began before it is still under way.
func (c *Changes) barrier() {
	c.commitMu.Lock()
	defer c.commitMu.Unlock()
}

func newRecordID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "c" + hex.EncodeToString([]byte(time.Now().Format("150405.000000000")))
	}
	return hex.EncodeToString(b[:])
}

// begin writes rec as pending and returns its id. Nothing is applied if this
// fails.
func (c *Changes) begin(rec Record) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return "", err
	}
	rec.ID, rec.At, rec.Status = newRecordID(), c.now(), StatusPending
	c.body.Records = append(c.body.Records, rec)
	if err := c.save(); err != nil {
		c.body.Records = c.body.Records[:len(c.body.Records)-1]
		return "", err
	}
	return rec.ID, nil
}

// finish settles a record.
func (c *Changes) finish(id, status, before, after string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return err
	}
	for i := range c.body.Records {
		if c.body.Records[i].ID == id {
			c.body.Records[i].Status = status
			if before != "" || after != "" {
				c.body.Records[i].Before, c.body.Records[i].After = before, after
			}
			return c.save()
		}
	}
	return ErrNotFound
}

// list is the records the person sees, newest first: applied and undone.
func (c *Changes) list() ([]Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return nil, err
	}
	var out []Record
	for i := len(c.body.Records) - 1; i >= 0; i-- {
		if s := c.body.Records[i].Status; s == StatusApplied || s == StatusUndone {
			out = append(out, c.body.Records[i])
		}
	}
	return out, nil
}

func (c *Changes) get(id string) (Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return Record{}, err
	}
	for _, r := range c.body.Records {
		if r.ID == id {
			return r, nil
		}
	}
	return Record{}, ErrNotFound
}

// undoneTexts is the lines of the newest records that were undone, as
// foldText makes them: a proposal equal to one of them is the person's "no"
// coming back.
func (c *Changes) undoneTexts() (map[string]bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range c.body.Records {
		if r.Status == StatusUndone && (r.Action == string(memory.ActionAdd) || r.Action == string(memory.ActionReplace)) && r.New != "" {
			out[foldText(r.New)] = true
		}
		// A merge that was undone: the lines stay as they are.
		if r.Status == StatusUndone && r.Action == ActionMerge {
			for _, l := range strings.Split(r.Old, "\n") {
				out[mergeKey(l)] = true
			}
		}
		// A move that was undone: the line stays in every chat.
		if r.Status == StatusUndone && r.Action == ActionMove {
			out[moveKey(r.Old)] = true
		}
		// A removal that was undone: the person wants the line kept.
		if r.Status == StatusUndone && r.Action == string(memory.ActionRemove) && r.Old != "" {
			out[removalKey(r.Old)] = true
		}
	}
	return out, nil
}

// removalKey is the undone set's key for a line that must not be removed
// again; the newline keeps it apart from every written line.
func removalKey(line string) string { return "\nremove\n" + foldText(line) }

// foldText is s without case and with its white space made single: how two
// texts are compared for "the same".
func foldText(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// reconcile settles the records a crash left pending by looking at the files:
// the change is there (applied) or it is not (dropped).
func (c *Changes) reconcile(store Memory) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(); err != nil {
		return err
	}
	changed := false
	var failed error
	for i := range c.body.Records {
		r := &c.body.Records[i]
		if r.Status != StatusPending {
			continue
		}
		content, err := store.ReadScope(r.scope(), memory.File(r.File))
		if err != nil {
			return err
		}
		n := lineCount(content, r.New)
		switch memory.Action(r.Action) {
		case memory.ActionAdd:
			r.Status = statusIf(n == 1)
		case memory.ActionReplace:
			r.Status = statusIf(n == 1 && lineCount(content, r.Old) == 0)
		case memory.ActionRemove:
			r.Status = statusIf(lineCount(content, r.Old) == 0)
		case ActionMove:
			gone := lineCount(content, r.Old) == 0
			if !gone {
				// Half way: the copy in the long-term memory is the move's. One
				// that cannot go now keeps the record pending for the next start.
				if err := store.Forget(r.scope(), r.Old); err != nil && !errors.Is(err, memory.ErrNoMatch) {
					failed = errors.Join(failed, err)
					continue
				}
			}
			r.Status = statusIf(gone)
		case ActionMerge:
			applied := n == 1
			for _, l := range strings.Split(r.Old, "\n") {
				applied = applied && lineCount(content, l) == 0
			}
			r.Status = statusIf(applied)
		default:
			r.Status = StatusDropped
		}
		changed = true
	}
	if !changed {
		return failed
	}
	return errors.Join(failed, c.save())
}

func statusIf(applied bool) string {
	if applied {
		return StatusApplied
	}
	return StatusDropped
}

// lineCount is how many lines of content are exactly line.
func lineCount(content, line string) int {
	if line == "" {
		return 0
	}
	n := 0
	for _, l := range strings.Split(content, "\n") {
		if strings.TrimRight(l, "\r") == line {
			n++
		}
	}
	return n
}

// Memory is the store as the review uses it; *memory.Store is one.
type Memory interface {
	ReadScope(memory.Scope, memory.File) (string, error)
	ApplyIn(memory.View, memory.Layer, memory.File, memory.Edit) (memory.Change, error)
	Apply(memory.Scope, memory.File, memory.Edit) (memory.Change, error)
	Forget(memory.Scope, string) error
}

// Undo reverses one change with the inverse edit, under the store's lock: an
// add's line is removed, a replace's new line turned back into the old one, a
// remove's old line put back at the end. The line the change wrote must still
// be in the file, exactly and once; otherwise ErrChanged. Undoing twice is
// harmless.
func (c *Changes) undo(store Memory, id string) error {
	c.commitMu.Lock()
	defer c.commitMu.Unlock()
	rec, err := c.get(id)
	if err != nil {
		return err
	}
	switch rec.Status {
	case StatusUndone:
		return nil
	case StatusApplied:
	default:
		return ErrNotFound
	}
	sc, file := rec.scope(), memory.File(rec.File)
	content, err := store.ReadScope(sc, file)
	if err != nil {
		return err
	}
	var edit memory.Edit
	switch memory.Action(rec.Action) {
	case memory.ActionAdd:
		if lineCount(content, rec.New) != 1 {
			return ErrChanged
		}
		edit = memory.Edit{Action: memory.ActionRemove, OldText: rec.New}
	case memory.ActionReplace:
		if lineCount(content, rec.New) != 1 {
			return ErrChanged
		}
		edit = memory.Edit{Action: memory.ActionReplace, OldText: rec.New, NewText: rec.Old}
	case memory.ActionRemove:
		switch lineCount(content, rec.Old) {
		case 0:
			edit = memory.Edit{Action: memory.ActionAdd, Content: rec.Old}
		case 1:
			// Someone put it back already: nothing to write.
			return c.markUndone(id)
		default:
			return ErrChanged
		}
	case ActionMove:
		archive, err := store.ReadScope(sc, memory.FileArchive)
		if err != nil {
			return err
		}
		switch there, back := hasArchived(archive, rec.Old), lineCount(content, rec.Old) > 0; {
		case back:
			// An undo that did not get to the end, or someone wrote it again.
			if err := store.Forget(sc, rec.Old); err != nil && !errors.Is(err, memory.ErrNoMatch) {
				return err
			}
			return c.markUndone(id)
		case !there:
			return ErrChanged // deleted from the long-term memory since
		}
		edit = memory.Edit{Action: memory.ActionAdd, Content: rec.Old}
	case ActionMerge:
		next, ok := swapLines(content, []string{rec.New}, strings.Split(rec.Old, "\n"))
		if !ok {
			return ErrChanged
		}
		edit = memory.Edit{Action: memory.ActionWrite, Content: next, IfDigest: memory.Digest(content)}
	default:
		return ErrNotFound
	}
	_, err = store.Apply(sc, file, edit)
	switch {
	case err == nil:
	case errors.Is(err, memory.ErrBudgetExceeded):
		return ErrFull
	case errors.Is(err, memory.ErrNoMatch), errors.Is(err, memory.ErrMultipleMatches), errors.Is(err, memory.ErrStale):
		return ErrChanged
	default:
		return err
	}
	if rec.Action == ActionMove {
		// The line is back. A copy that cannot be removed now keeps the
		// record open: undoing again finishes it.
		if err := store.Forget(sc, rec.Old); err != nil && !errors.Is(err, memory.ErrNoMatch) {
			return err
		}
	}
	return c.markUndone(id)
}

func (c *Changes) markUndone(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.body.Records {
		if c.body.Records[i].ID == id {
			c.body.Records[i].Status = StatusUndone
			return c.save()
		}
	}
	return ErrNotFound
}
