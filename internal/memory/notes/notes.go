// Package notes writes the person's markdown notes (H4.4a), in the one folder
// the agents read them from (vaultread). It is the only writer of that folder
// in the gateway, and its rules are the same for everyone who asks: a new note
// never replaces one that exists, a change names the text it was made on and
// is refused when the note is another one by now, and every change can be
// undone. Nothing here depends on Obsidian or git; the folder may be open in
// another program at the same time.
//
// A file is written in place, as Obsidian does: replacing it would lose its
// creation date, tags and links. Its old text is on disk in the history first,
// so a write cut in half loses nothing.
package notes

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"amadeus/internal/memory/vaultread"
)

const (
	// MaxBytes bounds a note that is written.
	MaxBytes = 1 << 20
	// maxChanges is how many changes stay undoable.
	maxChanges = 500
)

var (
	ErrExists   = errors.New("notes: a note of this name exists")
	ErrStale    = errors.New("notes: the note has changed since it was read")
	ErrTooLarge = errors.New("notes: the note is too large")
	ErrText     = errors.New("notes: not plain UTF-8 text")
	ErrNoChange = errors.New("notes: no such change")
	ErrUndone   = errors.New("notes: already undone")
)

// Note is a note's whole text, as it is on disk.
type Note struct {
	Path     string    `json:"path"`
	Content  string    `json:"content"`
	Digest   string    `json:"digest"`
	Modified time.Time `json:"modified_at"`
}

