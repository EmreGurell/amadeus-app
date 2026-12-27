package tools

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Spill (H2.3a): a tool output that does not fit its budget is written in
// full to a file the session can page through with Read, instead of being
// lost. Layout:
//
//	<root>/<session>/<tool>-<call>-<random>.log
//
// The root lives in the harness state directory and is shared by every
// session; each session gets its own subdirectory, and only that directory is
// added to the session's Workdir - as a READ-ONLY root, so Read/Grep reach it,
// no tool can write there, and another session's files stay out of reach.
const (
	// SpillMaxFileBytes caps one spill file. A command that prints more keeps
	// running; the file just stops growing and says where it stopped.
	SpillMaxFileBytes int64 = 64 << 20
	// SpillRetention is how long a spill file is kept. Swept when a root is
	// opened (gateway or `amadeus chat` start).
	SpillRetention = 7 * 24 * time.Hour
	// spillSweepLimit bounds one sweep, so a huge leftover tree cannot stall
	// startup; the next start continues where this one stopped.
	spillSweepLimit = 10_000
)

// SpillTarget is where one session's spill files go. The zero value means
// spill is off: tools still apply the head + tail policy, the marker just
// names no file.
type SpillTarget struct {
	Dir string
	// MaxBytes caps one file; <= 0 means SpillMaxFileBytes.
	MaxBytes int64
	// root is the SpillRoot Dir was made under (SpillRoot.Session). Only a
	// target that knows its root may recreate a missing Dir.
	root string
}

// SpillRoot is the shared spill directory.
type SpillRoot struct {
	dir      string
	maxBytes int64
}

// OpenSpillRoot creates (0700) the root dir and sweeps files older than
// SpillRetention. A sweep problem is logged and skipped - it costs disk, not
// the session.
func OpenSpillRoot(dir string) (*SpillRoot, error) {
	return openSpillRoot(dir, time.Now(), SpillRetention)
}

