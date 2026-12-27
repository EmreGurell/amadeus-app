package providerusage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

func usageAccount(t *testing.T, brand string) accounts.Account {
	t.Helper()
	cmd, err := filepath.Abs("testdata/usage-cli.py")
	if err != nil {
		t.Fatal("fixture path")
	}
	env := "CLAUDE_CONFIG_DIR"
	if brand == "codex" {
		env = "CODEX_HOME"
	}
	return accounts.Account{ID: brand, Brand: brand, Command: cmd, ConfigEnv: env, ConfigPath: t.TempDir()}
}
func waitFor(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("bounded wait timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
func (s *Service) inFlight(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[id] != nil && s.entries[id].inFlight
}
func waitQuota(t *testing.T, s *Service, a accounts.Account) Quota {
	t.Helper()
	s.Snapshot(a, false)
	waitFor(t, func() bool { return !s.inFlight(a.ID) })
	return s.Snapshot(a, false)
}
func TestCLIProtocolsAndFailures(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		for _, mode := range []string{"ok", "unsupported", "error", "auth", "timeout", "exit", "unknown", "missing"} {
			if brand == "codex" && (mode == "unsupported" || mode == "missing") {
				continue
			}
			t.Run(brand+"/"+mode, func(t *testing.T) {
				a := usageAccount(t, brand)
				if os.WriteFile(filepath.Join(a.ConfigPath, "mode"), []byte(mode), 0600) != nil {
					t.Fatal("fixture write")
				}
				// Only the "timeout" fixture needs a short budget. The others reply
				// within tens of ms once Python is up, but the first cold start
				// alone took ~220ms of the old 300ms, so load turned claude/ok
				// into a spurious "unavailable".
				budget := 10 * time.Second
				if mode == "timeout" {
					budget = 300 * time.Millisecond
				}
				s := New(Dependencies{Timeout: budget})
				q := waitQuota(t, s, a)
				expected := "unavailable"
				if mode == "ok" {
					expected = "ok"
				}
				if mode == "auth" {
					expected = "auth_expired"
				}
				if mode == "unsupported" {
					expected = "unsupported"
				}
				if q.QuotaState != expected {
					t.Fatalf("state = %s, want %s", q.QuotaState, expected)
				}
				b, _ := json.Marshal(q)
				if strings.Contains(string(b), "synthetic-private") {
					t.Fatal("diagnostic leaked")
				}
				if mode == "ok" {
					count, pct := 3, 23.0
					if brand == "codex" {
						count, pct = 2, 12
					}
					if len(q.Windows) != count || q.Windows[0].PercentUsed != pct || q.Windows[0].ResetsAt == nil || q.Windows[0].ResetsAt.Unix() != 1792458000 || q.Windows[0].WindowMinutes != 300 || q.Stale || q.QuotaUpdatedAt == nil {
						t.Fatal("mapping failed")
					}
				}
			})
		}
	}
}
func TestCacheThrottleLiveAndStale(t *testing.T) {
	a := usageAccount(t, "claude")
	var seconds atomic.Int64
	seconds.Store(1792458000)
	var calls atomic.Int32
	var fail atomic.Bool
	s := New(Dependencies{Now: func() time.Time { return time.Unix(seconds.Load(), 0) }, Probe: func(context.Context, accounts.Account) Quota {
		calls.Add(1)
		if fail.Load() {
			return emptyQuota("unavailable")
		}
		return Quota{QuotaState: "ok", ProviderQuotaKnown: true, Windows: []Window{{Kind: "five_hour", PercentUsed: 25}}}
	}})
	waitQuota(t, s, a)
	a.Active = true
	s.Snapshot(a, true)
	seconds.Add(59)
	s.Snapshot(a, true)
	if calls.Load() != 1 {
		t.Fatal("forced refresh before 60s")
	}
	seconds.Add(1)
	s.Snapshot(a, true)
	waitFor(t, func() bool { return !s.inFlight(a.ID) })
	if calls.Load() != 2 {
		t.Fatal("force refresh missing")
	}
	seconds.Add(299)
	s.Snapshot(a, false)
	if calls.Load() != 2 {
		t.Fatal("cache expired early")
	}
	seconds.Add(1)
	waitQuota(t, s, a)
	if calls.Load() != 3 {
		t.Fatal("5 minute cache missing")
	}
	s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1792458000},"seven_day":{"utilization":0.73}}}`), time.Unix(seconds.Load()+1, 0))
	q := s.Snapshot(a, false)
	if q.Windows[0].PercentUsed != 42 || q.Windows[1].PercentUsed != 73 || q.QuotaUpdatedAt.Unix() != seconds.Load()+1 {
		t.Fatal("live mapping failed")
	}
	fail.Store(true)
	seconds.Add(301)
	q = waitQuota(t, s, a)
	if !q.Stale || !q.ProviderQuotaKnown || q.Windows[0].PercentUsed != 42 {
		t.Fatal("last value lost")
	}
}
func TestProbeConcurrencyAndHomeSerialization(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "two slots", true: "same home"}[shared], func(t *testing.T) {
			started := make(chan struct{}, 4)
			release := make(chan struct{})
			var active, max atomic.Int32
			s := New(Dependencies{Timeout: time.Second, Probe: func(ctx context.Context, _ accounts.Account) Quota {
				n := active.Add(1)
				defer active.Add(-1)
				for old := max.Load(); n > old; old = max.Load() {
					if max.CompareAndSwap(old, n) {
						break
					}
				}
				started <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
				return emptyQuota("unavailable")
			}})
			a := usageAccount(t, "codex")
			for i, id := range []string{"a", "b", "c", "d"} {
				b := a
				b.ID = id
				if !shared {
					b.ConfigPath = t.TempDir()
				}
				_ = i
				s.Snapshot(b, false)
			}
			want := int32(2)
			if shared {
				want = 1
			}
			waitFor(t, func() bool { return active.Load() == want })
			time.Sleep(30 * time.Millisecond)
			if max.Load() != want {
				t.Error("probe concurrency violated")
			}
			close(release)
			waitFor(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				for _, e := range s.entries {
					if e.inFlight {
						return false
					}
				}
				return true
			})
		})
	}
}
func TestNoProbeDuringTurnAndCancelExistingProbe(t *testing.T) {
	a := usageAccount(t, "claude")
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	s := New(Dependencies{Probe: func(ctx context.Context, _ accounts.Account) Quota {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return emptyQuota("unavailable")
	}})
	end := s.BeginTurn(a)
	for i := 0; i < 5; i++ {
		s.Snapshot(a, true)
	}
	if calls.Load() != 0 || s.inFlight(a.ID) {
		t.Fatal("probe ran during turn")
	}
	end()
	s.Snapshot(a, true)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe not started")
	}
	done := make(chan func(), 1)
	go func() { done <- s.BeginTurn(a) }()
	select {
	case finish := <-done:
		if s.inFlight(a.ID) {
			t.Fatal("turn overlapped probe")
		}
		finish()
	case <-time.After(time.Second):
		t.Fatal("probe not canceled")
	}
}
func TestUnsupportedAndMissingCLI(t *testing.T) {
	a := usageAccount(t, "claude")
	a.Command = filepath.Join(t.TempDir(), "missing")
	s := New(Dependencies{})
	if waitQuota(t, s, a).QuotaState != "unavailable" {
		t.Fatal("missing CLI")
	}
	for _, a := range []accounts.Account{{Brand: "ollama", Local: true}, {Brand: "claude"}, {Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", Auth: accounts.AuthAPIKey}} {
		if s.Snapshot(a, true).QuotaState != "unsupported" {
			t.Fatal("unsupported")
		}
	}
}

func TestLiveFeedAvoidsProbeAndRejectsOlderUpdates(t *testing.T) {
	a := usageAccount(t, "claude")
	var calls atomic.Int32
	now := time.Unix(1792458000, 0)
	s := New(Dependencies{Now: func() time.Time { return now }, Probe: func(context.Context, accounts.Account) Quota { calls.Add(1); return emptyQuota("unavailable") }})
	s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.42}}}`), now)
	s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.12}}}`), now.Add(-time.Second))
	q := s.Snapshot(a, false)
	if q.Stale || s.inFlight(a.ID) || calls.Load() != 0 || q.Windows[0].PercentUsed != 42 {
		t.Fatal("fresh live data triggered probe or regressed")
	}
}
func TestLiveEventWinsOverInFlightProbe(t *testing.T) {
	a := usageAccount(t, "claude")
	started := make(chan struct{})
	release := make(chan struct{})
	s := New(Dependencies{Probe: func(context.Context, accounts.Account) Quota {
		close(started)
		<-release
		return Quota{QuotaState: "ok", ProviderQuotaKnown: true, Windows: []Window{{Kind: "five_hour", PercentUsed: 1}}}
	}})
	s.Snapshot(a, false)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe not started")
	}
	s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.42}}}`), time.Now())
	close(release)
	waitFor(t, func() bool { return !s.inFlight(a.ID) })
	if s.Snapshot(a, false).Windows[0].PercentUsed != 42 {
		t.Fatal("probe overwrote live data")
	}
}
func TestCLIStderrAuthentication(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			a := usageAccount(t, brand)
			if os.WriteFile(filepath.Join(a.ConfigPath, "mode"), []byte("stderr-auth"), 0600) != nil {
				t.Fatal("fixture write")
			}
			if waitQuota(t, New(Dependencies{}), a).QuotaState != "auth_expired" {
				t.Fatal("CLI login error must be classified")
			}
		})
	}
}

