package memoryreview

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/harness/memory"
)

func TestThresholdThenSilenceStartsOneReview(t *testing.T) {
	r := newRig(t)
	r.person("c1", Threshold-1)
	r.clock.Advance(time.Hour)
	if _, _, calls := r.be.counts(); calls != 0 {
		t.Fatalf("a review ran below the threshold (%d calls)", calls)
	}
	r.person("c1", 1)
	r.clock.Advance(Silence - time.Second)
	if _, _, calls := r.be.counts(); calls != 0 {
		t.Fatal("a review ran before the chat had been quiet for 3 minutes")
	}
	r.clock.Advance(time.Second)
	r.settle()
	if _, _, calls := r.be.counts(); calls != 1 {
		t.Fatalf("model calls = %d, want 1", calls)
	}
	if got := r.chatState("c1").Count; got != 0 {
		t.Errorf("count after success = %d, want 0", got)
	}
	if l := r.last(); l == nil || l.Result != ResultEmpty {
		t.Errorf("last = %+v, want empty", l)
	}
}

func TestANewTurnResetsTheSilence(t *testing.T) {
	r := newRig(t)
	r.person("c1", Threshold)
	r.clock.Advance(2 * time.Minute)
	r.person("c1", 1)
	r.clock.Advance(2 * time.Minute)
	if _, _, calls := r.be.counts(); calls != 0 {
		t.Fatal("the silence was not counted from the newest turn")
	}
	r.clock.Advance(time.Minute)
	r.settle()
	if _, _, calls := r.be.counts(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestARunningTurnKeepsTheChatFromBeingReviewed(t *testing.T) {
	r := newRig(t)
	r.person("c1", Threshold)
	r.svc.TurnStarted("c1") // a turn of any kind (a goal's) is running
	r.clock.Advance(time.Hour)
	if _, _, calls := r.be.counts(); calls != 0 {
		t.Fatal("a chat with a running turn was reviewed")
	}
	r.svc.TurnFinished("c1", nil)
	r.clock.Advance(Silence)
	r.settle()
	if _, _, calls := r.be.counts(); calls != 1 {
		t.Fatalf("calls = %d, want 1 after the turn ended", calls)
	}
}

func TestOnlyOneReviewRunsAtATime(t *testing.T) {
	r := newRig(t)
	r.be.block = make(chan struct{})
	r.person("c1", Threshold)
	r.person("c2", Threshold)
	r.clock.Advance(Silence)
	r.waitFor("first review", func() bool { _, _, c := r.be.counts(); return c == 1 })
	r.clock.Advance(BusyRetry) // the second chat tries and finds the first running
	if _, _, c := r.be.counts(); c != 1 {
		t.Fatalf("second review started while the first ran (%d calls)", c)
	}
	close(r.be.block)
	r.settle()
	r.clock.Advance(BusyRetry)
	r.settle()
	r.waitFor("second review", func() bool { _, _, c := r.be.counts(); return c == 2 })
	if r.be.maxInFlight != 1 {
		t.Errorf("max in flight = %d, want 1", r.be.maxInFlight)
	}
}

func TestSuccessSubtractsOnlyTheCountItStartedWith(t *testing.T) {
	r := newRig(t)
	r.be.block = make(chan struct{})
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.waitFor("review", func() bool { _, _, c := r.be.counts(); return c == 1 })
	r.person("c1", 3) // arrive while the review runs; the review goes on
	close(r.be.block)
	r.settle()
	if got := r.chatState("c1").Count; got != 3 {
		t.Errorf("count = %d, want the 3 that arrived during the review", got)
	}
}

func TestDailyCapIsKeptAcrossARestart(t *testing.T) {
	r := newRig(t)
	r.person("c1", Threshold)
	r.svc.mu.Lock()
	for i := 0; i < DailyCap; i++ {
		r.svc.state.Runs = append(r.svc.state.Runs, r.clock.Now().Add(-time.Duration(i+1)*time.Minute))
	}
	r.svc.mu.Unlock()
	r.restart()
	r.person("c1", 0)
	r.clock.Advance(Silence + time.Minute)
	if _, _, c := r.be.counts(); c != 0 {
		t.Fatalf("a %dst review ran inside 24 hours (%d calls)", DailyCap+1, c)
	}
	r.clock.Advance(24 * time.Hour)
	r.settle()
	if _, _, c := r.be.counts(); c != 1 {
		t.Fatalf("calls = %d after the window passed, want 1", c)
	}
}

func TestARestartKeepsTheCountAndTriesAgainAfterTheSilence(t *testing.T) {
	r := newRig(t)
	r.person("c1", Threshold)
	r.restart()
	if got := r.chatState("c1").Count; got != Threshold {
		t.Fatalf("count after restart = %d, want %d", got, Threshold)
	}
	r.clock.Advance(Silence - time.Second)
	if _, _, c := r.be.counts(); c != 0 {
		t.Fatal("the review ran before the silence after the start")
	}
	r.clock.Advance(time.Second)
	r.settle()
	if _, _, c := r.be.counts(); c != 1 {
		t.Fatalf("calls = %d, want 1", c)
	}
	if len(r.be.lastTurns) != Threshold {
		t.Errorf("turn ids handed to the source = %d, want %d (kept in state.json)", len(r.be.lastTurns), Threshold)
	}
}

func TestATransientFailureRetriesAfterAnHourAndThreeDropTheBatch(t *testing.T) {
	r := newRig(t)
	r.be.completeErr = os.ErrDeadlineExceeded
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.settle()
	if cs := r.chatState("c1"); cs.Failures != 1 || cs.Count != Threshold {
		t.Fatalf("after one failure: %+v", cs)
	}
	if l := r.last(); l == nil || l.Result != ResultError {
		t.Errorf("last = %+v, want error", l)
	}
	r.clock.Advance(RetryAfter - time.Minute)
	if _, _, c := r.be.counts(); c != 1 {
		t.Fatalf("retried before the hour (%d calls)", c)
	}
	r.clock.Advance(time.Minute)
	r.settle()
	r.clock.Advance(RetryAfter)
	r.settle()
	if _, _, c := r.be.counts(); c != MaxFailures {
		t.Fatalf("calls = %d, want %d", c, MaxFailures)
	}
	if cs := r.chatState("c1"); cs.Count != 0 || cs.Failures != 0 {
		t.Errorf("after %d failures the batch must be dropped: %+v", MaxFailures, cs)
	}
}

func TestALimitWaitsAnHourKeepsTheCountAndIsNotAFailure(t *testing.T) {
	r := newRig(t)
	r.be.resolveErr = ErrLimit
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.settle()
	cs := r.chatState("c1")
	if cs.Count != Threshold || cs.Failures != 0 {
		t.Fatalf("a limit changed the counters: %+v", cs)
	}
	if l := r.last(); l == nil || l.Result != ResultLimit {
		t.Errorf("last = %+v, want limit", l)
	}
	if _, _, c := r.be.counts(); c != 0 {
		t.Error("the model was called under a limit")
	}
	r.be.resolveErr = nil
	r.clock.Advance(RetryAfter)
	r.settle()
	if _, _, c := r.be.counts(); c != 1 {
		t.Errorf("calls = %d after the hour, want 1", c)
	}
}

func TestNoSourceDropsTheBatchAndSaysSo(t *testing.T) {
	r := newRig(t)
	r.be.msgErr = ErrNoSource
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.settle()
	if l := r.last(); l == nil || l.Result != ResultNoSource {
		t.Fatalf("last = %+v, want no_source", l)
	}
	if r.chatState("c1").Count != 0 {
		t.Error("batch kept")
	}
	if _, _, c := r.be.counts(); c != 0 {
		t.Error("model called without a source")
	}
}

func TestASkippedPolicyDoesNothingAndLeavesLastAlone(t *testing.T) {
	r := newRig(t)
	r.be.resolveErr = ErrSkip
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.settle()
	if _, m, c := r.be.counts(); m != 0 || c != 0 {
		t.Errorf("source read (%d) or model called (%d) for a skipped chat", m, c)
	}
	if r.last() != nil {
		t.Error("a skipped chat set the last result")
	}
	if r.chatState("c1").Count != 0 {
		t.Error("the batch of a skipped chat is kept")
	}
}

func TestWithTheSwitchOffNothingIsReadWrittenOrCalled(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "memory-review")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, settingFile), []byte(`{"enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A state a previous run left: it must not even be read.
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	mem, _ := memory.Open(base + "/memory")
	be := &fakeBackend{view: memory.View{}, msgs: defaultMessages(), answer: answerJSON(addEdit("shared", "USER", "Kullanıcı her zaman Türkçe yanıt ister."))}
	clock := newFakeClock()
	svc := New(Config{Dir: dir, Backend: be, Memory: mem, Clock: clock, Logf: func(string, ...any) {}})
	svc.Start()
	defer svc.Close()
	before := dirListing(t, dir)
	for i := 0; i < 3*Threshold; i++ {
		svc.TurnStarted("c1")
		svc.TurnFinished("c1", &Counted{Job: Job{ChatID: "c1", Kind: KindBridge}, TurnID: "t"})
	}
	clock.Advance(48 * time.Hour)
	svc.Flush()
	if r, m, c := be.counts(); r+m+c != 0 {
		t.Errorf("backend used with the switch off: %d %d %d", r, m, c)
	}
	if clock.pending() != 0 {
		t.Error("a timer is set with the switch off")
	}
	if after := dirListing(t, dir); after != before {
		t.Errorf("files changed with the switch off:\nbefore %s\nafter  %s", before, after)
	}
	if svc.Enabled() {
		t.Error("Enabled() is true")
	}
	if s, _ := mem.ReadScope(memory.Shared(), memory.FileUser); s != "" {
		t.Errorf("memory written with the switch off: %q", s)
	}
}

func dirListing(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out += e.Name() + ":" + string(data) + ";"
	}
	return out
}

func TestABrokenSettingFileCountsAsOff(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{`{`, `{"enabled":"yes"}`, `{}`, `{"enabled":true,"x":1}`, `{"enabled":true} {"enabled":true}`} {
		if err := os.WriteFile(filepath.Join(dir, settingFile), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if on, err := LoadSetting(dir); on || err == nil {
			t.Errorf("%q: enabled=%v err=%v, want off with an error", content, on, err)
		}
	}
	if err := os.Remove(filepath.Join(dir, settingFile)); err != nil {
		t.Fatal(err)
	}
	if on, err := LoadSetting(dir); !on || err != nil {
		t.Errorf("missing file: enabled=%v err=%v, want on", on, err)
	}
}

func TestTurningItOffCancelsTheReviewInFlightAndItWritesNothing(t *testing.T) {
	r := newRig(t)
	r.be.block = make(chan struct{})
	r.be.ignoreCtx = true // the model answers anyway, after the key was turned off
	r.be.answer = answerJSON(addEdit("shared", "USER", "Kullanıcı her zaman Türkçe yanıt ister."))
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.waitFor("review", func() bool { _, _, c := r.be.counts(); return c == 1 })
	if err := r.svc.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	close(r.be.block)
	r.settle()
	if s := r.read(memory.Shared(), memory.FileUser); s != "" {
		t.Errorf("a review wrote after the key was turned off: %q", s)
	}
	if r.clock.pending() != 0 {
		t.Error("timers left after turning off")
	}
	if on, _ := LoadSetting(r.dir); on {
		t.Error("setting.json still says on")
	}
	// Back on: the chat's count is still there and it is reviewed again.
	if err := r.svc.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	r.be.ignoreCtx, r.be.block = false, nil
	r.clock.Advance(Silence)
	r.settle()
	if s := r.read(memory.Shared(), memory.FileUser); s == "" {
		t.Error("nothing written after turning back on")
	}
}

func TestCloseCancelsAndWaitsForTheReview(t *testing.T) {
	r := newRig(t)
	r.be.block = make(chan struct{}) // only the cancellation frees it
	r.person("c1", Threshold)
	r.clock.Advance(Silence)
	r.waitFor("review", func() bool { _, _, c := r.be.counts(); return c == 1 })
	done := make(chan struct{})
	go func() { r.svc.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	if r.be.inFlight != 0 {
		t.Error("a review outlived Close")
	}
	// The state was kept for the next start.
	r2 := New(Config{Dir: r.dir, Backend: r.be, Memory: r.mem, Clock: r.clock, Logf: func(string, ...any) {}})
	r2.Start()
	defer r2.Close()
	r2.mu.Lock()
	got := r2.state.Chats["c1"]
	r2.mu.Unlock()
	if got == nil || got.Count != Threshold {
		t.Errorf("state after Close: %+v", got)
	}
}

func TestFilesAreSavedPrivately(t *testing.T) {
	r := newRig(t)
	r.person("c1", 1)
	r.svc.Flush()
	if err := r.svc.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(r.dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", st, err)
	}
	for _, name := range []string{stateFile, settingFile} {
		fi, err := os.Stat(filepath.Join(r.dir, name))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, fi, err)
		}
	}
}

func TestStateHoldsAtMostFiveHundredChatsAndNoText(t *testing.T) {
	r := newRig(t)
	for i := 0; i < MaxChats+5; i++ {
		chat := "chat-" + time.Duration(i).String()
		r.svc.TurnStarted(chat)
		r.svc.TurnFinished(chat, &Counted{Job: r.job(chat), TurnID: "t"})
		r.clock.Advance(time.Second)
	}
	r.svc.mu.Lock()
	n := len(r.svc.state.Chats)
	_, oldestKept := r.svc.state.Chats["chat-0s"]
	r.svc.mu.Unlock()
	if n != MaxChats || oldestKept {
		t.Errorf("chats = %d (oldest kept: %v), want %d with the oldest gone", n, oldestKept, MaxChats)
	}
	r.svc.Flush()
	data, _ := os.ReadFile(filepath.Join(r.dir, stateFile))
	for _, forbidden := range []string{"Merhaba", "Türkçe", "evidence"} {
		if contains(string(data), forbidden) {
			t.Errorf("state.json holds text %q", forbidden)
		}
	}
}

func contains(s, sub string) bool { return len(sub) > 0 && len(s) >= len(sub) && indexOf(s, sub) >= 0 }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
