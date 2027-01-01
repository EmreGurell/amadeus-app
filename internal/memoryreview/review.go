package memoryreview

import (
	"context"
	"errors"
	"log"
	"strings"
	"unicode/utf8"

	"amadeus/internal/harness/memory"
)

// Target is what a review runs on, resolved at the moment it starts.
type Target struct {
	// View is the memory the chat's agent may write now (never read-only or
	// isolated: those are ErrSkip).
	View memory.View
	// AccountID, Brand and Model are what the model call is pinned to.
	AccountID string
	Brand     string
	Model     string
	// ContextTokens is the window a local model is loaded with; 0 when it is
	// not a limit (a Claude account).
	ContextTokens int
	// Skills are the names of the skills there are: work one of them covers
	// is not suggested as a new one.
	Skills []string
}

// local: the model runs on this machine.
func (t Target) local() bool { return t.Brand == "ollama" }

func (t Target) wantsTasks() bool { return asksTasks(t.ContextTokens) }

// Backend is what a review needs from the gateway.
type Backend interface {
	// Resolve re-reads the agent's memory policy and the chat's account, and
	// says ErrSkip (nothing to do for this chat), ErrLimit (usage high or the
	// account cooling down) or another error (a transient failure).
	Resolve(ctx context.Context, job Job) (Target, error)
	// Writable is the memory the job's agent may write at this moment, false
	// for none (isolated, read-only): asked again right before every write.
	Writable(job Job) (memory.View, bool)
	// Messages is the conversation's plain text, oldest first, of the turns in
	// personTurns only (the turns the gateway counted as the person writing).
	// ErrNoSource when it cannot be read.
	Messages(ctx context.Context, job Job, personTurns map[string]bool) ([]Message, error)
	// Complete is the tool-free model call, pinned to the target's account.
	// ErrLimit for a usage limit.
	Complete(ctx context.Context, t Target, system, prompt string) (string, error)
	// Suggest tells the job's chat once that the task named title came often
	// enough to be worth a skill. Best effort.
	Suggest(job Job, task Task)
}

// outcome kinds, how a review settles the chat's counter.
type settle int

const (
	// settleDone: the batch is spent (ok, empty).
	settleDone settle = iota
	// settleDrop: the batch is spent without a model call (no source, skipped).
	settleDrop
	// settleRetry: the batch stays, a later try.
	settleRetry
	// settleFail: a failure; counted, three drop the batch.
	settleFail
	// settleAbort: stopped from outside; nothing changes.
	settleAbort
)

// report is a review's end.
type report struct {
	settle  settle
	result  Result
	applied int
	// called: the model was called (it counts toward the daily cap).
	called bool
	// merged: the model was also called to merge lines (consolidate).
	merged bool
	// quiet: do not touch "last" (a chat skipped for its policy).
	quiet bool
}

// reviewer runs one review.
type reviewer struct {
	backend Backend
	store   Memory
	changes *Changes
	tasks   *taskList
	enabled func() bool
	logf    func(string, ...any)
	// room: the daily cap has place for a merge beside the review; nil is yes.
	room func() bool
}

