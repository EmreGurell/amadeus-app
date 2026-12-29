package cliupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t       *testing.T
	prefix  string
	pkgJSON string
	// installedAfter is what package.json holds once the fake install ran.
	installedAfter string
	latest         string
	publishedAt    time.Time
	viewOut        string
	viewErr        error
	installErr     error
	busy           bool
	saysVersion    string
	vendor         []string
	writableErr    error
	realPath       string
	missing        map[string]bool
	environ        []string

	mu      sync.Mutex
	updated []string
	logs    []string
	calls   [][]string
	envs    [][]string
}

func newFixture(t *testing.T, installed string) *fixture {
	t.Helper()
	prefix := t.TempDir()
	f := &fixture{
		t: t, prefix: prefix, latest: "0.177.1",
		publishedAt: testNow.Add(-48 * time.Hour),
		missing:     map[string]bool{},
	}
	f.installedAfter = f.latest
	f.pkgJSON = filepath.Join(prefix, "lib", "node_modules", "@openai", "codex", "package.json")
	f.writePkg(installed)
	f.realPath = filepath.Join(prefix, "lib", "node_modules", "@openai", "codex", "bin", "codex.js")
	return f
}

func (f *fixture) writePkg(version string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.pkgJSON), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.pkgJSON, []byte(`{"name":"@openai/codex","version":"`+version+`"}`), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) view() string {
	if f.viewOut != "" {
		return f.viewOut
	}
	out, _ := json.Marshal(map[string]any{
		"dist-tags.latest": f.latest,
		"time":             map[string]string{"0.160.1": "2026-01-01T00:00:00.000Z", f.latest: f.publishedAt.Format(time.RFC3339)},
	})
	return string(out)
}

func (f *fixture) setBusy(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.busy = v
}

func (f *fixture) updater() *Updater {
	return New(Dependencies{
		LookPath: func(name string) (string, error) {
			if f.missing[name] {
				return "", errors.New("not found")
			}
			return "/fake/bin/" + name, nil
		},
		EvalSymlinks: func(p string) (string, error) {
			if strings.HasSuffix(p, "/codex") {
				return f.realPath, nil
			}
			return "/some/other/lib/node_modules/@anthropic-ai/claude-code/cli.js", nil
		},
		Exec: func(_ context.Context, path string, args []string, env []string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, append([]string{path}, args...))
			f.envs = append(f.envs, env)
			switch args[0] {
			case "--version":
				return []byte(f.saysVersion), nil
			case "view":
				if f.viewErr != nil {
					return nil, f.viewErr
				}
				return []byte(f.view()), nil
			case "install":
				if f.installErr != nil {
					return nil, f.installErr
				}
				f.writePkg(f.installedAfter)
			}
			return nil, nil
		},
		Now:      func() time.Time { return testNow },
		Environ:  func() []string { return f.environ },
		Writable: func(string) error { return f.writableErr },
		Busy: func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.busy
		},
		Install: func(_ context.Context, brand string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.vendor = append(f.vendor, brand)
			f.saysVersion = "codex-cli " + f.latest
			return nil
		},
		OnUpdated: func(brand string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.updated = append(f.updated, brand)
		},
		Logf: func(format string, args ...any) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.logs = append(f.logs, fmt.Sprintf(format, args...))
		},
	})
}

func (f *fixture) installCalls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]string
	for _, c := range f.calls {
		if len(c) > 1 && c[1] == "install" {
			out = append(out, c)
		}
	}
	return out
}

func codexStatus(t *testing.T, statuses []Status) Status {
	t.Helper()
	for _, s := range statuses {
		if s.Tool == "codex" {
			return s
		}
	}
	t.Fatal("no codex status")
	return Status{}
}

func TestUpdatesWhenNewerAndOldEnough(t *testing.T) {
	f := newFixture(t, "0.160.1")
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateUpToDate || st.InstalledVersion != "0.177.1" || st.UpdatedFrom != "0.160.1" || st.UpdatedAt.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	installs := f.installCalls()
	if len(installs) != 1 {
		t.Fatalf("install calls = %v", installs)
	}
	want := []string{"/fake/bin/npm", "install", "-g", "--prefix", f.prefix, "--no-audit", "--no-fund", "@openai/codex@0.177.1"}
	if strings.Join(installs[0], " ") != strings.Join(want, " ") {
		t.Fatalf("install = %v, want %v", installs[0], want)
	}
	if len(f.updated) != 1 || f.updated[0] != "codex" {
		t.Fatalf("OnUpdated = %v", f.updated)
	}
	if len(f.logs) != 1 || f.logs[0] != "cliupdate: codex 0.160.1 -> 0.177.1" {
		t.Fatalf("logs = %v", f.logs)
	}
}

