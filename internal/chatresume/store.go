package chatresume

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// store is the intents' directory: one JSON file per chat, named by a hash of
// its chat id (the id itself never reaches a path), 0600 in a 0700 directory,
// written to a temporary file, synced and renamed into place, and the
// directory synced after, so a file is either the old one or the new one.
type store struct {
	dir string
	// failWrite, set by tests, fails a write before it touches the disk.
	failWrite func(Intent) error
	// fs is the file system the write goes through; tests swap it to fail
	// each step after the temporary file exists.
	fs fileOps
}

// fileOps are the file operations of a write.
type fileOps interface {
	CreateTemp(dir, pattern string) (tempFile, error)
	Rename(oldpath, newpath string) error
	Remove(name string) error
	SyncDir(dir string) error
}

// tempFile is the part of *os.File a write uses.
type tempFile interface {
	Name() string
	Chmod(mode os.FileMode) error
	Write(p []byte) (int, error)
	Sync() error
	Close() error
}

type osFileOps struct{}

func (osFileOps) CreateTemp(dir, pattern string) (tempFile, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	return f, nil
}
func (osFileOps) Rename(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }
func (osFileOps) Remove(name string) error             { return os.Remove(name) }
func (osFileOps) SyncDir(dir string) error             { return syncDir(dir) }

var intentFileName = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

const tempPrefix = ".intent-"

func openStore(dir string) (*store, error) {
	if dir == "" {
		return nil, errors.New("chatresume: directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// A directory made earlier with wider permissions is narrowed.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	return &store{dir: dir, fs: osFileOps{}}, nil
}

// fileKey is the file name stem of chatID's intent.
func fileKey(chatID string) string {
	sum := sha256.Sum256([]byte("chatresume\x00" + chatID))
	return hex.EncodeToString(sum[:])
}

func (s *store) path(key string) string { return filepath.Join(s.dir, key+".json") }

func (s *store) write(in Intent) error {
	_, err := s.writeCommitted(in)
	return err
}

// writeCommitted is write that also says whether the record is on disk
// despite the error: true only when the rename happened and the directory
// sync after it failed (the new file is in place, its entry not yet known
// durable). Every other failure leaves the old file as it was.
func (s *store) writeCommitted(in Intent) (committed bool, err error) {
	if s.failWrite != nil {
		if err := s.failWrite(in.clone()); err != nil {
			return false, err
		}
	}
	data, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	f, err := s.fs.CreateTemp(s.dir, tempPrefix+"*")
	if err != nil {
		return false, err
	}
	// After a successful rename there is nothing left to remove.
	defer s.fs.Remove(f.Name())
	if err = f.Chmod(0o600); err != nil {
		f.Close()
		return false, err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return false, err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return false, err
	}
	if err = f.Close(); err != nil {
		return false, err
	}
	if err = s.fs.Rename(f.Name(), s.path(fileKey(in.ChatID))); err != nil {
		return false, err
	}
	if err = s.fs.SyncDir(s.dir); err != nil {
		return true, err
	}
	return true, nil
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // a directory cannot be flushed there
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *store) remove(chatID string) error {
	err := os.Remove(s.path(fileKey(chatID)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// loaded is what the directory holds: the intents it could read, and the file
// keys of those it could not (damaged, an unknown version, not matching their
// name). Those are left as they are: never fired, never removed, never
// overwritten.
type loaded struct {
	intents map[string]Intent // by chat id
	broken  map[string]string // file key -> why
}

func (s *store) load() (loaded, error) {
	out := loaded{intents: make(map[string]Intent), broken: make(map[string]string)}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return out, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, tempPrefix) || !entry.Type().IsRegular() || !intentFileName.MatchString(name) {
			continue
		}
		key := strings.TrimSuffix(name, ".json")
		data, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			out.broken[key] = "unreadable"
			continue
		}
		var in Intent
		if err := json.Unmarshal(data, &in); err != nil {
			out.broken[key] = "not json"
			continue
		}
		if err := in.problem(); err != nil {
			out.broken[key] = err.Error()
			continue
		}
		if fileKey(in.ChatID) != key {
			out.broken[key] = "name does not match its chat"
			continue
		}
		out.intents[in.ChatID] = in
	}
	return out, nil
}

func (l loaded) String() string {
	return fmt.Sprintf("%d intent(s), %d unreadable", len(l.intents), len(l.broken))
}
