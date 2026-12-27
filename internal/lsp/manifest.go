package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNotInstalled is the fixed answer when the managed directory lacks the
// language's programs. It says nothing else: no path, no hint at the files.
var ErrNotInstalled = errors.New("Dil desteği kurulu değil.")

// Manifest is <lsp-dir>/manifest.json, written by deploy/local/install-lsp.sh.
// Every path is absolute; nothing is looked up on PATH or in a project.
type Manifest struct {
	Version int `json:"version"`
	Go      struct {
		Gopls string `json:"gopls"`
		Go    string `json:"go"`
	} `json:"go"`
	TypeScript struct {
		Node     string `json:"node"`
		Server   string `json:"server"`
		Tsserver string `json:"tsserver"`
	} `json:"typescript"`
}

const manifestMax = 64 << 10

// LoadManifest reads the manifest of dir. A missing file, or one the person
// did not write for this version, is ErrNotInstalled.
func LoadManifest(dir string) (Manifest, error) {
	var m Manifest
	if dir == "" || !filepath.IsAbs(dir) {
		return m, ErrNotInstalled
	}
	f, err := os.Open(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return m, ErrNotInstalled
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > manifestMax {
		return m, ErrNotInstalled
	}
	dec := json.NewDecoder(f)
	if err := dec.Decode(&m); err != nil || m.Version != 1 {
		return Manifest{}, ErrNotInstalled
	}
	return m, nil
}

// Programs are the files a language needs, in manifest order.
func (m Manifest) programs(lang Lang) []string {
	switch lang {
	case LangGo:
		return []string{m.Go.Gopls, m.Go.Go}
	case LangTS:
		return []string{m.TypeScript.Node, m.TypeScript.Server, m.TypeScript.Tsserver}
	}
	return nil
}

// Check refuses a manifest the call may not use: a program that is not an
// absolute path to an existing regular file, or one (or the directory itself)
// that lies inside the working directory, where the agent can write.
func (m Manifest) Check(lang Lang, dir, workRoot string) error {
	progs := m.programs(lang)
	if len(progs) == 0 {
		return ErrNotInstalled
	}
	if workRoot != "" && inside(workRoot, dir) {
		return fmt.Errorf("dil sunucusu dizini çalışma dizininin içinde, kullanılmaz")
	}
	for _, p := range progs {
		if p == "" || !filepath.IsAbs(p) {
			return ErrNotInstalled
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return ErrNotInstalled
		}
		st, err := os.Stat(real)
		if err != nil || !st.Mode().IsRegular() {
			return ErrNotInstalled
		}
		if workRoot != "" && (inside(workRoot, p) || inside(workRoot, real)) {
			return fmt.Errorf("dil sunucusu programı çalışma dizininin içinde, kullanılmaz")
		}
	}
	return nil
}

// inside: path is root or under it, by name and with symlinks resolved on both.
func inside(root, path string) bool {
	if within(filepath.Clean(root), filepath.Clean(path)) {
		return true
	}
	rr, err1 := filepath.EvalSymlinks(root)
	pr, err2 := filepath.EvalSymlinks(path)
	return err1 == nil && err2 == nil && within(rr, pr)
}