func TestProbeKillsDescendantsOnSuccessAndTimeout(t *testing.T) {
	for _, mode := range []string{"child-success", "child-timeout"} {
		t.Run(mode, func(t *testing.T) {
			a := usageAccount(t, "claude")
			if os.WriteFile(filepath.Join(a.ConfigPath, "mode"), []byte(mode), 0600) != nil {
				t.Fatal("fixture write")
			}
			s := New(Dependencies{Timeout: 200 * time.Millisecond})
			q := waitQuota(t, s, a)
			want := "ok"
			if mode == "child-timeout" {
				want = "unavailable"
			}
			if q.QuotaState != want {
				t.Fatal("unexpected probe result")
			}
			if _, err := os.Stat(filepath.Join(a.ConfigPath, "child-started")); err != nil {
				t.Fatal("descendant fixture did not start")
			}
			time.Sleep(450 * time.Millisecond)
			if _, err := os.Stat(filepath.Join(a.ConfigPath, "survived")); !os.IsNotExist(err) {
				t.Fatal("descendant survived process group cleanup")
			}
		})
	}
}

func TestTurnWaitsForRetiringProbeAfterAccountChange(t *testing.T) {
	a := usageAccount(t, "claude")
	started := make(chan struct{}, 2)
	cleanup := make(chan struct{})
	var calls atomic.Int32
	s := New(Dependencies{Probe: func(ctx context.Context, _ accounts.Account) Quota {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		<-cleanup
		return emptyQuota("unavailable")
	}})
	s.Snapshot(a, false)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe not started")
	}
	a.Command += "-changed"
	s.Snapshot(a, false)
	done := make(chan func(), 1)
	go func() { done <- s.BeginTurn(a) }()
	select {
	case end := <-done:
		end()
		close(cleanup)
		t.Fatal("turn started before retiring CLI was reaped")
	case <-time.After(40 * time.Millisecond):
	}
	close(cleanup)
	select {
	case end := <-done:
		end()
	case <-time.After(time.Second):
		t.Fatal("turn stayed blocked")
	}
	if calls.Load() != 1 {
		t.Fatal("account identity change overlapped probes")
	}
}

