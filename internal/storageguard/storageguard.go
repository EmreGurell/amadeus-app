// Package storageguard notices when macOS cuts the gateway's access to its own
// state directory (under ~/Documents): every file there then answers "operation
// not permitted" until the app is relaunched. It only observes; it never
// touches the directory beyond one small probe file.
package storageguard

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// ProbeFileName is the fixed name of the file the probe writes and removes.
const ProbeFileName = ".storage-probe"

// DefaultInterval is how often Run probes.
const DefaultInterval = 15 * time.Second

// failuresToBlock is how many probes in a row must fail before the state flips
// to blocked; one success flips it back.
const failuresToBlock = 2

// Probe checks the directory and returns the error it met, nil when it is fine.
type Probe func() error

// DirProbe opens dir for listing, then writes and removes a small file in it.
func DirProbe(dir string) Probe {
	return func() error {
		f, err := os.Open(dir)
		if err != nil {
			return err
		}
		_, err = f.Readdirnames(1)
		closeErr := f.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		path := filepath.Join(dir, ProbeFileName)
		if err := os.WriteFile(path, []byte("ok"), 0o600); err != nil {
			return err
		}
		return os.Remove(path)
	}
}

// Monitor keeps the last verdict of the probe.
type Monitor struct {
	probe    Probe
	interval time.Duration
	logf     func(string, ...any)

	mu       sync.Mutex // guards fails and the verdict change
	fails    int
	blocked  atomic.Bool
	inflight atomic.Bool
}

// New builds a monitor. A nil logf is silent; a zero interval is DefaultInterval.
func New(probe Probe, interval time.Duration, logf func(string, ...any)) *Monitor {
	if interval <= 0 {
		interval = DefaultInterval
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Monitor{probe: probe, interval: interval, logf: logf}
}

// Blocked reports the current verdict. A nil monitor is never blocked.
func (m *Monitor) Blocked() bool {
	return m != nil && m.blocked.Load()
}

// Check runs one probe and updates the verdict. Only a permission error counts
// as a failure: a full disk or a missing directory is something else and counts
// as access that works.
func (m *Monitor) Check() {
	err := m.probe()
	m.mu.Lock()
	defer m.mu.Unlock()
	if errors.Is(err, fs.ErrPermission) {
		m.fails++
		if m.fails >= failuresToBlock && !m.blocked.Load() {
			m.blocked.Store(true)
			m.logf("storageguard: state directory access lost (permission denied)")
		}
		return
	}
	m.fails = 0
	if m.blocked.Load() {
		m.blocked.Store(false)
		m.logf("storageguard: state directory access restored")
	}
}

// Run probes every interval until ctx ends. A probe that hangs is not joined by
// a second one; the ticks while it hangs are skipped.
func (m *Monitor) Run(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !m.inflight.CompareAndSwap(false, true) {
				continue
			}
			go func() {
				defer m.inflight.Store(false)
				m.Check()
			}()
		}
	}
}
