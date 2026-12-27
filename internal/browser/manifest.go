// Package browser runs a headless Chromium for the Browser tool (H9.1a): one
// caged process per chat, driven over a pipe (no port is opened), with a proxy of the gateway's own as
// its only way to the network.
package browser

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotInstalled is the fixed answer when the managed directory has no browser.
var ErrNotInstalled = errors.New("Tarayıcı kurulu değil.")

// Manifest is <browser-dir>/manifest.json, written by
// deploy/local/install-browser.sh. The path is absolute; nothing is looked up
// on PATH or among the person's own browsers.
type Manifest struct {
	Version  int `json:"version"`
	Chromium struct {
		Path    string `json:"path"`
		Release string `json:"release"`
	} `json:"chromium"`
}

const manifestMax = 64 << 10

// LoadManifest reads the manifest of dir.
func LoadManifest(dir string) (Manifest, error) {
	var m Manifest
	if !filepath.IsAbs(dir) {
		return m, ErrNotInstalled
	}
	name := filepath.Join(dir, "manifest.json")
	st, err := os.Stat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() > manifestMax {
		return m, ErrNotInstalled
	}
	data, err := os.ReadFile(name)
	if err != nil || json.Unmarshal(data, &m) != nil || m.Version != 1 || !filepath.IsAbs(m.Chromium.Path) {
		return Manifest{}, ErrNotInstalled
	}
	// The cage opens nothing else of the directory.
	if !strings.HasPrefix(filepath.Clean(m.Chromium.Path), filepath.Join(dir, "versions")+string(filepath.Separator)) {
		return Manifest{}, ErrNotInstalled
	}
	if st, err := os.Stat(m.Chromium.Path); err != nil || !st.Mode().IsRegular() {
		return Manifest{}, ErrNotInstalled
	}
	return m, nil
}
