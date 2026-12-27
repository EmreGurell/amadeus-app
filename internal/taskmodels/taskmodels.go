// Package taskmodels keeps which model does a side job of the native loop
// instead of the conversation's own model (H3.2a). Today there is one job:
// writing a compaction's summary.
//
// "Task model" / "yan iş modeli", not "role": internal/roles is the CLI
// router's orchestration roles (roles.yaml), something else entirely.
//
// The setting lives in its own file under the gateway's state directory, not
// in user-profile.json: that file's reader refuses unknown fields, so a field
// added there would make an older gateway binary - the one a rollback goes
// back to - fail every turn. This reader is the other way round: it ignores
// what it does not know, and keeps it when it writes.
package taskmodels

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// FileName is the setting file's name inside a state directory.
const FileName = "task-models.json"

// compactionKey is the file's key for the compaction job.
const compactionKey = "compaction"

// Context window bounds a setting may name. Below the minimum no summary
// request fits next to its answer (the summary's output cap alone is 8 000
// tokens); above the maximum the number is a typo.
const (
	MinContextWindow = 16_384
	MaxContextWindow = 10_000_000
)

// Compaction is the model that writes compaction summaries.
type Compaction struct {
	AccountID string `json:"account_id"`
	Model     string `json:"model"`
	// ContextWindow is the model's window in tokens as the user stated it;
	// 0 when not stated (the engine then asks what it knows about the
	// model).
	ContextWindow int `json:"context_window,omitempty"`
}

// Length bounds of the names a setting holds, in characters. The model name
// is free text on purpose: LM Studio and most custom OpenAI-compatible
// endpoints list no models, or cannot while offline, so it is not checked
// against a catalog - only its shape is.
const (
	MaxModelLength     = 200
	MaxAccountIDLength = 200
)

// Validate checks the shape of c; whether the account exists and can serve
// it is the caller's question. Its messages never repeat the values.
func (c Compaction) Validate() error {
	if err := validName(c.AccountID, "hesap", MaxAccountIDLength); err != nil {
		return err
	}
	if err := validName(c.Model, "model", MaxModelLength); err != nil {
		return err
	}
	if c.ContextWindow != 0 && (c.ContextWindow < MinContextWindow || c.ContextWindow > MaxContextWindow) {
		return fmt.Errorf("bağlam penceresi %d ile %d token arasında olmalı", MinContextWindow, MaxContextWindow)
	}
	return nil
}

// validName refuses an empty (after trimming) name, one longer than max
// characters, and one holding a control character or a line or paragraph
// separator: the name goes into request bodies, logs and a settings row.
func validName(name, what string, max int) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("%s boş olamaz", what)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("%s geçerli UTF-8 değil", what)
	}
	if utf8.RuneCountInString(name) > max {
		return fmt.Errorf("%s en çok %d karakter olabilir", what, max)
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return fmt.Errorf("%s denetim karakteri ya da satır sonu içeremez", what)
		}
	}
	return nil
}

// Store is the setting file. Safe for concurrent use. A nil Store has no
// setting.
type Store struct {
	path string
	mu   sync.Mutex
	// warned is the last problem logged, so a broken file is said once and
	// not on every turn.
	warned string
}

// NewStore returns the store at path.
func NewStore(path string) *Store { return &Store{path: path} }

// Path is the file the store reads and writes.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Load returns the compaction setting; ok false when none is set. A missing
// file is no setting; an unreadable or malformed one is an error.
func (s *Store) Load() (Compaction, bool, error) {
	if s == nil || s.path == "" {
		return Compaction{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := s.read()
	if err != nil {
		return Compaction{}, false, err
	}
	return decodeCompaction(raw)
}

// Compaction is Load for a turn: any problem with the file means "not set",
// logged once (Warn), never an error - a broken setting must not fail a turn.
func (s *Store) Compaction() (Compaction, bool) {
	c, ok, err := s.Load()
	if err != nil {
		s.Warn("yan iş modeli ayarı okunamadı, sıkıştırma ana modelle yapılacak: " + err.Error())
		return Compaction{}, false
	}
	return c, ok
}

// Warn logs msg unless it is the last message this store logged.
func (s *Store) Warn(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.warned == msg {
		return
	}
	s.warned = msg
	log.Printf("taskmodels: %s", msg)
}

// SetCompaction stores c, keeping every other key of the file as it was.
func (s *Store) SetCompaction(c Compaction) error {
	if err := c.Validate(); err != nil {
		return err
	}
	c.AccountID, c.Model = strings.TrimSpace(c.AccountID), strings.TrimSpace(c.Model)
	value, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.update(func(raw map[string]json.RawMessage) { raw[compactionKey] = value })
}

// ClearCompaction removes the compaction setting.
func (s *Store) ClearCompaction() error {
	return s.update(func(raw map[string]json.RawMessage) { delete(raw, compactionKey) })
}

func (s *Store) update(change func(map[string]json.RawMessage)) error {
	if s == nil || s.path == "" {
		return errors.New("yan iş modeli ayar dosyası yapılandırılmadı")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := s.read()
	var corrupt *corruptError
	switch {
	case errors.As(err, &corrupt):
		// Not JSON at all: nothing in it can be kept, and refusing would
		// leave the setting broken with no way to fix it from the app. Any
		// JSON object, a newer binary's included, decodes above.
		log.Printf("taskmodels: %s bozuk, yeni ayarla değiştiriliyor: %v", FileName, err)
		raw = map[string]json.RawMessage{}
	case err != nil:
		return err
	}
	change(raw)
	if err := s.write(raw); err != nil {
		return err
	}
	s.warned = ""
	return nil
}

// read returns the file's top-level keys; an empty map when it does not exist.
func (s *Store) read() (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s okunamadı: %w", FileName, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, &corruptError{fmt.Errorf("%s çözümlenemedi: %w", FileName, err)}
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, &corruptError{fmt.Errorf("%s çözümlenemedi: birden çok JSON değeri", FileName)}
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	return raw, nil
}

// corruptError is a file that is not one JSON object.
type corruptError struct{ err error }

func (e *corruptError) Error() string { return e.err.Error() }
func (e *corruptError) Unwrap() error { return e.err }

// decodeCompaction reads the compaction key; unknown fields inside it are
// ignored (a newer binary may have added some).
func decodeCompaction(raw map[string]json.RawMessage) (Compaction, bool, error) {
	value, ok := raw[compactionKey]
	if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return Compaction{}, false, nil
	}
	var c Compaction
	if err := json.Unmarshal(value, &c); err != nil {
		return Compaction{}, false, fmt.Errorf("%s: %s çözümlenemedi: %w", FileName, compactionKey, err)
	}
	c.AccountID, c.Model = strings.TrimSpace(c.AccountID), strings.TrimSpace(c.Model)
	if err := c.Validate(); err != nil {
		return Compaction{}, false, fmt.Errorf("%s: %s geçersiz: %w", FileName, compactionKey, err)
	}
	return c, true, nil
}

// write replaces the file atomically with a private 0600 one (the pattern of
// agents.UserProfileStore).
func (s *Store) write(raw map[string]json.RawMessage) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("ayar dizini oluşturulamadı: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(s.path)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("geçici ayar dosyası oluşturulamadı: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("ayar dosyası izinleri ayarlanamadı: %w", err)
	}
	enc := json.NewEncoder(tmp)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("ayar yazılamadı: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("ayar diske yazılamadı: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("geçici ayar dosyası kapatılamadı: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("ayar dosyası değiştirilemedi: %w", err)
	}
	return nil
}