func (r *reviewer) log(format string, args ...any) {
	if r.logf != nil {
		r.logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// review runs a review of job, n new person messages, over the turns the
// gateway counted. It re-reads everything it relies on.
func (r *reviewer) review(ctx context.Context, job Job, n int, turns map[string]bool) (rep report) {
	stopped := func() bool { return ctx.Err() != nil || !r.enabled() }
	if stopped() {
		return report{settle: settleAbort}
	}
	target, err := r.backend.Resolve(ctx, job)
	switch {
	case stopped():
		return report{settle: settleAbort}
	case errors.Is(err, ErrSkip):
		return report{settle: settleDrop, quiet: true}
	case errors.Is(err, ErrLimit):
		return report{settle: settleRetry, result: ResultLimit}
	case err != nil:
		r.log("memoryreview: hedef çözülemedi: %v", classOf(err))
		return report{settle: settleFail, result: ResultError}
	}
	if len(target.View.Scopes()) == 0 || target.View.ReadOnly || target.View.Isolated {
		return report{settle: settleDrop, quiet: true}
	}

	raw, err := r.backend.Messages(ctx, job, turns)
	switch {
	case stopped():
		return report{settle: settleAbort}
	case errors.Is(err, ErrNoSource):
		return report{settle: settleDrop, result: ResultNoSource}
	case err != nil:
		r.log("memoryreview: konuşma okunamadı: %v", classOf(err))
		return report{settle: settleFail, result: ResultError}
	}
	msgs := Shape(raw, n)
	if !HasPerson(msgs) {
		return report{settle: settleDrop, result: ResultNoSource}
	}

	// Room first: a full file refuses whatever this review finds.
	merged, _ := r.consolidate(ctx, job, target)
	defer func() { rep.merged = merged }()
	if stopped() {
		return report{settle: settleAbort}
	}

	files, err := readFiles(r.store, target.View)
	if err != nil {
		r.log("memoryreview: bellek okunamadı: %v", classOf(err))
		return report{settle: settleFail, result: ResultError}
	}
	prompt, msgs, err := fitPrompt(files, r.known(target), msgs, target.ContextTokens)
	if err != nil {
		return report{settle: settleFail, result: ResultError}
	}
	if !HasPerson(msgs) {
		// The window holds the memory and nothing of the conversation.
		return report{settle: settleDrop, quiet: true}
	}
	answer, err := r.backend.Complete(ctx, target, systemFor(target.ContextTokens), prompt)
	switch {
	case stopped():
		return report{settle: settleAbort, called: true}
	case errors.Is(err, ErrLimit):
		return report{settle: settleRetry, result: ResultLimit, called: true}
	case err != nil:
		r.log("memoryreview: model çağrısı başarısız: %v", classOf(err))
		return report{settle: settleFail, result: ResultError, called: true}
	}
	edits, tasks, err := parseAnswer(answer)
	if err != nil {
		r.log("memoryreview: model yanıtı reddedildi")
		return report{settle: settleFail, result: ResultError, called: true}
	}
	haystack := evidenceHaystack(msgs)
	if target.wantsTasks() {
		r.recordTasks(ctx, job, target.local(), tasks, haystack)
	}
	if len(edits) == 0 {
		return report{settle: settleDone, result: ResultEmpty, called: true}
	}

	applied, removes := 0, 0
	for i, e := range edits {
		if i >= MaxEdits {
			break
		}
		if stopped() {
			return report{settle: settleAbort, applied: applied, called: true}
		}
		if e.Action == string(memory.ActionRemove) && removes >= MaxRemoves {
			continue
		}
		ok, err := r.apply(ctx, job, e, haystack)
		if err != nil {
			// The journal could not be read, written or settled: nothing more
			// is written this review.
			r.log("memoryreview: günlük yazılamadı: %v", classOf(err))
			return report{settle: settleFail, result: ResultError, applied: applied, called: true}
		}
		if ok && e.Action == string(memory.ActionRemove) {
			removes++
		}
		if ok {
			applied++
		}
	}
	if stopped() {
		return report{settle: settleAbort, applied: applied, called: true}
	}
	return report{settle: settleDone, result: ResultOK, applied: applied, called: true}
}

// apply checks one proposal and writes it: the "pending" record first, the
// write, then "applied" with the digests (or "dropped" when the store
// refused). Everything that allows the write - the switch, the agent's memory
// policy, the file, what the person undid - is read here, under commitMu, so
// none of it can change between the look and the write by a way that goes
// through this package. ok is whether the file changed.
func (r *reviewer) apply(ctx context.Context, job Job, e rawEdit, haystack []string) (ok bool, err error) {
	r.changes.commitMu.Lock()
	defer r.changes.commitMu.Unlock()
	if ctx.Err() != nil || !r.enabled() {
		return false, nil
	}
	view, ok := r.backend.Writable(job)
	if !ok || view.ReadOnly || view.Isolated {
		return false, nil
	}
	undone, err := r.changes.undoneTexts()
	if err != nil {
		return false, err
	}
	chk := checker{view: view, haystack: haystack, undone: undone}
	scope, ok := chk.scopeOf(e.Scope)
	if !ok || !hasFile(scope, memory.File(e.File)) {
		return false, nil
	}
	content, err := r.store.ReadScope(scope, memory.File(e.File))
	if err != nil {
		return false, nil
	}
	if e.Action == string(memory.ActionAdd) && e.File != string(memory.FileArchive) {
		archive, err := r.store.ReadScope(scope, memory.FileArchive)
		if err != nil || strings.Contains(foldText(archive), foldText(e.Text)) {
			return false, nil
		}
	}
	p, reason := chk.check(e, content)
	if reason != "" {
		return false, nil
	}
	if p.action == memory.ActionAdd && !fits(content, p) {
		// The pinned file is full: the line goes to the long-term memory
		// (H4.3a), and the record says so from the start, for the undo.
		p.file = memory.FileArchive
	}
	ok, err = r.write(job, view, p)
	if errors.Is(err, memory.ErrBudgetExceeded) && p.action == memory.ActionAdd && p.file != memory.FileArchive {
		// Another writer filled the file since it was read.
		p.file = memory.FileArchive
		ok, err = r.write(job, view, p)
	}
	if errors.Is(err, memory.ErrBudgetExceeded) {
		return false, nil
	}
	return ok, err
}

// write is apply's record and write of p. A store that refused is no error
// but ErrBudgetExceeded, which the caller may answer with another file; any
// other error is the log's.
func (r *reviewer) write(job Job, view memory.View, p proposal) (bool, error) {
	id, err := r.changes.begin(Record{
		Layer: string(p.scope.Layer), Key: p.scope.Key, File: string(p.file), Action: string(p.action),
		Old: p.old, New: p.text, AgentID: job.AgentID, ProjectID: job.ProjectID, ChatID: job.ChatID,
	})
	if err != nil {
		return false, err
	}
	var edit memory.Edit
	switch p.action {
	case memory.ActionAdd:
		edit = memory.Edit{Action: memory.ActionAdd, Content: p.text}
	case memory.ActionReplace:
		edit = memory.Edit{Action: memory.ActionReplace, OldText: p.old, NewText: p.text}
	default:
		edit = memory.Edit{Action: memory.ActionRemove, OldText: p.old}
	}
	change, werr := r.store.ApplyIn(view, p.scope.Layer, p.file, edit)
	if werr != nil {
		if err := r.changes.finish(id, StatusDropped, "", ""); err != nil {
			return false, err
		}
		if errors.Is(werr, memory.ErrBudgetExceeded) {
			return false, werr
		}
		return false, nil
	}
	return true, r.changes.finish(id, StatusApplied, change.Before, change.After)
}

// fits reports whether p's line still goes into content within the file's
// budget (one line break before it, one after).
func fits(content string, p proposal) bool {
	budget, err := memory.LayerBudget(p.scope.Layer, p.file)
	return err == nil && utf8.RuneCountInString(content)+utf8.RuneCountInString(p.text)+2 <= budget
}

// classOf is an error's kind for the log: never its text, which may carry a
// path or something the model said.
func classOf(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, ErrNoSource):
		return "no source"
	default:
		return "error"
	}
}
