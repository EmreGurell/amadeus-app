package httpapi

import (
	"errors"
	"os"
	"path/filepath"
)

// Opening a stored attachment's payload to read it into a prompt. The path
// must be what the store wrote: a regular file in a real directory. A symbolic
// link in either place would make the gateway read a file outside the store and
// send it to a provider, so neither is followed. The store root above them is
// the owner's configuration and may be a link.

var errStoredAttachmentNotRegular = errors.New("attachment is not a regular file")

// storedAttachmentFile is an attachment's payload as statStoredAttachment
// found it; open hands out only that same file.
type storedAttachmentFile struct {
	path string
	dir  os.FileInfo
	info os.FileInfo
}

func statStoredAttachment(path string) (storedAttachmentFile, error) {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return storedAttachmentFile{}, err
	}
	if !dir.IsDir() {
		return storedAttachmentFile{}, errStoredAttachmentNotRegular
	}
	info, err := os.Lstat(path)
	if err != nil {
		return storedAttachmentFile{}, err
	}
	if !info.Mode().IsRegular() {
		return storedAttachmentFile{}, errStoredAttachmentNotRegular
	}
	return storedAttachmentFile{path: path, dir: dir, info: info}, nil
}

// open opens the file without following a link, then checks that what was
// opened is the regular file stat saw and that its directory is still the same
// real directory: a swap between the two calls is refused. Size checks and
// reads belong on the returned handle.
func (f storedAttachmentFile) open() (*os.File, error) {
	file, err := openAttachmentNoFollow(f.path)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err == nil && (!opened.Mode().IsRegular() || !os.SameFile(f.info, opened)) {
		err = errStoredAttachmentNotRegular
	}
	if err == nil {
		var dir os.FileInfo
		if dir, err = os.Lstat(filepath.Dir(f.path)); err == nil && (!dir.IsDir() || !os.SameFile(f.dir, dir)) {
			err = errStoredAttachmentNotRegular
		}
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// readOnlyRoot is the attachment's directory as a real path, for a turn that
// hands the CLI the file to read itself (a text too large to embed): the
// store's resolved path joined with the attachment's id, checked to be still
// the real directory stat saw (not a link, an attachment id, a direct child of
// the store) holding the same regular file. Every failure is
// errStoredAttachmentNotRegular, which names no path.
//
// A swap after this check, before the CLI reads the file, is not caught: that
// takes writing into the store locally, and closing it would mean copying the
// file somewhere of the turn's own.
func (f storedAttachmentFile) readOnlyRoot() (string, error) {
	dir := filepath.Dir(f.path)
	if !validAttachmentID(filepath.Base(dir)) {
		return "", errStoredAttachmentNotRegular
	}
	store, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return "", errStoredAttachmentNotRegular
	}
	real := filepath.Join(store, filepath.Base(dir))
	info, err := os.Lstat(real)
	if err != nil || !info.IsDir() || !os.SameFile(f.dir, info) {
		return "", errStoredAttachmentNotRegular
	}
	file, err := os.Lstat(filepath.Join(real, filepath.Base(f.path)))
	if err != nil || !file.Mode().IsRegular() || !os.SameFile(f.info, file) {
		return "", errStoredAttachmentNotRegular
	}
	return real, nil
}

// openStoredAttachment is statStoredAttachment followed by open. A file system
// error is reported as the open of path, as a plain os.Open would.
func openStoredAttachment(path string) (*os.File, error) {
	stored, err := statStoredAttachment(path)
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return nil, &os.PathError{Op: "open", Path: path, Err: pathErr.Err}
		}
		return nil, err
	}
	return stored.open()
}