// The live get_usage response mixes window objects with lists and booleans;
// one non-object sibling used to void every window (found live 2026-10-19).
func TestClaudeWindowsToleratesNonObjectSiblings(t *testing.T) {
	data := json.RawMessage(`{"five_hour":{"utilization":16,"resets_at":"2026-10-19T05:49:59.786195+00:00"},` +
		`"seven_day":{"utilization":76,"resets_at":"2026-10-20T11:00:00+00:00"},"seven_day_opus":null,` +
		`"limits":[{"kind":"weekly_scoped"}],"model_scoped":[],"member_dashboard_available":false,` +
		`"extra_usage":{"is_enabled":false,"daily":null}}`)
	windows := claudeWindows(data, false)
	if len(windows) != 2 || windows[0].Kind != "five_hour" || windows[0].PercentUsed != 16 || windows[1].PercentUsed != 76 || windows[1].ResetsAt == nil {
		t.Fatalf("windows = %+v", windows)
	}
}

func TestTurnsCoordinateAcrossCanonicalHomeAliases(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			a := usageAccount(t, brand)
			b := a
			b.ID += "-alias"
			b.ConfigPath = filepath.Join(t.TempDir(), "alias")
			if err := os.Symlink(a.ConfigPath, b.ConfigPath); err != nil {
				t.Fatal("create config alias")
			}
			t.Run("running turn blocks alias probe", func(t *testing.T) {
				var calls atomic.Int32
				s := New(Dependencies{ConfigBaseDir: t.TempDir(), Probe: func(context.Context, accounts.Account) Quota {
					calls.Add(1)
					return emptyQuota("unavailable")
				}})
				end := s.BeginTurn(a)
				defer end()
				s.Snapshot(b, true)
				waitFor(t, func() bool { return !s.inFlight(b.ID) })
				if calls.Load() != 0 {
					t.Fatal("alias probe ran during a turn in the same canonical home")
				}
			})
			t.Run("turn cancels and joins alias probe", func(t *testing.T) {
				started := make(chan struct{})
				var stopped atomic.Bool
				s := New(Dependencies{ConfigBaseDir: t.TempDir(), Probe: func(ctx context.Context, _ accounts.Account) Quota {
					close(started)
					<-ctx.Done()
					stopped.Store(true)
					return emptyQuota("unavailable")
				}})
				defer func() { s.BeginTurn(a)() }()
				s.Snapshot(a, false)
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("probe not started")
				}
				end := s.BeginTurn(b)
				defer end()
				if !stopped.Load() || s.inFlight(a.ID) {
					t.Fatal("turn returned before alias probe stopped")
				}
			})
			t.Run("alias turns retain shared count", func(t *testing.T) {
				var calls atomic.Int32
				s := New(Dependencies{ConfigBaseDir: t.TempDir(), Probe: func(context.Context, accounts.Account) Quota {
					calls.Add(1)
					return emptyQuota("unavailable")
				}})
				endA, endB := s.BeginTurn(a), s.BeginTurn(b)
				endA()
				endA() // Releasing one turn twice must not release the other.
				defer endB()
				s.Snapshot(a, true)
				waitFor(t, func() bool { return !s.inFlight(a.ID) })
				if calls.Load() != 0 {
					t.Fatal("probe ran before every alias turn ended")
				}
				endB()
				waitQuota(t, s, a)
				if calls.Load() != 1 {
					t.Fatal("probe did not resume after shared turns ended")
				}
			})
		})
	}
}

