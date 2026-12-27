package chatresume

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreFilesArePrivateAndNamedByHash(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "chat-resume")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, _ := openTest(t, dir, newFakeClock(t0), nil)
	escape := "../../" + "escape/../x"
	mustArm(t, s, plan(escape, "turn-1", t0.Add(time.Hour)))

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, want 0700", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("want one file, got %v", entries)
	}
	name := entries[0].Name()
	if !intentFileName.MatchString(name) || strings.Contains(name, "escape") || name != fileKey(escape)+".json" {
		t.Fatalf("file name %q is not the chat id's hash", name)
	}
	fi, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, want 0600", fi.Mode().Perm())
	}
	// Nothing reached the parent: the id did not become a path.
	parentEntries, _ := os.ReadDir(parent)
	if len(parentEntries) != 1 {
		t.Fatalf("the parent holds more than the store: %v", parentEntries)
	}
	var stored Intent
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, name)), &stored); err != nil || stored.ChatID != escape {
		t.Fatalf("stored intent %+v, %v", stored, err)
	}
}

func TestStoreWriteFailureLeavesTheOldFile(t *testing.T) {
	dir := t.TempDir()
	s, _ := openTest(t, dir, newFakeClock(t0), nil)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	path := filepath.Join(dir, fileKey("c1")+".json")
	before := readFile(t, path)

	s.store.failWrite = func(Intent) error { return errors.New("disk full") }
	if _, err := s.Cancel("c1", in.Revision, "x"); err == nil {
		t.Fatal("cancel succeeded although the write failed")
	}
	if got := readFile(t, path); !bytes.Equal(got, before) {
		t.Fatal("a failed write changed the file")
	}
	if got := mustGet(t, s, "c1"); got.Status != StatusArmed || got.Revision != in.Revision {
		t.Fatalf("memory moved without the disk: %+v", got)
	}
	// A temporary file a crash left behind is never read as an intent.
	if err := os.WriteFile(filepath.Join(dir, tempPrefix+"123"), []byte(`{"version":1,"status":"arm`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.store.failWrite = nil
	l, err := s.store.load()
	if err != nil || len(l.intents) != 1 || len(l.broken) != 0 {
		t.Fatalf("load: %v, %v", l, err)
	}
}

func TestBrokenAndUnknownVersionFilesAreNeverFiredRemovedOrOverwritten(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	seed, _ := openTest(t, dir, clock, nil)
	// A valid due intent of a newer format.
	future := Intent{Version: FormatVersion + 1, Revision: 1, Status: StatusArmed, ChatID: "c-new", LimitTurnID: "turn-n",
		RetryAt: t0.Add(-time.Minute), RetrySource: SourceProvider, FireAt: t0.Add(-time.Minute + Grace),
		CreatedAt: t0.Add(-time.Hour), ChangedAt: t0.Add(-time.Hour), ClientMessageID: ClientMessageIDFor("turn-n")}
	if err := seed.store.write(future); err != nil {
		t.Fatal(err)
	}
	secret := "SECRET-PROMPT-TEXT"
	damaged := filepath.Join(dir, fileKey("c-bad")+".json")
	if err := os.WriteFile(damaged, []byte(`{"version":1,"status":"armed","recipe":"`+secret), 0o600); err != nil {
		t.Fatal(err)
	}
	// A valid intent under another chat's name.
	swapped := Intent{Version: FormatVersion, Revision: 1, Status: StatusArmed, ChatID: "c-real", LimitTurnID: "turn-s",
		RetryAt: t0.Add(-time.Minute), RetrySource: SourceProvider, FireAt: t0.Add(-time.Minute + Grace),
		CreatedAt: t0.Add(-time.Hour), ChangedAt: t0.Add(-time.Hour), ClientMessageID: ClientMessageIDFor("turn-s")}
	data, _ := json.Marshal(swapped)
	if err := os.WriteFile(filepath.Join(dir, fileKey("c-other")+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string][]byte {
		out := map[string][]byte{}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			out[e.Name()] = readFile(t, filepath.Join(dir, e.Name()))
		}
		return out
	}
	before := snapshot()

	f := &fires{}
	s, l := openTest(t, dir, clock, f.fire)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	s.wake()
	clock.Advance(2 * time.Hour)
	s.wake()
	if f.count() != 0 {
		t.Fatalf("an unreadable intent fired: %+v", f.calls)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Fatalf("unreadable intents listed: %+v", list)
	}
	if _, err := s.Arm(plan("c-bad", "turn-2", clock.Now().Add(time.Hour))); !errors.Is(err, ErrUnreadableRecord) {
		t.Fatalf("arming over a damaged file: %v", err)
	}
	if _, err := s.Arm(plan("c-new", "turn-3", clock.Now().Add(time.Hour))); !errors.Is(err, ErrUnreadableRecord) {
		t.Fatalf("arming over a newer format: %v", err)
	}
	_ = s.Close()
	after := snapshot()
	if len(after) != len(before) {
		t.Fatalf("files changed: %d -> %d", len(before), len(after))
	}
	for name, data := range before {
		if !bytes.Equal(after[name], data) {
			t.Fatalf("%s changed", name)
		}
	}
	logged := l.joined()
	if strings.Contains(logged, secret) || strings.Contains(logged, "c-real") || strings.Contains(logged, "c-new") {
		t.Fatalf("the log carries a file's contents: %s", logged)
	}
	if strings.Count(logged, "left alone") != 3 {
		t.Fatalf("want three unreadable files logged, got: %s", logged)
	}
}

func TestRecipeBound(t *testing.T) {
	s, _ := openTest(t, t.TempDir(), newFakeClock(t0), nil)
	p := plan("c1", "turn-1", t0.Add(time.Hour))
	// A JSON string of exactly MaxRecipeBytes.
	p.Recipe = json.RawMessage(`"` + strings.Repeat("a", MaxRecipeBytes-2) + `"`)
	in := mustArm(t, s, p)
	if len(in.Recipe) != MaxRecipeBytes {
		t.Fatalf("recipe length %d", len(in.Recipe))
	}
	p.ChatID = "c2"
	p.Recipe = json.RawMessage(`"` + strings.Repeat("a", MaxRecipeBytes-1) + `"`)
	if _, err := s.Arm(p); !errors.Is(err, ErrRecipeTooLarge) {
		t.Fatalf("oversized recipe: %v", err)
	}
	p.Recipe = json.RawMessage(`{"prompt":`)
	if _, err := s.Arm(p); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid recipe: %v", err)
	}
	if _, ok, _ := s.Get("c2"); ok {
		t.Fatal("a refused intent was kept")
	}
	// The stored copy is the caller's to change without touching the intent.
	got := mustGet(t, s, "c1")
	got.Recipe[1] = 'b'
	if mustGet(t, s, "c1").Recipe[1] != 'a' {
		t.Fatal("Get handed out the intent's own recipe")
	}
}

// validStored is a due intent as Arm would have written it an hour ago.
func validStored(chat, limit string) Intent {
	retryAt := t0.Add(-time.Minute)
	return Intent{Version: FormatVersion, Revision: 1, Status: StatusArmed, ChatID: chat, LimitTurnID: limit,
		RetryAt: retryAt, RetrySource: SourceProvider, Account: "acc-1", Brand: "claude", FireAt: retryAt.Add(Grace),
		CreatedAt: t0.Add(-time.Hour), ChangedAt: t0.Add(-time.Hour), ClientMessageID: ClientMessageIDFor(limit)}
}

// A stored intent whose times or source Arm would never have written is
// unreadable: never fired, never removed, never overwritten, its contents
// never logged.
func TestStoredIntentWithInconsistentTimesIsLeftAlone(t *testing.T) {
	cases := map[string]func(*Intent){
		"fire at the reset":           func(in *Intent) { in.FireAt = in.RetryAt },
		"fire before the reset":       func(in *Intent) { in.FireAt = in.RetryAt.Add(-time.Second) },
		"grace too short":             func(in *Intent) { in.FireAt = in.RetryAt.Add(Grace - time.Second) },
		"grace too long":              func(in *Intent) { in.FireAt = in.RetryAt.Add(Grace + time.Second) },
		"lead too short":              func(in *Intent) { in.CreatedAt = in.RetryAt.Add(-MinLead + time.Second) },
		"made after the reset":        func(in *Intent) { in.CreatedAt = in.RetryAt.Add(time.Second) },
		"beyond the horizon":          func(in *Intent) { in.CreatedAt = in.FireAt.Add(-MaxHorizon - time.Second) },
		"estimated reset":             func(in *Intent) { in.RetrySource = SourceEstimate },
		"no reset source":             func(in *Intent) { in.RetrySource = "" },
		"unknown reset source":        func(in *Intent) { in.RetrySource = "client" },
		"blocked with untrusted time": func(in *Intent) { in.Status, in.RetrySource = StatusBlocked, SourceEstimate },
		"blocked with no grace":       func(in *Intent) { in.Status, in.FireAt = StatusBlocked, in.RetryAt },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			chat := "chat-secret-id"
			in := validStored(chat, "turn-1")
			in.Recipe = json.RawMessage(`{"prompt":"SECRET-PROMPT-TEXT"}`)
			breakIt(&in)
			data, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, fileKey(chat)+".json")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}

			clock := newFakeClock(t0)
			f := &fires{}
			s, l := openTest(t, dir, clock, f.fire)
			// The clock's goroutine is not started: the test wakes it itself.
			s.wake()
			clock.Advance(time.Minute)
			s.wake()
			if f.count() != 0 {
				t.Fatal("an inconsistent intent fired")
			}
			if list, _ := s.List(); len(list) != 0 {
				t.Fatalf("an inconsistent intent is listed: %+v", list)
			}
			if _, err := s.CancelForChat(chat, ReasonNewTurn); !errors.Is(err, ErrNotFound) {
				t.Fatalf("cancel reached an inconsistent intent: %v", err)
			}
			if _, err := s.Arm(plan(chat, "turn-2", clock.Now().Add(time.Hour))); !errors.Is(err, ErrUnreadableRecord) {
				t.Fatalf("arming over an inconsistent intent: %v", err)
			}
			_ = s.Close()
			if got := readFile(t, path); !bytes.Equal(got, data) {
				t.Fatal("an inconsistent intent's file changed")
			}
			logged := l.joined()
			if !strings.Contains(logged, "left alone") {
				t.Fatalf("not reported as unreadable: %s", logged)
			}
			if strings.Contains(logged, chat) || strings.Contains(logged, "SECRET-PROMPT-TEXT") {
				t.Fatalf("the log carries the file's contents: %s", logged)
			}
		})
	}
}