func openSpillRoot(dir string, now time.Time, retention time.Duration) (*SpillRoot, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("tools: spill dizini boş")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("tools: spill dizini %q: %w", dir, err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("tools: spill dizini %q: %w", abs, err)
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return nil, fmt.Errorf("tools: spill dizini %q: %w", abs, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("tools: spill dizini %q: %w", abs, err)
	}
	root := &SpillRoot{dir: real}
	root.sweep(now.Add(-retention))
	return root, nil
}

// Dir returns the resolved root directory.
func (r *SpillRoot) Dir() string { return r.dir }

// SetMaxFileBytes overrides the per-file cap (tests).
func (r *SpillRoot) SetMaxFileBytes(n int64) { r.maxBytes = n }

// Session creates (0700) and returns the spill target of one session.
//
// The directory name is a readable prefix plus a hash of the exact session id
// (spillSessionName), so two different ids never share a directory - a
// shared directory would let one session read the other's output. An empty
// id gets a random name: such a session has no stable identity to share
// files with.
func (r *SpillRoot) Session(sessionID string) (SpillTarget, error) {
	if r == nil {
		return SpillTarget{}, errors.New("tools: spill kökü yok")
	}
	target := SpillTarget{Dir: filepath.Join(r.dir, spillSessionName(sessionID)), MaxBytes: r.maxBytes, root: r.dir}
	if err := ensureSpillSessionDir(target); err != nil {
		return SpillTarget{}, err
	}
	return target, nil
}

// spillSessionName is "<prefix>-<hash>". The prefix is only for a human
// reading the directory: lower-case ASCII letters, digits, '-' and '_' of
// the id (anything else becomes '_'), at most spillNamePrefixMax bytes. The
// hash is 96 bits of SHA-256 over the id's exact bytes, in lower-case hex.
//
// Every name carries the hash, so ids that clean to the same prefix ("a b"
// and "a_b"), ids that look like another id's name, and ids differing only in
// case ("ABC"/"abc", which a case-insensitive file system would fold) all get
// different hashes; the hash itself is lower-case and so is never folded.
// Dots are not kept, so no name is "." or ".." or hidden.
func spillSessionName(id string) string {
	if id == "" {
		return "anon-" + randomHex(12)
	}
	var b strings.Builder
	for _, r := range id {
		if b.Len() >= spillNamePrefixMax {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		default:
			b.WriteByte('_')
		}
	}
	sum := sha256.Sum256([]byte(id))
	return b.String() + "-" + hex.EncodeToString(sum[:12])
}

const spillNamePrefixMax = 48

// ensureSpillSessionDir makes sure target.Dir is a real 0700 directory
// directly under its spill root, recreating it when missing: `amadeus chat`
// and the gateway share one root, and either's startup sweep may remove an
// empty session directory the other is still using. A Dir that is a symlink
// (or anything but a directory), or that is not directly under the root, is
// refused - the spill file is never written through it.
func ensureSpillSessionDir(target SpillTarget) error {
	if target.root != "" {
		if filepath.Dir(target.Dir) != target.root {
			return fmt.Errorf("tools: spill oturum dizini kökün altında değil: %s", target.Dir)
		}
		if err := os.Mkdir(target.Dir, 0o700); err != nil && !os.IsExist(err) {
			return fmt.Errorf("tools: spill oturum dizini: %w", err)
		}
	}
	info, err := os.Lstat(target.Dir)
	if err != nil {
		return fmt.Errorf("tools: spill oturum dizini: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("tools: spill oturum yolu dizin değil: %s", target.Dir)
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// sweep removes spill files older than cutoff, then session directories left
// empty and themselves older than cutoff. Bounded by spillSweepLimit entries.
func (r *SpillRoot) sweep(cutoff time.Time) {
	sessions, err := os.ReadDir(r.dir)
	if err != nil {
		log.Printf("tools: spill süpürmesi: %v", err)
		return
	}
	seen := 0
	for _, session := range sessions {
		if seen >= spillSweepLimit {
			return
		}
		seen++
		if !session.IsDir() {
			continue
		}
		dir := filepath.Join(r.dir, session.Name())
		// The dir's own age is read before any file in it is removed: a
		// removal bumps the dir's mtime to now.
		dirInfo, err := os.Lstat(dir)
		if err != nil {
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			log.Printf("tools: spill süpürmesi: %v", err)
			continue
		}
		remaining := len(files)
		for _, file := range files {
			if seen >= spillSweepLimit {
				return
			}
			seen++
			info, err := file.Info()
			if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
				continue
			}
			if err := os.Remove(filepath.Join(dir, file.Name())); err != nil {
				log.Printf("tools: spill süpürmesi: %v", err)
				continue
			}
			remaining--
		}
		if remaining > 0 {
			continue
		}
		if dirInfo.ModTime().Before(cutoff) {
			// Remove, not RemoveAll: a file created since ReadDir keeps it.
			if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
				log.Printf("tools: spill süpürmesi: %v", err)
			}
		}
	}
}

// spillFile is one open spill file. Writes past max are dropped and the
// file gets a closing note instead.
type spillFile struct {
	f       *os.File
	path    string
	max     int64
	written int64
	capped  bool
	err     error
}

// SpillFileStem names a spill file after its tool and, when the provider gave
// one, its call id. A random suffix is always added on top (openSpillFile):
// CLI transports restart call numbering every turn, so an id alone collides.
func SpillFileStem(tool, callID string) string {
	stem := strings.ToLower(tool)
	if stem == "" {
		stem = "output"
	}
	var b strings.Builder
	for _, r := range callID {
		if b.Len() >= 40 {
			break
		}
		if r < 0x80 && (r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		stem += "-" + b.String()
	}
	return stem
}

func openSpillFile(target SpillTarget, stem string) (*spillFile, error) {
	max := target.MaxBytes
	if max <= 0 {
		max = SpillMaxFileBytes
	}
	if stem == "" {
		stem = "output"
	}
	if err := ensureSpillSessionDir(target); err != nil {
		return nil, err
	}
	name := stem + "-" + randomHex(6) + ".log"
	path := filepath.Join(target.Dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &spillFile{f: f, path: path, max: max}, nil
}

func (s *spillFile) write(p []byte) {
	if s.err != nil || s.capped {
		return
	}
	if room := s.max - s.written; int64(len(p)) > room {
		p = p[:room]
		s.capped = true
	}
	n, err := s.f.Write(p)
	s.written += int64(n)
	s.err = err
}

func (s *spillFile) close() error {
	if s.capped && s.err == nil {
		_, s.err = fmt.Fprintf(s.f, "\n[... çıktı %s sınırında kesildi; komut çalışmaya devam etti, sonrası bu dosyada yok]\n", formatSize(s.max))
	}
	if err := s.f.Close(); s.err == nil {
		s.err = err
	}
	if s.err != nil {
		// A partial file named nowhere is only clutter.
		_ = os.Remove(s.path)
	}
	return s.err
}

// WriteSpillFile writes data as one new file in the session's spill directory
// and returns its path: same directory, same 0600 permissions, same size cap
// and same retention sweep as a tool's spilled output, so Read and Grep reach
// it exactly the way they reach a long Bash output. The harness writes the
// conversation it is about to compact here (H2.7a). An error leaves no file.
func WriteSpillFile(target SpillTarget, stem string, data []byte) (string, error) {
	if target.Dir == "" {
		return "", errors.New("tools: spill kapalı")
	}
	f, err := openSpillFile(target, stem)
	if err != nil {
		return "", err
	}
	f.write(data)
	if err := f.close(); err != nil {
		return "", err
	}
	return f.path, nil
}

// ConfigureSpill sets where this session's tools write their full output.
// Gateway-side configuration, never model input.
func (w *Workdir) ConfigureSpill(target SpillTarget) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.spill = target
}

// Spill returns the session's spill target (zero when spill is off).
func (w *Workdir) Spill() SpillTarget {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.spill
}
