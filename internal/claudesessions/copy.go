package claudesessions

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

var (
	// ErrTooLarge: the session file is over MaxCopyBytes.
	ErrTooLarge = errors.New("claudesessions: session file is over the copy limit")
	// ErrNothingToCopy: the file has no complete line.
	ErrNothingToCopy = errors.New("claudesessions: no complete line to copy")
	// ErrNotRegular: the source is not a regular file (it may have been
	// swapped for a link or a device after the walk).
	ErrNotRegular = errors.New("claudesessions: source is not a regular file")
	// ErrUnsafeTarget: a folder of the target chain below the config directory
	// is a link, or not a folder.
	ErrUnsafeTarget = errors.New("claudesessions: target folder is a link or not a folder")
)

// Imported is the result of Import: the new session id, under which the copy
// lies in the target account, and what the file shows.
type Imported struct {
	ID      string
	History History
}

// Import copies the session e into <configDir>/projects/<encoded workdir>/ as
// <new uuid>.jsonl, so `claude --resume <new uuid>` run in workdir with that
// config directory opens it. workdir is the real (canonical) path the CLI will
// run in. The source is only read: opened without following a link, copied up
// to the size it had at the open, a trailing half line dropped. The copy is
// written to a temp file in the target folder (0600; folders 0700), flushed,
// read for the history, and only then linked to its final name, never over an
// existing file. The temp file is removed on every failure.
func (l *Lister) Import(e Entry, configDir, workdir string) (Imported, error) {
	l.importMu.Lock()
	defer l.importMu.Unlock()
	enc, err := EncodeWorkdir(workdir)
	if err != nil {
		return Imported{}, err
	}
	dir, err := ensureTargetDir(configDir, enc)
	if err != nil {
		return Imported{}, err
	}
	tmp, err := l.copyToTemp(e, dir)
	if err != nil {
		return Imported{}, err
	}
	defer os.Remove(tmp) // gone already after a successful link; this is for every failure
	hist, err := ReadHistory(tmp)
	if err != nil {
		return Imported{}, err
	}
	id, err := publish(tmp, dir)
	if err != nil {
		return Imported{}, err
	}
	if hist.Workdir == "" {
		hist.Workdir = workdir
	}
	return Imported{ID: id, History: hist}, nil
}

// ensureTargetDir makes <configDir>/projects/<enc> (0700) and refuses a link or
// a file anywhere below configDir.
func ensureTargetDir(configDir, enc string) (string, error) {
	if info, err := os.Stat(configDir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("claudesessions: config directory is not usable: %w", errors.Join(ErrUnsafeTarget, err))
	}
	cur := configDir
	for _, part := range []string{"projects", enc} {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(cur, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
			info, err = os.Lstat(cur)
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			return "", ErrUnsafeTarget
		}
	}
	return cur, nil
}

func (l *Lister) copyToTemp(e Entry, dir string) (string, error) {
	in, err := l.open(e)
	if err != nil {
		return "", err
	}
	defer in.Close()
	return copyOpenToTemp(in, dir)
}

// copyOpenToTemp is copyToTemp over an already opened source.
func copyOpenToTemp(in *os.File, dir string) (string, error) {
	info, err := in.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrNotRegular
	}
	size := info.Size() // what is copied; a session being written grows past it
	if size > MaxCopyBytes {
		return "", ErrTooLarge
	}
	out, err := os.CreateTemp(dir, ".import-*.tmp")
	if err != nil {
		return "", err
	}
	path := out.Name() // not a named result: a failing return must not blank what the cleanup removes
	ok := false
	defer func() {
		if !ok {
			_ = out.Close()
			_ = os.Remove(path)
		}
	}()
	if _, err := io.CopyN(out, in, size); err != nil {
		return "", err
	}
	keep, err := completeLength(out, size)
	if err != nil {
		return "", err
	}
	if keep == 0 {
		return "", ErrNothingToCopy
	}
	if keep < size {
		if err := out.Truncate(keep); err != nil {
			return "", err
		}
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	ok = true
	return path, nil
}

// completeLength is the length of the part of f's first n bytes that ends at
// the last newline (0 when there is none).
func completeLength(f *os.File, n int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for end := n; end > 0; {
		start := end - int64(len(buf))
		if start < 0 {
			start = 0
		}
		chunk := buf[:end-start]
		if _, err := f.ReadAt(chunk, start); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

// publish gives the temp file its final name <new uuid>.jsonl without ever
// replacing a file: a hard link fails when the name exists.
func publish(tmp, dir string) (string, error) {
	for try := 0; try < 3; try++ {
		id, err := newUUID()
		if err != nil {
			return "", err
		}
		final := filepath.Join(dir, id+".jsonl")
		err = os.Link(tmp, final)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		syncDir(dir)
		return id, nil
	}
	return "", errors.New("claudesessions: no free session name")
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