// The edges Arm itself allows still load and fire.
func TestStoredIntentAtTheEdgesLoads(t *testing.T) {
	cases := map[string]func(*Intent){
		"lead exactly MinLead":       func(in *Intent) { in.CreatedAt = in.RetryAt.Add(-MinLead) },
		"fire exactly at MaxHorizon": func(in *Intent) { in.CreatedAt = in.FireAt.Add(-MaxHorizon) },
		"usage window":               func(in *Intent) { in.RetrySource = SourceUsageWindow },
		"retry after":                func(in *Intent) { in.RetrySource = SourceRetryAfter },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			in := validStored("c1", "turn-1")
			edit(&in)
			data, _ := json.Marshal(in)
			if err := os.WriteFile(filepath.Join(dir, fileKey("c1")+".json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			f := &fires{}
			s, _ := openTest(t, dir, newFakeClock(t0), f.fire)
			// The clock's goroutine is not started: the test wakes it itself.
			s.wake()
			if f.count() != 1 {
				t.Fatalf("a consistent intent did not fire: %d", f.count())
			}
		})
	}
}

// No path after Arm moves an intent's times: every state it reaches through
// the scheduler reads back as consistent.
func TestEveryWrittenStateReadsBackConsistent(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	f := &fires{answer: func(Intent) Outcome { return Blocked("needs approval") }}
	s, _ := openTest(t, dir, clock, f.fire)
	// The clock's goroutine is not started: the test wakes it itself.
	reload := func(step string) Intent {
		t.Helper()
		l, err := s.store.load()
		if err != nil || len(l.broken) != 0 {
			t.Fatalf("%s: reads back broken: %v %v", step, l.broken, err)
		}
		in, ok := l.intents["c1"]
		if !ok {
			t.Fatalf("%s: missing", step)
		}
		return in
	}
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(MinLead)))
	reload("armed at MinLead")
	in, err := s.SetUnattended("c1", in.Revision, false)
	if err != nil {
		t.Fatal(err)
	}
	reload("unattended off")
	clock.Set(in.FireAt)
	s.wake()
	in = reload("blocked")
	if in.Status != StatusBlocked {
		t.Fatalf("not blocked: %+v", in)
	}
	f.mu.Lock()
	f.answer = nil
	f.mu.Unlock()
	if in, err = s.SetUnattended("c1", in.Revision, true); err != nil {
		t.Fatal(err)
	}
	if reload("armed again").Status != StatusArmed {
		t.Fatal("not armed again")
	}
	s.wake()
	if got := reload("fired"); got.Status != StatusFired {
		t.Fatalf("not fired: %+v", got)
	}
	in2 := mustArm(t, s, plan("c2", "turn-2", t0.Add(time.Hour)))
	if _, err := s.Cancel("c2", in2.Revision, "user"); err != nil {
		t.Fatal(err)
	}
	l, err := s.store.load()
	if err != nil || len(l.broken) != 0 || l.intents["c2"].Status != StatusCancelled {
		t.Fatalf("cancelled reads back: %v %v", l, err)
	}
}