func TestUpToDateInstallsNothing(t *testing.T) {
	f := newFixture(t, "0.177.1")
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateUpToDate || !st.UpdatedAt.IsZero() || len(f.installCalls()) != 0 || len(f.updated) != 0 {
		t.Fatalf("status = %+v calls = %v", st, f.calls)
	}
	// A newer install than npm's latest (a pulled release) is not a downgrade.
	f2 := newFixture(t, "0.178.0")
	st = codexStatus(t, f2.updater().CheckNow(context.Background()))
	if st.State != StateUpToDate || len(f2.installCalls()) != 0 {
		t.Fatalf("newer install: %+v", st)
	}
}

func TestVersionCompareIsNumeric(t *testing.T) {
	f := newFixture(t, "0.99.0")
	f.latest, f.installedAfter = "0.100.0", "0.100.0"
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.UpdatedFrom != "0.99.0" || st.InstalledVersion != "0.100.0" {
		t.Fatalf("status = %+v", st)
	}
}

func TestUnmanagedPathInstallsNothing(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.realPath = "/Applications/Codex.app/Contents/Resources/codex"
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateUnmanaged || st.Managed || st.Reason == "" || len(f.installCalls()) != 0 || st.CanInstall {
		t.Fatalf("status = %+v calls = %v", st, f.calls)
	}
}

func TestNativeInstallShowsItsVersionAndIsRenewedOnRequest(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.realPath = "/home/x/.local/share/codex/bin/codex"
	f.saysVersion = "codex-cli 0.160.1\n"
	u := f.updater()
	if _, err := u.Install(context.Background(), "codex"); !errors.Is(err, ErrNotOffered) {
		t.Fatalf("before a check: %v", err)
	}
	st := codexStatus(t, u.CheckNow(context.Background()))
	if st.State != StateUnmanaged || st.InstalledVersion != "0.160.1" || !st.CanInstall {
		t.Fatalf("status = %+v", st)
	}
	f.setBusy(true)
	all, err := u.Install(context.Background(), "codex")
	if st = codexStatus(t, all); err != nil || st.State != StateBusy || len(f.vendor) != 0 || !st.CanInstall {
		t.Fatalf("busy: %+v, %v", st, err)
	}
	f.setBusy(false)
	all, err = u.Install(context.Background(), "codex")
	if st = codexStatus(t, all); err != nil || st.InstalledVersion != "0.177.1" || st.UpdatedFrom != "0.160.1" || len(f.vendor) != 1 || f.vendor[0] != "codex" || len(f.updated) != 1 {
		t.Fatalf("installed: %+v, %v, %v", st, err, f.vendor)
	}
	if all, err = u.Install(context.Background(), "codex"); err != nil || codexStatus(t, all).State != StateUpToDate {
		t.Fatalf("again: %+v, %v", all, err)
	}
}

