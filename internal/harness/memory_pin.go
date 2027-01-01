package harness

import (
	"log"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// The memory block pinned to a session (H4.1a).
//
// The pin lives in the conversation itself, on its first message, because the
// conversation is the one record every native path keeps and hands back: the
// gateway's native chat and queued turns, /v1/harness and its approval resume
// (conversation and pending stores), the task runner, `amadeus chat`. A
// process that loads the record sends the same block, byte for byte, without
// reading the disk; the system prompt moves only where the prefix moves
// anyway, at a compaction (repinMemory).
//
// What the session knows of the disk is the pin's digests updated, in order,
// by the marks after it: its own Memory writes (on the tool result) and the
// updates it was told about (on a user message). The pure halves - render a
// view, compare digests, word an update - are internal/harness/memory's.

// MemoryMark is a message's memory bookkeeping (Message.Memory).
type MemoryMark struct {
	// Pinned marks the conversation's first message as holding the pin; Block
	// is the pinned block ("" when every layer of the view was empty, still a
	// pin).
	Pinned bool   `json:"pinned,omitempty"`
	Block  string `json:"block,omitempty"`
	// View is the pinned view's identity (memory.View.ID). A Run under
	// another view (the chat moved out of or to another project, another
	// agent, isolation turned on) pins the block again for its own view; an
	// empty View (a pin saved before it existed) counts as unknown and is
	// pinned again once.
	View string `json:"view,omitempty"`
	// Note is the update a user message carries, sent before the message's
	// own text on every request (withMemoryNotes). FullNotes counts the
	// layers it carries in whole, against memory.MaxFullUpdates.
	Note      string `json:"note,omitempty"`
	FullNotes int    `json:"full_notes,omitempty"`
	// Digests are layer file digests the session knows from this message on:
	// all of the view's with the pin, the changed layers' with an update,
	// the written file's on a Memory tool result.
	Digests memory.Digests `json:"digests,omitempty"`
	// Before, on a Memory write's result only, is the written file's digest
	// on disk right before the write, taken under the store's lock with the
	// write (H4.1b). The write is known only when Before is what the session
	// knew then (memory.ApplyOwnWrite): a change another writer made in
	// between is still reported, not hidden under the session's own write.
	Before memory.Digests `json:"before,omitempty"`
	// Recall is the long-term lines that go with a user message (H4.3a), sent
	// like Note; Recalled the IDs of the lines this message, or the write it
	// answers, brought into the session.
	Recall   string   `json:"recall,omitempty"`
	Recalled []string `json:"recalled,omitempty"`
}

// WithMemoryView sets which layers the session's block is made of (agent,
// project, isolation). Without it the view is the shared layer alone.
func WithMemoryView(v memory.View) Option { return func(l *Loop) { l.memoryView = v } }

// pinnedBlock returns the block pinned to messages, false when none is.
func pinnedBlock(messages []Message) (string, bool) {
	if len(messages) == 0 || messages[0].Memory == nil || !messages[0].Memory.Pinned {
		return "", false
	}
	return messages[0].Memory.Block, true
}

// pinnedFor returns the block pinned to messages for view, false when none
// is pinned or the pin belongs to another (or an unknown) view.
func pinnedFor(messages []Message, view memory.View) (string, bool) {
	block, ok := pinnedBlock(messages)
	if !ok || messages[0].Memory.View != view.ID() {
		return "", false
	}
	return block, true
}

// knownMemory is what the session knows of the disk: the pin's digests with
// every later mark's over them, and the whole-text updates it got so far.
func knownMemory(messages []Message) (memory.Digests, int) {
	known := memory.Digests{}
	full := 0
	for _, m := range messages {
		if m.Memory == nil {
			continue
		}
		if m.Memory.Before != nil {
			known = memory.ApplyOwnWrite(known, m.Memory.Before, m.Memory.Digests)
		} else {
			known = known.Merge(m.Memory.Digests)
		}
		full += m.Memory.FullNotes
	}
	return known, full
}

// prepareMemory runs once at the start of a Run, after the new user message
// (index prompt, -1 when the Run adds none) is in messages:
//
//   - no pin yet (a new session, or a record saved before pins existed): the
//     block is rendered from disk and pinned to the first message;
//   - pinned for another view (or a pin without a view id): pinned again for
//     this Run's view, as a compaction does (repinMemory) - the old view's
//     layers must not stay in the prompt, and their updates would not even
//     be computed under the new view. The prefix changes once, on this Run;
//   - pinned, with a new user message: layers another session, agent or
//     process changed since the session last knew them are put on that
//     message as an update, which stays in the history and is sent again,
//     unchanged, on every later request.
//
// It returns messages (elements it marks are replaced, never shared with the
// caller's slice) and, for a Run with no message to pin to, the block for
// this Run alone. Memory that cannot be read degrades the Run, it does not
// end it: the Run goes without a block (or without the update), and the next
// one tries again. A snapshot that failed is never pinned.
func (l *Loop) prepareMemory(messages []Message, prompt int) ([]Message, string) {
	if l.memory == nil {
		return messages, ""
	}
	messages, block := l.pinOrUpdateMemory(messages, prompt)
	if prompt >= 0 {
		l.recallMemory(messages, prompt)
	}
	return messages, block
}

// recallMemory puts the long-term lines related to the new user message on
// it (memory.Store.Recall), after the block and the update: a pin made on
// this same Run started the list of known lines over. Best effort.
func (l *Loop) recallMemory(messages []Message, prompt int) {
	var known []string
	for _, m := range messages {
		if m.Memory != nil {
			known = append(known, m.Memory.Recalled...)
		}
	}
	lines, err := l.memory.Recall(l.memoryView, messages[prompt].Content, known)
	if err != nil {
		log.Printf("harness: uzun süreli bellek okunamadı: %v", err)
	}
	if len(lines) == 0 {
		return
	}
	mark := MemoryMark{}
	if messages[prompt].Memory != nil {
		mark = *messages[prompt].Memory
	}
	mark.Recall, mark.Recalled = memory.RecallNote(lines), memory.LineIDs(lines)
	messages[prompt].Memory = &mark
}

// pinOrUpdateMemory is prepareMemory's pinned half.
func (l *Loop) pinOrUpdateMemory(messages []Message, prompt int) ([]Message, string) {
	if _, ok := pinnedBlock(messages); !ok {
		snap, err := l.memory.Snapshot(l.memoryView)
		if err != nil {
			log.Printf("harness: kalıcı bellek okunamadı: %v", err)
			return messages, ""
		}
		pin := memory.NewPin(snap)
		if len(messages) == 0 {
			return messages, pin.Block
		}
		messages[0].Memory = l.pinMark(pin)
		return messages, ""
	}
	if _, ok := pinnedFor(messages, l.memoryView); !ok {
		return l.repinMemory(messages), ""
	}
	if prompt < 0 {
		return messages, ""
	}
	snap, err := l.memory.Snapshot(l.memoryView)
	if err != nil {
		log.Printf("harness: kalıcı bellek güncellemesi okunamadı: %v", err)
		return messages, ""
	}
	known, full := knownMemory(messages)
	up := memory.ComputeUpdate(known, snap, full)
	if up.Note == "" {
		return messages, ""
	}
	messages[prompt].Memory = &MemoryMark{Note: up.Note, FullNotes: up.Full, Digests: up.Digests}
	return messages, ""
}

// repinMemory pins the block again after a compaction changed the
// conversation, or when the session's view changed (prepareMemory): rendered
// from disk, on the new first message, with every older mark dropped (an
// update that predates the new block would contradict it). The prefix is new
// at this point anyway. When memory cannot be read the conversation stays
// unpinned - the old block is not kept - and the next Run pins it.
func (l *Loop) repinMemory(messages []Message) []Message {
	if l.memory == nil || len(messages) == 0 {
		return messages
	}
	out := make([]Message, len(messages))
	copy(out, messages)
	for i := range out {
		out[i].Memory = nil
	}
	snap, err := l.memory.Snapshot(l.memoryView)
	if err != nil {
		log.Printf("harness: sıkıştırmadan sonra kalıcı bellek okunamadı: %v", err)
		return out
	}
	out[0].Memory = l.pinMark(memory.NewPin(snap))
	return out
}

// pinMark is the first message's mark for pin under the Loop's view.
func (l *Loop) pinMark(pin memory.Pin) *MemoryMark {
	return &MemoryMark{Pinned: true, Block: pin.Block, View: l.memoryView.ID(), Digests: pin.Digests}
}

// currentBlock is the block a request over messages carries: the pinned one,
// else fallback (prepareMemory's block for a Run with nothing to pin to).
func currentBlock(messages []Message, fallback string) string {
	if block, ok := pinnedBlock(messages); ok {
		return block
	}
	return fallback
}

// systemPrompt is the base prompt plus the session's memory block.
func (l *Loop) systemPrompt(block string) string {
	switch {
	case block == "":
		return l.system
	case l.system == "":
		return block
	default:
		return l.system + "\n\n" + block
	}
}

// ownMemoryWrite is the mark a successful Memory write's result carries: the
// written file's digest and its digest right before the write, so the
// session does not take its own write for another session's change
// (memory.ComputeUpdate) - nor hide another session's change under its own
// (memory.ApplyOwnWrite).
//
// Both digests come from the write itself (tools.Result.Memory, H4.1b),
// taken by the store under its lock: nothing can come in between them, so
// the narrow window H4.1a's own read before the dispatch left is gone, and
// every execution path (sequential, after an approval, a parallel batch)
// gets them the same way. The name is canonicalized: the registry still runs
// the legacy "memory".
func (l *Loop) ownMemoryWrite(call ToolCall, res tools.Result) *MemoryMark {
	if l.memory == nil || res.IsError || res.Memory == nil || tools.CanonicalToolName(call.Name) != tools.ToolMemory {
		return nil
	}
	key := res.Memory.Key()
	return &MemoryMark{
		Digests: memory.Digests{key: res.Memory.After},
		Before:  memory.Digests{key: res.Memory.Before},

		Recalled: res.Memory.ArchivedIDs(),
	}
}

// withMemoryNotes is messages as a request carries them: an update's text
// before its user message's own, and no mark on any message. Stored
// conversations keep the marks; providers, the request log and the summary
// request see only text.
func withMemoryNotes(messages []Message) []Message {
	marked := false
	for _, m := range messages {
		if m.Memory != nil {
			marked = true
			break
		}
	}
	if !marked {
		return messages
	}
	out := make([]Message, len(messages))
	copy(out, messages)
	for i := range out {
		if note := out[i].Memory.noteText(); note != "" {
			if out[i].Content == "" {
				out[i].Content = note
			} else {
				out[i].Content = note + "\n\n" + out[i].Content
			}
		}
		out[i].Memory = nil
	}
	return out
}

func (m *MemoryMark) noteText() string {
	if m == nil {
		return ""
	}
	if m.Note != "" && m.Recall != "" {
		return m.Note + "\n\n" + m.Recall
	}
	return m.Note + m.Recall
}