// faultyFS fails one step of a write, after the temporary file exists.
type faultyFS struct {
	osFileOps
	step  string
	temps []string
}

var errInjected = errors.New("injected")

func (f *faultyFS) CreateTemp(dir, pattern string) (tempFile, error) {
	file, err := f.osFileOps.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	f.temps = append(f.temps, file.Name())
	return faultyFile{tempFile: file, step: f.step}, nil
}

func (f *faultyFS) Rename(oldpath, newpath string) error {
	if f.step == "rename" {
		return errInjected
	}
	return f.osFileOps.Rename(oldpath, newpath)
}

func (f *faultyFS) SyncDir(dir string) error {
	if f.step == "syncdir" {
		return errInjected
	}
	return f.osFileOps.SyncDir(dir)
}

type faultyFile struct {
	tempFile
	step string
}

func (f faultyFile) Chmod(mode os.FileMode) error {
	if f.step == "chmod" {
		return errInjected
	}
	return f.tempFile.Chmod(mode)
}

// Write fails halfway: half the bytes reach the temporary file.
func (f faultyFile) Write(p []byte) (int, error) {
	if f.step == "write" {
		n, _ := f.tempFile.Write(p[:len(p)/2])
		return n, errInjected
	}
	return f.tempFile.Write(p)
}

