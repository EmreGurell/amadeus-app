package providerusage

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"time"

	"amadeus/internal/accounts"
)

const cacheTTL = 5 * time.Minute
const forcedRefreshInterval = time.Minute

type Dependencies struct {
	ConfigBaseDir string
	Now           func() time.Time
	Timeout       time.Duration
	Probe         func(context.Context, accounts.Account) Quota
}
type entry struct {
	account      accounts.Account
	home         string
	quota        Quota
	lastAttempt  time.Time
	inFlight     bool
	cancel       context.CancelFunc
	done         chan struct{}
	revision     uint64
	predecessors []<-chan struct{}
}
type Service struct {
	now     func() time.Time
	timeout time.Duration
	probe   func(context.Context, accounts.Account) Quota
	mu      sync.Mutex
	entries map[string]*entry
	flights map[string]map[*entry]bool
	running map[string]int
	slots   chan struct{}
	base    string
}

func New(d Dependencies) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Timeout <= 0 {
		d.Timeout = 20 * time.Second
	}
	if d.ConfigBaseDir == "" {
		d.ConfigBaseDir = accounts.DefaultConfigBaseDir
	}
	s := &Service{base: d.ConfigBaseDir, now: d.Now, timeout: d.Timeout, entries: map[string]*entry{}, flights: map[string]map[*entry]bool{}, running: map[string]int{}, slots: make(chan struct{}, 2)}
	s.probe = d.Probe
	if s.probe == nil {
		s.probe = newCLIProbe(d.ConfigBaseDir)
	}
	return s
}
func supported(a accounts.Account) bool {
	return !a.Local && a.ConfigEnv != "" && (a.Brand == "claude" || a.Brand == "codex") && (a.Auth == "" || a.Auth == accounts.AuthSubscriptionCLI)
}
func (s *Service) getEntry(a accounts.Account) *entry {
	home := s.configHome(a)
	e := s.entries[a.ID]
	if e == nil || !sameCredentials(e.account, a) || e.home != home {
		if e != nil && e.cancel != nil {
			e.cancel()
		}
		e = &entry{account: a, home: home, quota: emptyQuota("unavailable")}
		s.entries[a.ID] = e
	}
	return e
}

// Account aliases and symlinks must share turn/probe coordination, just as the
// CLIs share the resolved config directory. Invalid configs stay account-local.
func (s *Service) configHome(a accounts.Account) string {
	dir, err := accounts.ResolveConfigDir(s.base, a)
	if err != nil {
		return "account:" + a.ID
	}
	home := dir.Path
	if canonical, err := filepath.EvalSymlinks(home); err == nil {
		home = canonical
	}
	return "home:" + home
}

