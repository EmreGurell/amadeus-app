package memory

import (
	"slices"
	"strings"
)

// CLIPin is the memory block a CLI-owned session (the desktop's Claude and
// Codex bridge chats, H4.1e) pinned to its identity text, with what the
// session knows of the disk since. The native loop keeps the same state on
// its conversation (harness.MemoryMark); a bridge chat has no conversation
// of its own, so the gateway keeps this on the chat's session record, next to
// the pinned project source index. The block and the updates are the native
// loop's (NewPin, ComputeUpdate): one text, one set of rules.
type CLIPin struct {
	// View is the pinned view's identity (View.ID); empty: nothing pinned
	// (a new chat, a record from before H4.1e, a compaction seen).
	View string `json:"view,omitempty"`
	// Block is the pinned block, "" when every layer of the view was empty or
	// the disk could not be read when it was pinned (still a pin).
	Block string `json:"block,omitempty"`
	// Known are the layer file digests the session knows: the pin's, with the
	// updates it was sent and its own writes over them.
	Known Digests `json:"known,omitempty"`
	// Full counts the whole-text updates sent since the pin, against
	// MaxFullUpdates.
	Full int `json:"full,omitempty"`
	// Recalled are the long-term lines the session already has next to one of
	// its messages (ArchiveLine.ID): each goes once per pin.
	Recalled []string `json:"recalled,omitempty"`
}

// Pinned reports whether p holds a pin.
func (p CLIPin) Pinned() bool { return p.View != "" }

// EqualCLIPin reports whether a and b hold the same pin and know the same
// digests (a key one set lacks stands for an empty file, as in Digests).
func EqualCLIPin(a, b CLIPin) bool {
	if a.View != b.View || a.Block != b.Block || a.Full != b.Full || !slices.Equal(a.Recalled, b.Recalled) {
		return false
	}
	for key := range a.Known.Merge(b.Known) {
		if a.Known.of(key) != b.Known.of(key) {
			return false
		}
	}
	return true
}

// AdvanceCLIPin is one turn of a CLI session: p pinned for v, and the update
// the turn's user message carries ("" for none). The result is what the
// session will know once the turn's prompt reached the CLI; the caller keeps
// it until then (CommitCLIPin), so a turn that never reached the CLI
// advances nothing and the next one computes the same update again.
//
// A pin of another view (or none) is replaced by a new one rendered from the
// disk, with no update: the identity text moves once, as the native loop's
// system prompt does on a view change. Otherwise the block stays, byte for
// byte, and when update is set every changed layer is reported (ComputeUpdate)
// and becomes known, so the same change is never sent twice. A turn with no
// user message (a compaction) passes update false: nothing is reported, and a
// change waits for the next turn that can carry it.
//
// A disk that cannot be read returns the error with, when a pin had to be
// made, a pin of v with an empty block and nothing known: it is the session's
// pin like any other (the identity text has no block until the CLI session or
// the view changes, or a compaction), and once the disk reads again its
// layers come as an update. The old block is never kept for another view.
// When p is v's pin, p is returned unchanged with no update; the next turn
// tries again.
func (s *Store) AdvanceCLIPin(p CLIPin, v View, update bool) (CLIPin, string, error) {
	id := v.ID()
	snap, err := s.Snapshot(v)
	if p.View != id {
		if err != nil {
			return CLIPin{View: id}, "", err
		}
		pin := NewPin(snap)
		return CLIPin{View: id, Block: pin.Block, Known: pin.Digests}, "", nil
	}
	if err != nil {
		return p, "", err
	}
	if !update {
		return p, "", nil
	}
	up := ComputeUpdate(p.Known, snap, p.Full)
	if up.Note == "" {
		return p, "", nil
	}
	p.Known = p.Known.Merge(up.Digests)
	p.Full += up.Full
	return p, up.Note, nil
}

// RecallCLIPin is p with the long-term lines that go with message, and the
// note they go in ("" for none). Like an update, the result is what the
// session knows once the prompt reached the CLI.
func (s *Store) RecallCLIPin(p CLIPin, v View, message string) (CLIPin, string, error) {
	lines, err := s.Recall(v, message, p.Recalled)
	if err != nil || len(lines) == 0 {
		return p, "", err
	}
	p.Recalled = addIDs(p.Recalled, LineIDs(lines)...)
	return p, RecallNote(lines), nil
}

// maxRecalled bounds a session's list; the oldest leave first and may be sent
// once more.
const maxRecalled = 400

// addIDs is have with the ids it lacks, in a new slice.
func addIDs(have []string, ids ...string) []string {
	out := slices.Clone(have)
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out[max(0, len(out)-maxRecalled):]
}

// CommitCLIPin is the pin a session's record holds once a turn's prompt
// reached the CLI: next is what AdvanceCLIPin made of base, the record's pin
// at the turn's start, and current is the record's pin now.
//
// When next is a new pin (another view, or base had none), it replaces
// current. Otherwise current is base with whatever landed on the record in
// between (a late own write of an earlier turn, OwnWrite), and the turn's
// update is laid over it: the digests the update changed, and the whole-text
// updates it counted.
func CommitCLIPin(current, base, next CLIPin) CLIPin {
	if next.View != base.View || current.View != base.View {
		return next
	}
	out := current
	out.Block = next.Block
	out.Known = current.Known.Merge(nil)
	for key, digest := range next.Known {
		if base.Known.of(key) != digest {
			out.Known[key] = digest
		}
	}
	out.Full += next.Full - base.Full
	if !slices.Equal(next.Recalled, base.Recalled) {
		out.Recalled = addIDs(current.Recalled, next.Recalled...)
	}
	return out
}

// OwnWrite returns p with the session's own Memory write applied
// (ApplyOwnWrite over the digests the store took under its lock): the write
// is known, unless another writer changed the file in between, which the
// next update then still reports. A p with no pin is returned as it is: its
// next turn pins from the disk, the write included.
//
// A write to a layer p's view does not have is ignored: an earlier turn's
// call, made under a wider view, can land after a narrower one was pinned,
// and the known set holds the pinned view's layers alone. The layer is told
// by its scope, not by the key (every agent's layer has the key
// "agent/MEMORY").
func (p CLIPin) OwnWrite(ch Change) CLIPin {
	if !p.Pinned() || !p.holds(ch.Scope) {
		return p
	}
	key := ch.Key()
	p.Known = ApplyOwnWrite(p.Known, Digests{key: ch.Before}, Digests{key: ch.After})
	if ids := ch.ArchivedIDs(); len(ids) > 0 {
		p.Recalled = addIDs(p.Recalled, ids...)
	}
	return p
}

// holds reports whether sc is a layer of p's view.
func (p CLIPin) holds(sc Scope) bool {
	part := sc.idPart()
	for _, held := range strings.Split(p.View, ",") {
		if held == part {
			return true
		}
	}
	return false
}
