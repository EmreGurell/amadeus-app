package httpapi

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Read views (H3.6e): what a native main chat hands its model to Read when an
// attachment is not embedded in the prompt (a text too large for it, a PDF).
//
// A view is a directory of the views root named by the attachment's id,
// holding one file: a copy of the attachment's content under a neutral name
// (readViewFileName). That directory is the turn's read-only root. The
// attachment's own directory is never one: beside the content it holds
// .metadata.json (the uploading device, the original name), and a read-only
// root applies no name policy. The copy is the gateway's own, made from the
// stored file opened without following a link and checked to be the file
// stat saw (storedAttachmentFile.open), so replacing the stored file or its
// directory afterwards changes nothing the model can read; the views root is
// protected from every file tool the way the attachment store is
// (engine.Deps.AttachmentReadViewsRoot), so only the views a turn is given
// open.
//
// Views live outside the attachment store on purpose: the local launcher keeps
// the store inside the project folder, and a read-only root inside the chat's
// own folder cannot be given (tools.NewWorkdirWithReadOnlyRoots refuses the
// overlap). The store owns them all the same: one is removed with its
// attachment (DeleteFor, Release) and the hourly cleanup removes those whose
// attachment is gone.
//
// A view is made once per attachment and shared by every chat that has it (an
// attachment's content never changes). It is checked every time it is handed
// out (checkReadView): a real directory holding exactly the one regular file,
// not a hard link to anything else, of the attachment's size; anything else
// is made again.

var (
	errReadViewsOff     = errors.New("attachment read views are not configured")
	errReadViewChanged  = errors.New("attachment changed while it was copied")
	errReadViewNotFound = errors.New("attachment is gone")
)

// readViewTempPrefix names a view being made; the cleanup removes one left
// over by a gateway that stopped halfway.
const readViewTempPrefix = ".tmp-view-"

// readViewTempRetention is how old a leftover temporary view must be before
// the cleanup removes it: well past the time a copy of the largest
// attachment takes.
const readViewTempRetention = time.Hour

// attachmentReadView is one view as handed out: dir is the read-only root (a
// real path), path the content file in it.
type attachmentReadView struct {
	id   string
	dir  string
	path string
	size int64
}

// useReadViews makes dir the store's views root (created 0700). Its real path
// is kept, so every view's directory is a real path the tools take as is.
func (s *AttachmentStore) useReadViews(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errReadViewsOff
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.views = real
	s.mu.Unlock()
	return nil
}

// readViewsDir is the views root, "" when there is none.
func (s *AttachmentStore) readViewsDir() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.views
}

// readViewFileName is the view's file name: "ek" and an extension that keeps
// the kind recognizable to the tools (".pdf"; a text's own extension when it
// is one the store takes as text, else ".txt"). The original name, which the
// client chose, is not part of any path the model is given.
func readViewFileName(a Attachment) string {
	if a.Kind == attachmentPDF {
		return "ek.pdf"
	}
	ext := attachmentTextExtension(a.Name)
	if !readViewTextExtension(ext) {
		ext = ".txt"
	}
	return "ek" + ext
}

// readViewTextExtension: ext may end a text view's file name.
func readViewTextExtension(ext string) bool {
	return isTextExtension(ext) && len(ext) <= 16 && strings.Trim(ext[1:], "abcdefghijklmnopqrstuvwxyz0123456789") == ""
}

// isReadViewFileName: name is one readViewFileName gives ("ek.pdf", or "ek"
// and a text extension it allows).
func isReadViewFileName(name string) bool {
	ext, ok := strings.CutPrefix(name, "ek")
	return ok && (ext == ".pdf" || ext == ".txt" || readViewTextExtension(ext))
}

// errReadViewForeign: a directory where a view would be holds something no
// view does; it is left as it is.
var errReadViewForeign = errors.New("attachment read view directory holds foreign content")

