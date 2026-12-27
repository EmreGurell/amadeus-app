package claudesessions

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ErrSourceMissing: the chat's file is not in the source account's folder.
var ErrSourceMissing = errors.New("claudesessions: the session file is not in the source account")

// Move copies the chat's file <fromConfig>/projects/<encoded workdir>/<id>.jsonl
// to the same relative path under toConfig, under the SAME id (a config
// directory of its own, so no clash of names), so `claude --resume <id>` run in
// workdir with toConfig's directory continues the chat (H8.5b). The source is
// only read: opened below its config directory without following a link, up to
// the size it had at the open, a trailing half line dropped. The copy is a 0600
// temp file in the target folder, flushed, and only then given its name.
//
// A file that is already there under that name (a chat moved away and back) is
// replaced by an atomic rename; when it is not simply an older copy of what is
// moved now, it is kept under <id>.jsonl.kept-<random> first. A link or
// anything that is not a regular file there is refused (ErrUnsafeTarget).
// Moving to the directory the chat is in is a no-op.
func (l *Lister) Move(fromConfig, toConfig, workdir, id string) error {
	if !ValidID(id) {
		return ErrSourceMissing
	}
	enc, err := EncodeWorkdir(workdir)
	if err != nil {
		return err
	}
	if filepath.Clean(fromConfig) == filepath.Clean(toConfig) {
		return nil
	}
	l.importMu.Lock()
	defer l.importMu.Unlock()
	in, err := openMoveSource(fromConfig, enc, id)
	if err != nil {
		return err
	}
	defer in.Close()
	dir, err := ensureTargetDir(toConfig, enc)
	if err != nil {
		return err
	}
	tmp, err := copyOpenToTemp(in, dir)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) // gone already after a successful link or rename
	return publishAs(tmp, dir, id)
}

// openMoveSource opens the source file below fromConfig. The two folders on the
// way must be real folders (not links), and the file itself is opened with
// O_NOFOLLOW inside an os.Root, so nothing leads out of the account's folder.
func openMoveSource(fromConfig, enc, id string) (*os.File, error) {
	root, err := os.OpenRoot(fromConfig)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrSourceMissing
		}
		return nil, err
	}
	defer root.Close()
	rel := "projects"
	for _, part := range []string{"", enc} {
		if part != "" {
			rel = filepath.Join(rel, part)
		}
		info, err := root.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrSourceMissing
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			return nil, ErrNotRegular
		}
	}
	name := filepath.Join(rel, id+".jsonl")
	f, err := root.OpenFile(name, readNoFollow, 0)
	if err == nil {
		return f, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrSourceMissing
	}
	// A link as the file: os.Root answers "path escapes from parent" (or the
	// kernel ELOOP), neither of which says what it is.
	if info, lerr := root.Lstat(name); errors.Is(err, syscall.ELOOP) || (lerr == nil && info.Mode()&fs.ModeSymlink != 0) {
		return nil, ErrNotRegular
	}
	return nil, err
}

// publishAs gives the temp file the name <id>.jsonl in dir: a hard link when
// the name is free (it fails if someone made it meanwhile), an atomic rename
// over a regular file that is there (an older copy of this chat). A link or a
// non-regular file there is never replaced.
func publishAs(tmp, dir, id string) error {
	final := filepath.Join(dir, id+".jsonl")
	info, err := os.Lstat(final)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Link(tmp, final); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return ErrUnsafeTarget
			}
			return err
		}
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return ErrUnsafeTarget
	default:
		// The CLI only appends, so an older copy of this chat is the beginning
		// of what is moved now. Anything else (a copy that was continued in
		// this folder by hand) is kept beside it: nothing said is lost.
		older, err := isPrefixOf(final, tmp)
		if err != nil {
			return err
		}
		if !older {
			if err := keepAside(final, dir, id); err != nil {
				return err
			}
		}
		if err := os.Rename(tmp, final); err != nil {
			return err
		}
	}
	syncDir(dir)
	return nil
}

// isPrefixOf reports whether the file old holds only the beginning of new. A
// trailing half line of old does not count (Move drops it from a copy).
func isPrefixOf(old, new string) (bool, error) {
	a, err := openNoFollow(old)
	if err != nil {
		return false, err
	}
	defer a.Close()
	info, err := a.Stat()
	if err != nil {
		return false, err
	}
	size, err := completeLength(a, info.Size())
	if err != nil {
		return false, err
	}
	b, err := openNoFollow(new)
	if err != nil {
		return false, err
	}
	defer b.Close()
	ra, rb := bufio.NewReaderSize(io.NewSectionReader(a, 0, size), 64<<10), bufio.NewReaderSize(b, 64<<10)
	for {
		x, err := ra.ReadByte()
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		y, err := rb.ReadByte()
		if err != nil && err != io.EOF {
			return false, err
		}
		if err == io.EOF || x != y {
			return false, nil
		}
	}
}

// keepAside gives the file a second name the CLI does not read as a session.
func keepAside(final, dir, id string) error {
	suffix, err := newUUID()
	if err != nil {
		return err
	}
	return os.Link(final, filepath.Join(dir, id+".jsonl.kept-"+suffix[:8]))
}
