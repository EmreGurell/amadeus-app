package tools

import (
	"errors"
	"os"
	"path/filepath"

	"amadeus/internal/harness/filelock"
)

// fileCommit is one write of one file's whole new content: the single place
// Write and Edit put bytes on disk.
//
// H2.5b (checkpoint and undo) hangs off commit: just before the file is
// written its old state is saved (checkpoint.Recorder.Before), just after the
// new content is noted as what the tool left. Nothing else in the file tools
// writes a file, so a checkpoint taken there sees every change they make, in
// the native loop and through the bridge alike.
type fileCommit struct {
	abs     string
	content []byte
	// mode is the permission bits of an existing file (Edit keeps them); zero
	// means 0644 (Write, which truncates in place and so keeps an existing
	// file's mode anyway).
	mode os.FileMode
	// mkdirs creates missing parent directories first (Write does).
	mkdirs bool
	// exclusive creates the file and fails with os.ErrExist if it appeared
	// since the read-before-edit check saw nothing there, so a file made in
	// that window is never overwritten unread.
	exclusive bool
}

// commit writes c.content to c.abs and, when the session records reads, notes
// the new content as what the model now knows (so the next Edit needs no Read).
func (w *Workdir) commit(c fileCommit) error {
	if c.mkdirs {
		if err := os.MkdirAll(filepath.Dir(c.abs), 0o755); err != nil {
			return &commitDirError{err}
		}
	}
	mode := c.mode
	if mode == 0 {
		mode = 0o644
	}

	// H2.5b: the file at c.abs, if any, still holds its old content here.
	// Its pre-image is on disk before the write; a pre-image that cannot be
	// taken is recorded as missing and never blocks the write. done must run
	// on every path below (it holds the session's checkpoint lock).
	done := w.Checkpoint().Before(c.abs)

	var err error
	if c.exclusive {
		var f *os.File
		if f, err = os.OpenFile(c.abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode); err == nil {
			_, err = f.Write(c.content)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	} else {
		err = os.WriteFile(c.abs, c.content, mode)
	}
	done(c.content, err == nil)
	if err != nil {
		return err
	}

	if files := w.Files(); files.Enabled() {
		// A failed Stat records nothing: the file then counts as unread, the
		// safe direction.
		if info, statErr := os.Stat(c.abs); statErr == nil {
			files.record(c.abs, info, snapshotBytes(c.content, info))
		}
	}
	return nil
}

// lockFile serializes "check, then write" on one file. Edit reads a file,
// checks it against what the session last saw and writes the result; without
// a lock two Edits of the same file running at once both pass the check on
// the same old bytes and the second write drops the first one's change (a
// bridge client may send tool calls in parallel). Process-wide on purpose:
// two sessions editing one file are serialized too, and the later one then
// fails stale_file instead of overwriting. The locks live in
// internal/harness/filelock so a checkpoint restore takes the same ones.
func lockFile(abs string) func() { return filelock.Lock(abs) }

// commitDirError marks a MkdirAll failure so Write can word it as before.
type commitDirError struct{ err error }

func (e *commitDirError) Error() string { return e.err.Error() }
func (e *commitDirError) Unwrap() error { return e.err }

func isCommitDirError(err error) bool {
	var d *commitDirError
	return errors.As(err, &d)
}

// guardExisting applies the read-before-edit rule to a file that exists with
// the content cur (a snapshot taken from the very bytes the caller works on).
// It returns the failing Result, or ok=true when the write may go ahead.
func guardExisting(files FileScope, display, abs string, info os.FileInfo, cur fileSnapshot) (Result, bool) {
	switch files.check(abs, info, cur) {
	case fileUnread:
		return Fail(ClassNotRead, "%s bu oturumda okunmadı; önce Read ile oku", display), false
	case fileStale:
		return Fail(ClassStaleFile, "%s son okumandan sonra değişti; Read ile yeniden oku", display), false
	}
	return Result{}, true
}
