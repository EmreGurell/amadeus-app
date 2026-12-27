package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SettingFileName is the file the user's choice (desktop settings) is kept in,
// inside the gateway's harness state directory. It is closed to the cage: a
// command must not be able to switch its own cage off (H5.2e).
const SettingFileName = "sandbox-setting.json"

type settingFile struct {
	Mode string `json:"mode"`
}

// LoadSetting reads the saved mode. A missing file is not an error (found is
// false); a file that cannot be read or holds anything but off, auto or strict
// is, so the gateway never guesses at what the person chose.
func LoadSetting(path string) (mode Mode, found bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Off, false, nil
	}
	if err != nil {
		return Off, false, fmt.Errorf("sandbox setting: %w", err)
	}
	var f settingFile
	if err := json.Unmarshal(data, &f); err != nil {
		return Off, false, fmt.Errorf("sandbox setting: %w", err)
	}
	if f.Mode == "" {
		return Off, false, errors.New("sandbox setting: empty mode")
	}
	m, err := ParseMode(f.Mode)
	if err != nil {
		return Off, false, err
	}
	return m, true, nil
}

// SaveSetting writes the mode atomically (a temporary file in the same
// directory, then a rename) with owner-only permissions.
func SaveSetting(path string, mode Mode) error {
	if mode != Off && mode != Auto && mode != Strict {
		return fmt.Errorf("sandbox setting: unknown mode %q", mode)
	}
	data, err := json.Marshal(settingFile{Mode: string(mode)})
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".sandbox-setting-*")
	if err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }() // a no-op once renamed
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sandbox setting: %w", err)
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sandbox setting: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sandbox setting: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	return nil
}
