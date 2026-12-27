package memoryreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// settingBody is setting.json. Enabled is a pointer so a file without the
// field is told apart from "false".
type settingBody struct {
	Enabled *bool `json:"enabled"`
}

// LoadSetting reads the person's switch in dir. A missing file is the
// default, on. A file that cannot be read or understood counts as OFF
// (the person may have turned it off, and a broken file must not turn the
// writing back on); the returned error says why, for the log.
func LoadSetting(dir string) (enabled bool, err error) {
	data, readErr := os.ReadFile(filepath.Join(dir, settingFile))
	if errors.Is(readErr, os.ErrNotExist) {
		return true, nil
	}
	if readErr != nil {
		return false, readErr
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var body settingBody
	if err := dec.Decode(&body); err != nil {
		return false, err
	}
	if dec.More() || body.Enabled == nil {
		return false, errors.New("memoryreview: setting.json is not {\"enabled\": bool}")
	}
	return *body.Enabled, nil
}

// saveSetting writes the switch.
func saveSetting(dir string, enabled bool) error {
	return writeJSONAtomic(dir, settingFile, settingBody{Enabled: &enabled})
}