func (f faultyFile) Sync() error {
	if f.step == "sync" {
		return errInjected
	}
	return f.tempFile.Sync()
}

func (f faultyFile) Close() error {
	err := f.tempFile.Close()
	if f.step == "close" {
		return errInjected
	}
	return err
}

// A write that fails at any step after its temporary file exists, up to and
// including the rename, leaves the old file byte for byte, the intent in
// memory as it was, and no temporary file behind.
func TestStoreWriteFailureAtEveryStep(t *testing.T) {
	for _, step := range []string{"chmod", "write", "sync", "close", "rename"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			s, _ := openTest(t, dir, newFakeClock(t0), nil)
			in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
			path := filepath.Join(dir, fileKey("c1")+".json")
			before := readFile(t, path)

			fs := &faultyFS{step: step}
			s.store.fs = fs
			if _, err := s.Cancel("c1", in.Revision, "user"); !errors.Is(err, errInjected) {
				t.Fatalf("cancel: %v, want the injected failure", err)
			}
			if len(fs.temps) != 1 {
				t.Fatalf("temporary files made: %v", fs.temps)
			}
			if got := readFile(t, path); !bytes.Equal(got, before) {
				t.Fatalf("the old file changed:\n%s\n%s", before, got)
			}
			assertOnlyIntentFiles(t, dir, 1)
			if got := mustGet(t, s, "c1"); got.Status != StatusArmed || got.Revision != in.Revision {
				t.Fatalf("memory moved without the disk: %+v", got)
			}
			l, err := s.store.load()
			if err != nil || len(l.broken) != 0 || l.intents["c1"].Revision != in.Revision {
				t.Fatalf("reload: %v %v", l, err)
			}

			// The same store writes again once the disk recovers.
			s.store.fs = osFileOps{}
			if _, err := s.Cancel("c1", in.Revision, "user"); err != nil {
				t.Fatal(err)
			}
			assertOnlyIntentFiles(t, dir, 1)
		})
	}
}

// The directory sync comes after the rename: the new file is already in
// place, the write is reported failed and the temporary file is gone. The
// intent in memory stays as it was (the caller was told the change failed).
func TestStoreDirSyncFailureAfterRename(t *testing.T) {
	dir := t.TempDir()
	s, _ := openTest(t, dir, newFakeClock(t0), nil)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	fs := &faultyFS{step: "syncdir"}
	s.store.fs = fs
	if _, err := s.Cancel("c1", in.Revision, "user"); !errors.Is(err, errInjected) {
		t.Fatalf("cancel: %v", err)
	}
	assertOnlyIntentFiles(t, dir, 1)
	if got := mustGet(t, s, "c1"); got.Status != StatusArmed {
		t.Fatalf("memory: %+v", got)
	}
}

func assertOnlyIntentFiles(t *testing.T, dir string, want int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) || !intentFileName.MatchString(e.Name()) {
			t.Fatalf("left behind: %s", e.Name())
		}
		n++
	}
	if n != want {
		t.Fatalf("%d intent files, want %d", n, want)
	}
}