func TestWindowsNPMPrefix(t *testing.T) {
	for path, want := range map[string]string{
		`C:\Users\x\AppData\Roaming\npm\node_modules\@anthropic-ai\claude-code\bin\claude.exe`:                                  `C:\Users\x\AppData\Roaming\npm`,
		`C:\nodejs\node_modules\@openai\codex\node_modules\@openai\codex-win32-x64\vendor\x86_64-pc-windows-msvc\bin\codex.exe`: `C:\nodejs`,
		`C:\Users\x\.local\bin\claude.exe`:          "",
		`C:\Users\x\AppData\Roaming\npm\claude.CMD`: `C:\Users\x\AppData\Roaming\npm`,
		`C:\tools\other-claude.cmd`:                 "",
	} {
		if got, _ := windowsNPMPrefix(path, "claude"); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestMissingCommandIsUnmanaged(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.missing["codex"] = true
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateUnmanaged || len(f.calls) != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestUnwritablePrefixIsUnmanaged(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.writableErr = errors.New("permission denied")
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateUnmanaged || st.Managed || st.Reason == "" || st.InstalledVersion != "0.160.1" || len(f.calls) != 0 {
		t.Fatalf("status = %+v calls = %v", st, f.calls)
	}
}

func TestFreshReleaseWaits(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.publishedAt = testNow.Add(-23 * time.Hour)
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateWaiting || st.LatestVersion != "0.177.1" || len(f.installCalls()) != 0 {
		t.Fatalf("status = %+v", st)
	}
	// Exactly 24 hours old is old enough.
	f2 := newFixture(t, "0.160.1")
	f2.publishedAt = testNow.Add(-MinReleaseAge)
	st = codexStatus(t, f2.updater().CheckNow(context.Background()))
	if st.UpdatedFrom != "0.160.1" {
		t.Fatalf("24h old release: %+v", st)
	}
}

func TestBusyThenInstalls(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.busy = true
	u := f.updater()
	st := codexStatus(t, u.CheckNow(context.Background()))
	if st.State != StateBusy || st.LatestVersion != "0.177.1" || len(f.installCalls()) != 0 || len(f.updated) != 0 {
		t.Fatalf("busy status = %+v", st)
	}
	f.setBusy(false)
	st = codexStatus(t, u.CheckNow(context.Background()))
	if st.State != StateUpToDate || st.UpdatedFrom != "0.160.1" || len(f.updated) != 1 {
		t.Fatalf("after busy = %+v", st)
	}
}

func TestUpdateRecordSurvivesLaterChecks(t *testing.T) {
	f := newFixture(t, "0.160.1")
	u := f.updater()
	u.CheckNow(context.Background())
	st := codexStatus(t, u.CheckNow(context.Background()))
	if st.UpdatedFrom != "0.160.1" || st.UpdatedAt.IsZero() || st.State != StateUpToDate {
		t.Fatalf("status = %+v", st)
	}
}

func TestVersionNotReachedAfterInstallIsError(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.installedAfter = "0.160.1"
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateError || len(f.updated) != 0 || len(f.logs) != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestInstallFailureIsShortAndMasked(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.installErr = errors.New(strings.Repeat("npm ERR! noise\n", 100) + "npm ERR! token=sk-abcdefghijklmnopqrstuvwxyz0123456789 EACCES")
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateError || len(f.updated) != 0 {
		t.Fatalf("status = %+v", st)
	}
	if len([]rune(st.Reason)) > 340 {
		t.Fatalf("reason too long: %d", len([]rune(st.Reason)))
	}
	if strings.Contains(st.Reason, "sk-abcdefghijklmnopqrstuvwxyz") || !strings.Contains(st.Reason, "EACCES") {
		t.Fatalf("reason = %q", st.Reason)
	}
}

func TestBrokenNpmOutputIsError(t *testing.T) {
	for _, out := range []string{"not json", `{"dist-tags.latest":"0.177.1"}`, `{"dist-tags.latest":"0.177.1","time":{"0.177.1":"yesterday"}}`, `{"time":{}}`} {
		f := newFixture(t, "0.160.1")
		f.viewOut = out
		st := codexStatus(t, f.updater().CheckNow(context.Background()))
		if st.State != StateError || len(f.installCalls()) != 0 {
			t.Fatalf("output %q: status = %+v", out, st)
		}
	}
	f := newFixture(t, "0.160.1")
	f.viewErr = errors.New("ENOTFOUND registry")
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateError || len(f.installCalls()) != 0 {
		t.Fatalf("view error: %+v", st)
	}
}

func TestMissingNpmIsError(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.missing["npm"] = true
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateError || len(f.calls) != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestPrereleaseAndUnparsableVersionsAreNotInstalled(t *testing.T) {
	for _, latest := range []string{"0.178.0-alpha.1", "latest", "1.2", "0.178.0; rm -rf /"} {
		f := newFixture(t, "0.160.1")
		f.latest = latest
		st := codexStatus(t, f.updater().CheckNow(context.Background()))
		if st.State != StateError || len(f.installCalls()) != 0 {
			t.Fatalf("latest %q: status = %+v", latest, st)
		}
	}
	f := newFixture(t, "0.161.0-beta.2")
	st := codexStatus(t, f.updater().CheckNow(context.Background()))
	if st.State != StateError || len(f.installCalls()) != 0 {
		t.Fatalf("prerelease installed: %+v", st)
	}
}

func TestNpmEnvironmentIsAllowListed(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.environ = []string{
		"PATH=/usr/bin", "HOME=/home/x", "LANG=en_US.UTF-8", "TMPDIR=/tmp",
		"OPENAI_API_KEY=sk-secret", "AMADEUS_TOKEN=secret", "NODE_OPTIONS=--require=/evil.js", "npm_config_registry=http://evil",
	}
	f.updater().CheckNow(context.Background())
	if len(f.envs) == 0 {
		t.Fatal("npm was never run")
	}
	for _, env := range f.envs {
		joined := strings.Join(env, "\n")
		for _, bad := range []string{"OPENAI_API_KEY", "AMADEUS_TOKEN", "NODE_OPTIONS", "npm_config_registry"} {
			if strings.Contains(joined, bad) {
				t.Fatalf("%s leaked into npm env: %v", bad, env)
			}
		}
		for _, want := range []string{"PATH=/usr/bin", "HOME=/home/x", "LANG=en_US.UTF-8", "TMPDIR=/tmp"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s missing from npm env: %v", want, env)
			}
		}
	}
}

func TestOnUpdatedOnlyOnSuccess(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.installErr = errors.New("boom")
	f.updater().CheckNow(context.Background())
	if len(f.updated) != 0 {
		t.Fatalf("OnUpdated on failure: %v", f.updated)
	}
}

func TestStatusJSONShape(t *testing.T) {
	data, err := json.Marshal(Status{Tool: "codex", Package: "@openai/codex", State: StateUnmanaged})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"tool":"codex","package":"@openai/codex","managed":false,"state":"unmanaged"}` {
		t.Fatalf("json = %s", data)
	}
}

func TestStatusBeforeAnyCheckIsUnknown(t *testing.T) {
	statuses := newFixture(t, "0.160.1").updater().Status()
	if len(statuses) != 2 || statuses[0].Tool != "codex" || statuses[1].Tool != "claude" || statuses[0].State != StateUnknown {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestClaudeToolUsesItsPackage(t *testing.T) {
	prefix := t.TempDir()
	pkg := filepath.Join(prefix, "lib", "node_modules", "@anthropic-ai", "claude-code")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"version":"2.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var viewed []string
	u := New(Dependencies{
		LookPath: func(n string) (string, error) { return "/fake/" + n, nil },
		EvalSymlinks: func(p string) (string, error) {
			if strings.HasSuffix(p, "/claude") {
				return filepath.Join(pkg, "cli.js"), nil
			}
			return "/opt/Codex.app/codex", nil
		},
		Exec: func(_ context.Context, _ string, args []string, _ []string) ([]byte, error) {
			if args[0] == "--version" {
				return nil, nil
			}
			viewed = append(viewed, args[1])
			return []byte(`{"dist-tags.latest":"2.0.0","time":{"2.0.0":"2026-01-01T00:00:00Z"}}`), nil
		},
		Now: func() time.Time { return testNow }, Writable: func(string) error { return nil },
		Logf: func(string, ...any) {},
	})
	var claude Status
	for _, s := range u.CheckNow(context.Background()) {
		if s.Tool == "claude" {
			claude = s
		}
	}
	if claude.State != StateUpToDate || !claude.Managed || claude.Package != "@anthropic-ai/claude-code" {
		t.Fatalf("claude status = %+v", claude)
	}
	if len(viewed) != 1 || viewed[0] != "@anthropic-ai/claude-code" {
		t.Fatalf("npm view calls = %v", viewed)
	}
}

func TestRunChecksThenRetriesBusyTool(t *testing.T) {
	f := newFixture(t, "0.160.1")
	f.busy = true
	u := f.updater()
	u.deps.InitialDelay, u.deps.BusyRetry, u.deps.CheckInterval = time.Millisecond, 5*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { u.Run(ctx); close(done) }()
	waitFor(t, func() bool { return codexStatus(t, u.Status()).State == StateBusy })
	f.setBusy(false)
	waitFor(t, func() bool { return codexStatus(t, u.Status()).UpdatedFrom == "0.160.1" })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestPickReleaseTakesNewestOldEnoughBelowLatest(t *testing.T) {
	now := time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)
	times := map[string]string{
		"created":       "2025-01-01T00:00:00Z",
		"0.160.1":       "2026-10-05T18:33:51Z",
		"0.175.0":       "2026-12-09T02:00:04Z",
		"0.176.0":       "2026-12-10T19:58:49Z", // 26h old: newest that waited long enough
		"0.176.1":       "2026-12-11T04:51:01Z",
		"0.177.1":       "2026-12-11T05:58:30Z",
		"0.176.5-alpha": "2026-12-01T00:00:00Z", // prerelease
		"0.999.0":       "2026-11-01T00:00:00Z", // above latest: another tag's line
		"0.170.0":       "not a time",
	}
	got, ok := pickRelease("0.160.1", "0.177.1", times, now)
	if !ok || got != "0.176.0" {
		t.Fatalf("pickRelease = %q, %v; want 0.176.0", got, ok)
	}
	if got, ok := pickRelease("0.176.0", "0.177.1", times, now); ok {
		t.Fatalf("nothing old enough above the installed release, got %q", got)
	}
}
