// Package conversation persists completed native harness conversations.
package conversation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/harness"
)

// ErrNotFound is returned when a session has no completed conversation yet.
var ErrNotFound = errors.New("conversation: konuşma bulunamadı")

// Store keeps one full-fidelity harness conversation per session.
type Store struct {
	dir string
}

// NewStore opens (and creates) the directory conversations are kept in.
func NewStore(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("conversation: dizin gerekli")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("conversation: dizin oluşturulamadı: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("conversation: dizin izinleri ayarlanamadı: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Dir reports where conversations are stored.
func (s *Store) Dir() string { return s.dir }

// ErrExists is returned by Create when sessionID already has a conversation.
var ErrExists = errors.New("conversation: oturumun konuşması zaten var")

// CheckSessionID reports whether sessionID can name a conversation: the key
// rule every stored session follows.
func CheckSessionID(sessionID string) error {
	_, err := fileName(sessionID)
	return err
}

// Save atomically replaces the completed conversation for sessionID.
func (s *Store) Save(sessionID string, messages []harness.Message) error {
	return s.write(sessionID, messages, false)
}

// Create writes the first conversation of sessionID and fails with ErrExists
// when it already has one, even against a concurrent writer: the file appears
// complete or not at all, and never replaces another (a branch, H2.8d).
func (s *Store) Create(sessionID string, messages []harness.Message) error {
	return s.write(sessionID, messages, true)
}

// Remove deletes the conversation of sessionID; a missing one is not an
// error.
func (s *Store) Remove(sessionID string) error {
	name, err := fileName(sessionID)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("conversation: silinemedi: %w", err)
	}
	return nil
}

func (s *Store) write(sessionID string, messages []harness.Message, exclusive bool) error {
	name, err := fileName(sessionID)
	if err != nil {
		return err
	}
	data, err := harness.MarshalMessages(messages)
	if err != nil {
		return fmt.Errorf("conversation: konuşma serileştirilemedi: %w", err)
	}
	data = append(data, '\n')

	// A killed process must leave either the old complete conversation or the
	// new one. A half-written file would make a valid session unresumable.
	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("conversation: geçici dosya açılamadı: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("conversation: yazılamadı: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("conversation: izinler ayarlanamadı: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("conversation: kapatılamadı: %w", err)
	}
	if exclusive {
		// A hard link never replaces an existing name, unlike rename.
		if err := os.Link(tmpName, filepath.Join(s.dir, name)); err != nil {
			if errors.Is(err, os.ErrExist) {
				return ErrExists
			}
			return fmt.Errorf("conversation: oluşturulamadı: %w", err)
		}
		return nil
	}
	if err := os.Rename(tmpName, filepath.Join(s.dir, name)); err != nil {
		return fmt.Errorf("conversation: yerine taşınamadı: %w", err)
	}
	return nil
}

// Load restores one completed conversation without losing tool-call links.
func (s *Store) Load(sessionID string) ([]harness.Message, error) {
	name, err := fileName(sessionID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("conversation: okunamadı: %w", err)
	}
	messages, err := harness.UnmarshalMessages(data)
	if err != nil {
		return nil, fmt.Errorf("conversation: %s çözümlenemedi: %w", name, err)
	}
	return messages, nil
}

func fileName(sessionID string) (string, error) {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return "", fmt.Errorf("conversation: oturum kimliği gerekli")
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return "", fmt.Errorf("conversation: geçersiz oturum kimliği %q", sessionID)
		}
	}
	if strings.Trim(id, ".") == "" {
		return "", fmt.Errorf("conversation: geçersiz oturum kimliği %q", sessionID)
	}
	return id + ".json", nil
}