// removeOwnReadView removes dir only when it is (or was) a view readView
// made: a real directory, empty or holding a single entry named as a view's
// file (isReadViewFileName) - the layout checkReadView takes, whatever that
// entry's size, kind or link count. A symbolic link there is removed itself,
// what it points to never. A directory holding anything else
// (.metadata.json, a second entry, another name), or another kind of file,
// is not touched: errReadViewForeign. Nothing is removed
// recursively: the entry and dir go with os.Remove, so an entry that is a
// non-empty directory, or one added meanwhile, makes it fail. A dir that is
// not there is no error.
func removeOwnReadView(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// A link put where a view was: the link goes, never what it points
		// to (os.Remove does not follow it).
		return os.Remove(dir)
	}
	if !info.IsDir() {
		return errReadViewForeign
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 1 || (len(entries) == 1 && !isReadViewFileName(entries[0].Name())) {
		return errReadViewForeign
	}
	if len(entries) == 1 {
		if err := os.Remove(filepath.Join(dir, entries[0].Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

// readView hands out a's view, making it when there is none (or the one there
// fails checkReadView). created reports that this call made it. The errors
// name no path.
func (s *AttachmentStore) readView(a Attachment) (view attachmentReadView, created bool, err error) {
	views := s.readViewsDir()
	if views == "" {
		return attachmentReadView{}, false, errReadViewsOff
	}
	if !validAttachmentID(a.ID) {
		return attachmentReadView{}, false, errReadViewNotFound
	}
	stored, err := statStoredAttachment(a.Path)
	if err != nil {
		return attachmentReadView{}, false, errReadViewNotFound
	}
	name := readViewFileName(a)
	dir := filepath.Join(views, a.ID)
	if v, ok := checkReadView(a.ID, dir, name, stored.info.Size()); ok {
		return v, false, nil
	}
	temp, err := os.MkdirTemp(views, readViewTempPrefix)
	if err != nil {
		return attachmentReadView{}, false, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	if err := copyReadView(stored, filepath.Join(temp, name)); err != nil {
		return attachmentReadView{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The attachment may have been removed while it was copied: no view for
	// it then (its removal took the old one).
	if _, err := os.Lstat(filepath.Dir(a.Path)); err != nil {
		return attachmentReadView{}, false, errReadViewNotFound
	}
	if v, ok := checkReadView(a.ID, dir, name, stored.info.Size()); ok {
		// Another turn made it meanwhile.
		return v, false, nil
	}
	// Only a view of its own is replaced (removeOwnReadView): a directory
	// with anything else in it is not one, and stays.
	if err := removeOwnReadView(dir); err != nil {
		return attachmentReadView{}, false, err
	}
	if err := os.Rename(temp, dir); err != nil {
		return attachmentReadView{}, false, err
	}
	v, ok := checkReadView(a.ID, dir, name, stored.info.Size())
	if !ok {
		return attachmentReadView{}, false, errReadViewChanged
	}
	return v, true, nil
}

// copyReadView copies stored's content into target (created, 0600), read from
// the handle stored.open checked, at most the upload limit; a file whose size
// is not the one stat saw (it changed meanwhile) is no view.
func copyReadView(stored storedAttachmentFile, target string) error {
	src, err := stored.open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(dst, io.LimitReader(src, maxAttachmentBytes+1))
	closeErr := dst.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != stored.info.Size() || n > maxAttachmentBytes {
		return errReadViewChanged
	}
	return nil
}

// checkReadView reports whether dir is a's view as readView makes it: a real
// directory (not a link) holding only name, a regular file of size bytes with
// one link (a hard link to another file would let a view show it).
func checkReadView(id, dir, name string, size int64) (attachmentReadView, bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return attachmentReadView{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != name {
		return attachmentReadView{}, false
	}
	path := filepath.Join(dir, name)
	file, err := os.Lstat(path)
	if err != nil || !file.Mode().IsRegular() || file.Size() != size {
		return attachmentReadView{}, false
	}
	if links, known := fileLinkCount(file); known && links != 1 {
		return attachmentReadView{}, false
	}
	return attachmentReadView{id: id, dir: dir, path: path, size: size}, true
}

// removeReadViewLocked removes id's view, if any; s.mu is held. A directory
// there that is no view (removeOwnReadView) is left alone.
func (s *AttachmentStore) removeReadViewLocked(id string) error {
	if s.views == "" || !validAttachmentID(id) {
		return nil
	}
	if err := removeOwnReadView(filepath.Join(s.views, id)); err != nil && !errors.Is(err, errReadViewForeign) {
		return fmt.Errorf("remove attachment read view: %w", err)
	}
	return nil
}

// cleanupReadViewsLocked removes the views whose attachment is gone, and
// temporary ones left over (older than readViewTempRetention); s.mu is held.
func (s *AttachmentStore) cleanupReadViewsLocked(now time.Time) error {
	if s.views == "" {
		return nil
	}
	entries, err := os.ReadDir(s.views)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(s.views, name)
		switch {
		case strings.HasPrefix(name, readViewTempPrefix):
			if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) >= readViewTempRetention {
				_ = os.RemoveAll(path)
			}
		case validAttachmentID(name):
			if _, err := os.Lstat(filepath.Join(s.root, name)); errors.Is(err, os.ErrNotExist) {
				if err := removeOwnReadView(path); err != nil && !errors.Is(err, errReadViewForeign) {
					return fmt.Errorf("remove stale attachment read view: %w", err)
				}
			}
		}
	}
	return nil
}

// nativeReadViewsDir is the views root's name beside the chat records'
// directory, in the same state directory (NewHandler). Not inside it: the
// records' directory is protected whole (engine.Deps.ChatRecordsRoot), and a
// read-only root opens only a store it lies directly in.
const nativeReadViewsDir = "native-read-views"