// Change is one write. Before and After are digests, empty where there was, or
// is, no file.
type Change struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Action string    `json:"action"` // create, append, replace, delete
	Path   string    `json:"path"`
	// Root is the notes' folder at that time: after the person chose another
	// one, the changes of the old are neither shown nor undone in it.
	Root   string `json:"root,omitempty"`
	By     string `json:"by"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Undone bool   `json:"undone,omitempty"`
}

// Store writes the notes of reader's folder. history is the directory its
// undo data is kept in; empty, nothing can be undone (a test).
type Store struct {
	reader  *vaultread.Reader
	history string
	mu      sync.Mutex
	now     func() time.Time
}

func New(reader *vaultread.Reader, history string) *Store {
	return &Store{reader: reader, history: history, now: time.Now}
}

// Reader is what the store finds its notes with.
func (s *Store) Reader() *vaultread.Reader { return s.reader }

// Root is the notes' folder.
func (s *Store) Root() string { return s.reader.ClonePath }

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func checkText(content string) error {
	if len(content) > MaxBytes {
		return ErrTooLarge
	}
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return ErrText
	}
	return nil
}

// Read is the note at path.
func (s *Store) Read(path string) (Note, error) {
	alias, full, err := s.reader.ResolveNote(path)
	if err != nil {
		return Note{}, err
	}
	data, modified, err := readFile(full)
	if err != nil {
		return Note{}, err
	}
	return Note{Path: alias, Content: string(data), Digest: digest(data), Modified: modified}, nil
}

func readFile(full string) ([]byte, time.Time, error) {
	info, err := os.Stat(full)
	if err != nil {
		return nil, time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return nil, time.Time{}, vaultread.ErrInvalidPath
	}
	if info.Size() > MaxBytes {
		return nil, time.Time{}, ErrTooLarge
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, time.Time{}, err
	}
	if err := checkText(string(data)); err != nil {
		return nil, time.Time{}, err
	}
	return data, info.ModTime(), nil
}

// Create writes a new note; ErrExists when there is one.
func (s *Store) Create(path, content, by string) (Change, error) {
	if err := checkText(content); err != nil {
		return Change{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	alias, full, err := s.reader.ResolveNew(path)
	if err != nil {
		return Change{}, err
	}
	if _, err := os.Lstat(full); err == nil {
		return Change{}, ErrExists
	}
	return s.apply(Change{Action: "create", Path: alias, By: by, After: digest([]byte(content))}, nil, func() error {
		return createFile(full, []byte(content))
	})
}

func createFile(full string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return ErrExists
	}
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(full)
	}
	return err
}

// Append adds text at the end of an existing note, on a line of its own.
func (s *Store) Append(path, text, by string) (Change, error) {
	return s.edit(path, "append", by, func(old []byte) (string, error) {
		body, eol := string(old), "\n"
		if strings.Contains(body, "\r\n") {
			eol = "\r\n"
		}
		text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		if strings.TrimSpace(text) == "" {
			return "", ErrText
		}
		if body != "" && !strings.HasSuffix(body, "\n") {
			body += eol
		}
		return body + strings.ReplaceAll(text, "\n", eol) + eol, nil
	})
}

// Replace gives an existing note a new text; base is the digest of the text
// the change was made on.
func (s *Store) Replace(path, content, base, by string) (Change, error) {
	return s.edit(path, "replace", by, func(old []byte) (string, error) {
		if digest(old) != base {
			return "", ErrStale
		}
		return content, nil
	})
}

func (s *Store) edit(path, action, by string, next func(old []byte) (string, error)) (Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	alias, full, err := s.reader.ResolveNote(path)
	if err != nil {
		return Change{}, err
	}
	old, _, err := readFile(full)
	if err != nil {
		return Change{}, err
	}
	content, err := next(old)
	if err != nil {
		return Change{}, err
	}
	if err := checkText(content); err != nil {
		return Change{}, err
	}
	c := Change{Action: action, Path: alias, By: by, Before: digest(old), After: digest([]byte(content))}
	if c.Before == c.After {
		return c, nil // nothing to write, nothing to undo
	}
	return s.apply(c, old, func() error { return overwrite(full, old, []byte(content)) })
}

// overwrite puts data in the place of old, read again on the same open file:
// a text another program saved meanwhile is not lost.
func overwrite(full string, old, data []byte) error {
	f, err := os.OpenFile(full, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return err
	}
	if !bytes.Equal(current, old) {
		return ErrStale
	}
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	if err := f.Truncate(int64(len(data))); err != nil {
		return err
	}
	return f.Sync()
}

// remove takes away a file that still holds old. It is moved to a hidden name
// first and read there: a text another program saved meanwhile is put back.
func remove(full string, old []byte) error {
	aside := filepath.Join(filepath.Dir(full), ".amadeus-"+newID())
	if err := os.Rename(full, aside); err != nil {
		return err
	}
	current, err := os.ReadFile(aside)
	if err == nil && bytes.Equal(current, old) {
		return os.Remove(aside)
	}
	// Link never replaces: with yet another file at full, both stay.
	if linkErr := os.Link(aside, full); linkErr == nil {
		_ = os.Remove(aside)
	} else if err = errors.Join(err, linkErr); err != nil {
		return fmt.Errorf("notes: a newer text is kept as %s: %w", filepath.Base(aside), err)
	}
	return errors.Join(err, ErrStale)
}

// Delete removes a note; its text stays in the history.
func (s *Store) Delete(path, base, by string) (Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	alias, full, err := s.reader.ResolveNote(path)
	if err != nil {
		return Change{}, err
	}
	old, _, err := readFile(full)
	if err != nil {
		return Change{}, err
	}
	if digest(old) != base {
		return Change{}, ErrStale
	}
	return s.apply(Change{Action: "delete", Path: alias, By: by, Before: base}, old, func() error { return remove(full, old) })
}

// apply records c, with the old text, and then does it: a change that cannot
// be recorded is not made. One that fails is taken off the record.
func (s *Store) apply(c Change, old []byte, write func() error) (Change, error) {
	c.ID, c.At, c.Root = newID(), s.now().UTC(), s.Root()
	if s.history == "" {
		return c, write()
	}
	list, err := s.load()
	if err != nil {
		return Change{}, err
	}
	if c.Before != "" {
		if err := writePrivate(s.textPath(c.ID), old); err != nil {
			return Change{}, fmt.Errorf("notes: history: %w", err)
		}
	}
	if err := s.save(append(list, c)); err != nil {
		_ = os.Remove(s.textPath(c.ID))
		return Change{}, err
	}
	if err := write(); err != nil {
		// A write cut in half keeps its record: the old text is needed.
		if errors.Is(err, ErrStale) || errors.Is(err, ErrExists) || c.Before == "" {
			if s.save(list) == nil {
				_ = os.Remove(s.textPath(c.ID))
			}
		}
		return Change{}, err
	}
	for _, gone := range list[:max(0, len(list)+1-maxChanges)] {
		_ = os.Remove(s.textPath(gone.ID))
	}
	return c, nil
}

// Changes are the latest changes, newest first.
func (s *Store) Changes(limit int) ([]Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return nil, err
	}
	list = slices.DeleteFunc(list, func(c Change) bool { return c.Root != s.Root() })
	slices.Reverse(list)
	return list[:min(len(list), max(limit, 0))], nil
}

// Undo takes a change back. It is refused (ErrStale) when the note is no
// longer as the change left it: what came after is not thrown away.
func (s *Store) Undo(id string) (Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.load()
	if err != nil {
		return Change{}, err
	}
	i := slices.IndexFunc(list, func(c Change) bool { return c.ID == id && c.Root == s.Root() })
	if i < 0 {
		return Change{}, ErrNoChange
	}
	c := list[i]
	if c.Undone {
		return Change{}, ErrUndone
	}
	var old []byte
	if c.Before != "" {
		if old, err = os.ReadFile(s.textPath(id)); err != nil {
			return Change{}, fmt.Errorf("notes: history: %w", err)
		}
		if digest(old) != c.Before {
			return Change{}, errors.New("notes: the kept text is damaged")
		}
	}
	if c.After == "" {
		_, full, err := s.reader.ResolveNew(c.Path)
		if err != nil {
			return Change{}, err
		}
		if err := createFile(full, old); errors.Is(err, ErrExists) {
			// Back already: an undo cut off before it was recorded.
			if current, _, err := readFile(full); err != nil || digest(current) != c.Before {
				return Change{}, ErrStale
			}
		} else if err != nil {
			return Change{}, err
		}
	} else {
		_, full, err := s.reader.ResolveNote(c.Path)
		if errors.Is(err, os.ErrNotExist) {
			if c.Before == "" { // gone already, as the undo wants it
				list[i].Undone = true
				return list[i], s.save(list)
			}
			return Change{}, ErrStale
		}
		if err != nil {
			return Change{}, err
		}
		current, _, err := readFile(full)
		if err != nil {
			return Change{}, err
		}
		switch now := digest(current); {
		case c.Before != "" && now == c.Before: // as above, already undone
		case now != c.After:
			return Change{}, ErrStale
		case c.Before == "":
			err = remove(full, current)
		default:
			err = overwrite(full, current, old)
		}
		if err != nil {
			return Change{}, err
		}
	}
	list[i].Undone = true
	return list[i], s.save(list)
}

func (s *Store) listPath() string          { return filepath.Join(s.history, "changes.json") }
func (s *Store) textPath(id string) string { return filepath.Join(s.history, "text", id+".md") }

func (s *Store) load() ([]Change, error) {
	if s.history == "" {
		return nil, nil
	}
	data, err := os.ReadFile(s.listPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("notes: history: %w", err)
	}
	var list []Change
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("notes: history: %w", err)
	}
	return list, nil
}

func (s *Store) save(list []Change) error {
	list = list[max(0, len(list)-maxChanges):]
	data, err := json.MarshalIndent(list, "", " ")
	if err == nil {
		err = writePrivate(s.listPath(), data)
	}
	if err != nil {
		return fmt.Errorf("notes: history: %w", err)
	}
	return nil
}

// writePrivate writes a history file whole or not at all, for the owner only.
func writePrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