// Snapshot never waits for a CLI. Last values survive failed/background probes.
func (s *Service) Snapshot(a accounts.Account, force bool) Quota {
	if !supported(a) {
		return emptyQuota("unsupported")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.getEntry(a)
	age := s.now().Sub(e.lastAttempt)
	latest := e.lastAttempt
	if e.quota.QuotaUpdatedAt != nil && e.quota.QuotaUpdatedAt.After(latest) {
		latest = *e.quota.QuotaUpdatedAt
	}
	due := latest.IsZero() || s.now().Sub(latest) >= cacheTTL || (force && (e.lastAttempt.IsZero() || age >= forcedRefreshInterval))
	if s.running[e.home] == 0 && !e.inFlight && due {
		ctx, cancel := context.WithCancel(context.Background())
		e.lastAttempt = s.now()
		e.cancel = cancel
		e.done = make(chan struct{})
		e.inFlight = true
		e.predecessors = nil
		if s.flights[e.home] == nil {
			s.flights[e.home] = map[*entry]bool{}
		}
		for previous := range s.flights[e.home] {
			e.predecessors = append(e.predecessors, previous.done)
		}
		s.flights[e.home][e] = true
		e.quota.Stale = true
		go s.refresh(ctx, e, e.revision)
	}
	q := e.quota
	if q.QuotaUpdatedAt != nil && s.now().Sub(*q.QuotaUpdatedAt) >= cacheTTL {
		q.Stale = true
	}
	q.Windows = append([]Window{}, q.Windows...)
	return q
}
func (s *Service) refresh(ctx context.Context, e *entry, revision uint64) {
	defer e.cancel()
	// Bound all queueing separately; a CLI gets its full budget only after the
	// predecessor, home lock and global probe slot have been acquired.
	queueCtx, cancelQueue := context.WithTimeout(ctx, s.timeout)
	defer cancelQueue()
	for _, done := range e.predecessors {
		select {
		case <-done:
		case <-queueCtx.Done():
			s.finishSkipped(e)
			return
		}
	}
	if e.account.Brand == "codex" {
		release, ok := lockHome(queueCtx, e.home)
		if ok {
			defer release()
		} else {
			s.finishSkipped(e)
			return
		}
	}
	q := emptyQuota("unavailable")
	attempted := false
	select {
	case s.slots <- struct{}{}:
		s.mu.Lock()
		allowed := s.running[e.home] == 0 && queueCtx.Err() == nil && s.entries[e.account.ID] == e
		if allowed {
			attempted = true
		}
		s.mu.Unlock()
		if allowed {
			cancelQueue()
			probeCtx, cancelProbe := context.WithTimeout(ctx, s.timeout)
			q = s.probe(probeCtx, e.account)
			cancelProbe()
		}
		<-s.slots
	case <-queueCtx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if attempted && e.revision == revision {
		if q.QuotaState == "ok" {
			now := s.now().UTC()
			q.QuotaUpdatedAt = &now
			q.Stale = false
		} else if q.QuotaState != "unsupported" {
			q.Windows = e.quota.Windows
			q.ProviderQuotaKnown = e.quota.ProviderQuotaKnown
			q.QuotaUpdatedAt = e.quota.QuotaUpdatedAt
			q.Stale = true
		}
		e.quota = q
	}
	e.inFlight = false
	delete(s.flights[e.home], e)
	close(e.done)
}

// BeginTurn cancels and joins an existing probe before the turn can spawn.
// Counts cover all aliases of a canonical home without an early release.
func (s *Service) BeginTurn(a accounts.Account) func() {
	home := s.configHome(a)
	s.mu.Lock()
	s.running[home]++
	var pending []<-chan struct{}
	for e := range s.flights[home] {
		e.cancel()
		pending = append(pending, e.done)
	}
	s.mu.Unlock()
	for _, done := range pending {
		<-done
	}
	var once sync.Once
	return func() { once.Do(func() { s.mu.Lock(); s.running[home]--; s.mu.Unlock() }) }
}
func (s *Service) ObserveClaude(a accounts.Account, data json.RawMessage, at time.Time) {
	if !supported(a) {
		return
	}
	var info struct {
		Windows json.RawMessage `json:"unifiedWindows"`
	}
	if json.Unmarshal(data, &info) != nil {
		return
	}
	windows := claudeWindows(info.Windows, true)
	if len(windows) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.getEntry(a)
	if e.quota.QuotaUpdatedAt != nil && at.Before(*e.quota.QuotaUpdatedAt) {
		return
	}
	// A live event may contain only one window; preserve other known windows.
	for _, old := range e.quota.Windows {
		found := false
		for _, w := range windows {
			if w.Kind == old.Kind && w.Label == old.Label {
				found = true
				break
			}
		}
		if !found {
			windows = append(windows, old)
		}
	}
	at = at.UTC()
	e.revision++
	e.quota = Quota{ProviderQuotaKnown: true, Windows: windows, QuotaState: "ok", QuotaUpdatedAt: &at}
}

// FullWindow is the router's usage window lookup (router.WithUsageWindows,
// L1): of a's windows known now, the one used up (100%) whose reset is still
// ahead, the latest-resetting when several are. It reads what is cached and
// never starts a probe.
func (s *Service) FullWindow(a accounts.Account) (string, time.Time, bool) {
	if !supported(a) {
		return "", time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[a.ID]
	if e == nil || !sameCredentials(e.account, a) {
		return "", time.Time{}, false
	}
	now := s.now()
	kind, resets := "", time.Time{}
	for _, w := range e.quota.Windows {
		if w.PercentUsed < 100 || w.ResetsAt == nil || !w.ResetsAt.After(now) {
			continue
		}
		if kind == "" || w.ResetsAt.After(resets) {
			kind, resets = w.Kind, *w.ResetsAt
		}
	}
	return kind, resets, kind != ""
}

func sameCredentials(a, b accounts.Account) bool {
	return a.ID == b.ID && a.Brand == b.Brand && a.Command == b.Command && a.ConfigEnv == b.ConfigEnv && a.ConfigPath == b.ConfigPath && a.Auth == b.Auth
}

func (s *Service) finishSkipped(e *entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.inFlight = false
	delete(s.flights[e.home], e)
	close(e.done)
}