func TestQueuedProbeGetsFullTimeoutAfterSlot(t *testing.T) {
	const budget = 500 * time.Millisecond
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	a := usageAccount(t, "claude")
	queued := a
	queued.ID += "-queued"
	queued.ConfigPath = t.TempDir()
	s := New(Dependencies{ConfigBaseDir: t.TempDir(), Timeout: budget, Probe: func(ctx context.Context, account accounts.Account) Quota {
		if account.ID != queued.ID {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		} else {
			timer := time.NewTimer(350 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return emptyQuota("unavailable")
			}
		}
		return Quota{QuotaState: "ok", ProviderQuotaKnown: true}
	}})
	for i := 0; i < 2; i++ {
		blocker := a
		if i == 1 {
			blocker.ID += "-second"
			blocker.ConfigPath = t.TempDir()
		}
		s.Snapshot(blocker, false)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("probe slots were not occupied")
		}
	}
	s.Snapshot(queued, false)
	time.Sleep(250 * time.Millisecond)
	close(release)
	waitFor(t, func() bool { return !s.inFlight(queued.ID) })
	if q := s.Snapshot(queued, false); q.QuotaState != "ok" || q.Stale {
		t.Fatal("queue wait consumed the queued probe's execution budget")
	}
}

func TestProbeQueueWaitIsBounded(t *testing.T) {
	a := usageAccount(t, "claude")
	var calls atomic.Int32
	s := New(Dependencies{Timeout: 50 * time.Millisecond, Probe: func(context.Context, accounts.Account) Quota {
		calls.Add(1)
		return Quota{QuotaState: "ok"}
	}})
	// Keep both slots occupied beyond the queue budget.
	s.slots <- struct{}{}
	s.slots <- struct{}{}
	defer func() { <-s.slots; <-s.slots }()
	s.Snapshot(a, false)
	waitFor(t, func() bool { return !s.inFlight(a.ID) })
	if calls.Load() != 0 || !s.Snapshot(a, false).Stale {
		t.Fatal("queue timeout must finish without executing a probe")
	}
}

func TestTurnCoordinationUsesResolvedHome(t *testing.T) {
	a := usageAccount(t, "claude")
	b := a
	b.ID += "-alias"
	base := t.TempDir()
	// Derived config directories take precedence over the recorded path. Both
	// records deliberately point elsewhere, while their derived homes coincide.
	home := t.TempDir()
	for _, account := range []accounts.Account{a, b} {
		if err := os.Symlink(home, filepath.Join(base, account.ID)); err != nil {
			t.Fatal("create derived config alias")
		}
	}
	b.ConfigPath = t.TempDir()
	var calls atomic.Int32
	s := New(Dependencies{ConfigBaseDir: base, Probe: func(context.Context, accounts.Account) Quota {
		calls.Add(1)
		return emptyQuota("unavailable")
	}})
	end := s.BeginTurn(a)
	defer end()
	s.Snapshot(b, false)
	waitFor(t, func() bool { return !s.inFlight(b.ID) })
	if calls.Load() != 0 {
		t.Fatal("turn coordination ignored the resolved derived home")
	}
}

func TestQuotaExpiresDuringRunningTurn(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			a := usageAccount(t, brand)
			var seconds atomic.Int64
			seconds.Store(1792458000)
			var calls atomic.Int32
			s := New(Dependencies{Now: func() time.Time { return time.Unix(seconds.Load(), 0) }, Probe: func(context.Context, accounts.Account) Quota {
				calls.Add(1)
				return Quota{QuotaState: "ok", ProviderQuotaKnown: true, Windows: []Window{{Kind: "five_hour", PercentUsed: 25}}}
			}})
			initial := waitQuota(t, s, a)
			end := s.BeginTurn(a)
			defer end()
			seconds.Add(int64(cacheTTL/time.Second) - 1)
			if s.Snapshot(a, false).Stale {
				t.Fatal("successful quota expired before TTL")
			}
			seconds.Add(1)
			q := s.Snapshot(a, true)
			if !q.Stale || !q.ProviderQuotaKnown || !q.QuotaUpdatedAt.Equal(*initial.QuotaUpdatedAt) || q.Windows[0].PercentUsed != 25 {
				t.Fatal("expired quota must retain values and become stale during a turn")
			}
			if calls.Load() != 1 || s.inFlight(a.ID) {
				t.Fatal("expired quota started a probe during a turn")
			}
			if brand == "claude" {
				s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.42}}}`), time.Unix(seconds.Load(), 0))
				if q := s.Snapshot(a, false); q.Stale || q.Windows[0].PercentUsed != 42 {
					t.Fatal("fresh live event did not clear staleness during a turn")
				}
			}
		})
	}
}

// L1: the router's lookup gives the full window with a reset still ahead (the
// latest one when several are full), from what is cached, without a probe.
func TestFullWindow(t *testing.T) {
	a := usageAccount(t, "claude")
	var calls atomic.Int32
	now := time.Unix(1792458000, 0)
	s := New(Dependencies{Now: func() time.Time { return now }, Probe: func(context.Context, accounts.Account) Quota { calls.Add(1); return emptyQuota("unavailable") }})
	if _, _, ok := s.FullWindow(a); ok {
		t.Fatal("a window before any data")
	}
	s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1792460000}}}`), now)
	if _, _, ok := s.FullWindow(a); ok {
		t.Fatal("a window that is not full")
	}
	s.ObserveClaude(a, json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":1792460000},"seven_day":{"utilization":1.0,"resetsAt":1792900000},"seven_day_opus":{"utilization":1,"resetsAt":1792000000}}}`), now.Add(time.Second))
	kind, resets, ok := s.FullWindow(a)
	if !ok || kind != "weekly" || resets.Unix() != 1792900000 {
		t.Fatalf("full window %q %v %v", kind, resets, ok)
	}
	if calls.Load() != 0 || s.inFlight(a.ID) {
		t.Fatal("the lookup probed")
	}
	if _, _, ok := s.FullWindow(accounts.Account{ID: "x", Brand: "ollama", Local: true}); ok {
		t.Fatal("unsupported account")
	}
}
