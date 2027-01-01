package tools

// H5.2e part B, the tool side: Bash's optional unsandboxed parameter and the
// once-only card in front of it. Nothing here needs a real cage: the cases that
// run a command in one are in exec_unsandboxed_darwin_test.go.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/sandbox"
)

// cageOn makes the sandbox state "on" without a real cage (the probe says yes).
func cageOn(t *testing.T, mode sandbox.Mode) {
	t.Helper()
	restore := sandbox.SetProbeForTest(func() (bool, string) { return true, "" })
	sandbox.Configure(sandbox.Config{Mode: mode})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}); restore() })
}

type cardLog struct {
	calls     []Call
	summaries []string
}

func (c *cardLog) host(person, allow bool) *UnsandboxHost {
	return &UnsandboxHost{Person: person, Confirm: func(_ context.Context, call Call, summary string) (bool, string) {
		c.calls = append(c.calls, call)
		c.summaries = append(c.summaries, summary)
		return allow, "kullanıcı reddetti"
	}}
}

func bashWithHost(t *testing.T, host *UnsandboxHost) (Tool, string) {
	t.Helper()
	root := t.TempDir()
	wd, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigureUnsandbox(host)
	return NewBash(wd), root
}

func runBash(tool Tool, in map[string]any) Result {
	input, _ := json.Marshal(in)
	return tool.Execute(context.Background(), input)
}

// seedCageFailure records that command failed inside the cage in the tool's own
// directory: the precondition for an unsandboxed request.
func seedCageFailure(tool Tool, command string, denied bool) {
	bt := tool.(*bashTool)
	bt.wd.cageFailures().record(command, bt.wd.Root(), denied)
}

func TestBashSchemaIsTheSameInEveryModeAndNamesTheParameter(t *testing.T) {
	root := t.TempDir()
	wd, _ := NewWorkdir(root)
	var seen [][]byte
	for _, mode := range []sandbox.Mode{sandbox.Off, sandbox.Auto, sandbox.Strict} {
		cageOn(t, mode)
		s := NewBash(wd).Schema()
		b, _ := json.Marshal(s)
		seen = append(seen, b)
	}
	for i := 1; i < len(seen); i++ {
		if string(seen[i]) != string(seen[0]) {
			t.Fatalf("the Bash schema changes with the sandbox mode (prompt cache prefix):\n%s\n%s", seen[0], seen[i])
		}
	}
	if !strings.Contains(string(seen[0]), `"unsandboxed"`) {
		t.Fatalf("schema has no unsandboxed parameter: %s", seen[0])
	}
	// The same for a session with background jobs.
	wd.ConfigureJobs(JobScope{Manager: NewJobManager(), Session: "s"})
	var jobs []string
	for _, mode := range []sandbox.Mode{sandbox.Off, sandbox.Auto} {
		cageOn(t, mode)
		b, _ := json.Marshal(NewBash(wd).Schema())
		jobs = append(jobs, string(b))
	}
	if jobs[0] != jobs[1] || !strings.Contains(jobs[0], `"unsandboxed"`) {
		t.Fatalf("job variant: %s", jobs)
	}
}

func TestUnsandboxedWithTheCageOffIsIgnoredWithoutACard(t *testing.T) {
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, true))
	res := runBash(tool, map[string]any{"command": "echo hi > made.txt", "unsandboxed": true})
	if res.IsError {
		t.Fatalf("cage off: %+v", res)
	}
	if len(log.calls) != 0 {
		t.Fatalf("a card opened with the cage off: %+v", log.summaries)
	}
	if _, err := os.Stat(filepath.Join(root, "made.txt")); err != nil {
		t.Fatalf("the command did not run: %v", err)
	}
}

func TestUnsandboxedWithNoPersonIsRefusedBeforeAnyCardAndTheCommandDoesNotRun(t *testing.T) {
	cageOn(t, sandbox.Auto)
	for name, host := range map[string]*UnsandboxHost{
		"no host":          nil,
		"host, no person":  {Person: false},
		"person, no hook":  {Person: true},
		"person false+fun": {Person: false, Confirm: func(context.Context, Call, string) (bool, string) { t.Fatal("card opened"); return true, "" }},
	} {
		tool, root := bashWithHost(t, host)
		seedCageFailure(tool, "echo x > ran.txt", false)
		res := runBash(tool, map[string]any{"command": "echo x > ran.txt", "unsandboxed": true})
		if !res.IsError {
			t.Fatalf("%s: want a refusal, got %+v", name, res)
		}
		if _, err := os.Stat(filepath.Join(root, "ran.txt")); err == nil {
			t.Fatalf("%s: the command ran", name)
		}
		for _, want := range []string{"no one", "unsandboxed"} {
			if !strings.Contains(res.Output, want) {
				t.Errorf("%s: refusal does not say %q: %s", name, want, res.Output)
			}
		}
	}
}

func TestUnsandboxedDeclinedSaysSoAndDoesNotRun(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, false))
	seedCageFailure(tool, "echo x > ran.txt", false)
	res := runBash(tool, map[string]any{"command": "echo x > ran.txt", "unsandboxed": true})
	if !res.IsError || len(log.calls) != 1 {
		t.Fatalf("declined: %+v, cards %d", res, len(log.calls))
	}
	for _, want := range []string{"declined", "do not ask again", "not run"} {
		if !strings.Contains(strings.ToLower(res.Output), want) {
			t.Errorf("declined result lacks %q: %s", want, res.Output)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "ran.txt")); err == nil {
		t.Fatal("a declined command ran")
	}
}

func TestUnsandboxedCardCarriesTheWholeCommandAndTheDirectoryInPlainTurkish(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, false))
	long := "echo " + strings.Repeat("a", 5000) + " > /tmp/x"
	seedCageFailure(tool, long, false)
	_ = runBash(tool, map[string]any{"command": long, "unsandboxed": true})
	if len(log.summaries) != 1 {
		t.Fatalf("cards: %d", len(log.summaries))
	}
	s := log.summaries[0]
	for _, want := range []string{
		"Güvenlik kafesinin dışında çalıştırılsın mı?",
		"Bu komut güvenlik kafesinin içinde çalışmadı. Ajan aynı komutu kafesin dışında bir kez çalıştırmak istiyor. Kafesin dışında komut bilgisayarındaki her dosyaya erişebilir.",
		long,
		"Çalışma dizini",
		root,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("card summary lacks %q:\n%.400s", want, s)
		}
	}
	if strings.Contains(s, "—") {
		t.Error("card summary has an em dash")
	}
	if log.calls[0].Name == "" || log.calls[0].Name == ToolBash && len(log.calls[0].Input) == 0 {
		t.Errorf("card call: %+v", log.calls[0])
	}
}

func TestStrictWithNoCageStillRefusesEvenWhenUnsandboxedIsAsked(t *testing.T) {
	restore := sandbox.SetProbeForTest(func() (bool, string) { return false, "no cage" })
	defer restore()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	log := &cardLog{}
	tool, _ := bashWithHost(t, log.host(true, true))
	res := runBash(tool, map[string]any{"command": "echo hi", "unsandboxed": true})
	if !res.IsError || !strings.Contains(res.Output, "NOT run") || len(log.calls) != 0 {
		t.Fatalf("strict + no cage: %+v, cards %d", res, len(log.calls))
	}
}

func TestSandboxNoteTellsTheModelWhatToDoNext(t *testing.T) {
	cageOn(t, sandbox.Auto)
	note := sandboxNote("touch: x: " + sandboxDenialMarker)
	for _, want := range []string{"do not retry the same command", "unsandboxed: true", "once", "asked on a card", "declin"} {
		if !strings.Contains(strings.ToLower(note), want) {
			t.Errorf("the note lacks %q: %s", want, note)
		}
	}
	if strings.Contains(note, "can be switched off in the settings") {
		t.Errorf("the note still sends the model to the settings: %s", note)
	}
}

// The model may ask for unsandboxed only for a command that really failed in
// the cage in this session: otherwise no card opens and it is told what to do.
func TestUnsandboxedWithoutAFailureInTheCageIsRefusedWithoutACard(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, true))
	res := runBash(tool, map[string]any{"command": "echo x > ran.txt", "unsandboxed": true})
	if !res.IsError || len(log.calls) != 0 {
		t.Fatalf("no failure on record: %+v, cards %d", res, len(log.calls))
	}
	for _, want := range []string{"normally", "unsandboxed: true", "only if", "sandbox"} {
		if !strings.Contains(strings.ToLower(res.Output), strings.ToLower(want)) {
			t.Errorf("the refusal does not say %q: %s", want, res.Output)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "ran.txt")); err == nil {
		t.Fatal("the command ran")
	}
}

func TestUnsandboxedAfterAFailureOpensTheCardAndTheRecordIsSpent(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, true))
	cmd := "echo x > ran.txt"
	seedCageFailure(tool, cmd, false)
	res := runBash(tool, map[string]any{"command": cmd, "unsandboxed": true})
	if res.IsError || len(log.calls) != 1 {
		t.Fatalf("after a failure: %+v, cards %d", res, len(log.calls))
	}
	if _, err := os.Stat(filepath.Join(root, "ran.txt")); err != nil {
		t.Fatalf("the approved command did not run: %v", err)
	}
	// Once only: the second request is refused with no card.
	res = runBash(tool, map[string]any{"command": cmd, "unsandboxed": true})
	if !res.IsError || len(log.calls) != 1 {
		t.Fatalf("second request: %+v, cards %d", res, len(log.calls))
	}
}

func TestUnsandboxedDeclineAlsoSpendsTheRecord(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, _ := bashWithHost(t, log.host(true, false))
	seedCageFailure(tool, "touch /x", false)
	_ = runBash(tool, map[string]any{"command": "touch /x", "unsandboxed": true})
	_ = runBash(tool, map[string]any{"command": "touch /x", "unsandboxed": true})
	if len(log.calls) != 1 {
		t.Fatalf("cards: %d, want 1 (a declined card spends the record too)", len(log.calls))
	}
}

func TestUnsandboxedRecordMatchesTheExactCommandAndDirectory(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, true))
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	seedCageFailure(tool, "touch a b", false)
	for name, in := range map[string]map[string]any{
		"one space more": {"command": "touch a  b", "unsandboxed": true},
		"trailing space": {"command": "touch a b ", "unsandboxed": true},
		"other command":  {"command": "touch a c", "unsandboxed": true},
		"other dir":      {"command": "touch a b", "workdir": "sub", "unsandboxed": true},
	} {
		if res := runBash(tool, in); !res.IsError {
			t.Errorf("%s: matched a record it should not: %+v", name, res)
		}
	}
	if len(log.calls) != 0 {
		t.Fatalf("a card opened for a non-matching request: %v", log.summaries)
	}
	// The record is still there for the exact request.
	if res := runBash(tool, map[string]any{"command": "touch a b", "unsandboxed": true}); res.IsError || len(log.calls) != 1 {
		t.Fatalf("exact request: %+v, cards %d", res, len(log.calls))
	}
}

func TestCageFailureLogKeepsTheLast64AndDropsTheLeastRecent(t *testing.T) {
	var l CageFailLog
	for i := 0; i < cageFailLimit; i++ {
		l.record("cmd "+string(rune('A'+i%26))+strings.Repeat("x", i), "/d", false)
	}
	first := "cmd A"
	if _, ok, _ := l.lookup(first, "/d"); !ok {
		t.Fatal("the first record is missing before the limit is passed")
	}
	// Touch the first record again (the newest now), then overflow by one.
	l.record(first, "/d", true)
	l.record("overflow", "/d", false)
	if d, ok, _ := l.lookup(first, "/d"); !ok || !d {
		t.Fatalf("a re-recorded command was evicted or lost its flag: %v %v", d, ok)
	}
	second := "cmd B" + strings.Repeat("x", 1)
	if _, ok, _ := l.lookup(second, "/d"); ok {
		t.Fatal("the least recent record survived the limit")
	}
	if n := l.size(); n != cageFailLimit {
		t.Fatalf("size %d, want %d", n, cageFailLimit)
	}
}

func TestUnsandboxedCardCorrectsTheClaimAndSaysWhenTheCageDenied(t *testing.T) {
	plain := unsandboxedSummary("touch /x", "/d", false, false)
	denied := unsandboxedSummary("touch /x", "/d", false, true)
	const extra = "Kafes, izin verilmeyen bir yere erişimi engelledi."
	if strings.Contains(plain, extra) || !strings.Contains(denied, extra) {
		t.Fatalf("denial sentence: plain %q, denied %q", plain, denied)
	}
	for _, s := range []string{plain, denied} {
		if strings.Contains(s, "kafesin izin vermediği bir yere yazmak ya da okumak istiyor") {
			t.Errorf("the old claim is still in the card: %s", s)
		}
	}
}

func TestEscapeForDisplayMakesHiddenCharactersVisible(t *testing.T) {
	check := func(name, in, want string) {
		t.Helper()
		if got := escapeForDisplay(in); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	check("bidi override", "echo a\u202Eb", `echo a\u{202E}b`)
	check("bidi isolate", "x\u2066y\u2069", `x\u{2066}y\u{2069}`)
	check("marks", "x\u200E\u200F\u061Cy", `x\u{200E}\u{200F}\u{61C}y`)
	check("zero width", "ru\u200Bm -rf\u200D \u2060x\uFEFF", `ru\u{200B}m -rf\u{200D} \u{2060}x\u{FEFF}`)
	check("carriage return overwrites a line", "echo safe\rrm -rf ~", `echo safe\u{D}rm -rf ~`)
	check("ansi escape sequence", "echo \x1b[2K\x1b[1Ahidden", `echo \u{1B}[2K\u{1B}[1Ahidden`)
	check("DEL and C1", "a\x7fb\u0085c\u009bd", `a\u{7F}b\u{85}c\u{9B}d`)
	check("newline and tab stay", "a\n\tb", "a\n\tb")
	check("plain text unchanged", "git commit -m 'ü ğ ş'", "git commit -m 'ü ğ ş'")
	check("invalid utf-8", "a\xffb\xc3", `a\xFFb\xC3`)
}

func TestUnsandboxedCardShowsHiddenCharactersButTheCommandStaysTheSame(t *testing.T) {
	cageOn(t, sandbox.Auto)
	log := &cardLog{}
	tool, root := bashWithHost(t, log.host(true, true))
	cmd := "echo hi > made.txt # \u202E\x1b[2K"
	seedCageFailure(tool, cmd, false)
	res := runBash(tool, map[string]any{"command": cmd, "unsandboxed": true})
	if res.IsError || len(log.summaries) != 1 {
		t.Fatalf("%+v", res)
	}
	s := log.summaries[0]
	if strings.ContainsAny(s, "\u202E\x1b") || !strings.Contains(s, `\u{202E}`) || !strings.Contains(s, `\u{1B}[2K`) {
		t.Fatalf("the card does not show the hidden characters as escapes: %q", s)
	}
	if _, err := os.Stat(filepath.Join(root, "made.txt")); err != nil {
		t.Fatalf("the (unchanged) command did not run: %v", err)
	}
}

func TestUnsandboxedCardWarnsAboutALongCommandAndDoesNotCutIt(t *testing.T) {
	manyLines := strings.Repeat("echo a\n", 12) + "echo last" // 13 lines
	manyChars := "echo " + strings.Repeat("b", 700)           // 705 chars
	short := "echo " + strings.Repeat("c", 100) + "\necho 2"
	atLimit := strings.Repeat("echo\n", 11) + "echo" // 12 lines exactly
	for name, c := range map[string]struct {
		cmd  string
		warn string
	}{
		"13 lines":  {manyLines, "Uzun komut: 13 satır, 93 karakter. Onaylamadan önce tamamını oku."},
		"705 chars": {manyChars, "Uzun komut: 1 satır, 705 karakter. Onaylamadan önce tamamını oku."},
	} {
		s := unsandboxedSummary(c.cmd, "/d", false, false)
		if !strings.HasPrefix(s, c.warn+"\n") {
			t.Errorf("%s: the warning is not the first line:\n%.200s", name, s)
		}
		if !strings.Contains(s, c.cmd) {
			t.Errorf("%s: the command was cut", name)
		}
	}
	for name, cmd := range map[string]string{"short": short, "12 lines": atLimit} {
		if s := unsandboxedSummary(cmd, "/d", false, false); strings.Contains(s, "Uzun komut") {
			t.Errorf("%s: warned although not over the limit", name)
		}
	}
}

// The record belongs to the session, not to one turn's Workdir: the engine
// builds a fresh Workdir every turn.
func TestCageFailuresSurviveANewWorkdirOfTheSameSessionOnly(t *testing.T) {
	cageOn(t, sandbox.Auto)
	build := func(session string) (Tool, *cardLog) {
		wd, err := NewWorkdir(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		log := &cardLog{}
		wd.ConfigureUnsandbox(log.host(true, false))
		wd.ShareCageFailures(session)
		return NewBash(wd), log
	}
	first, _ := build("sess-share-1")
	bt := first.(*bashTool)
	bt.wd.cageFailures().record("touch /x", bt.wd.Root(), false)

	// Same session, same directory: a second Workdir sees the record. (The
	// directory is shared by pointing the new Workdir at the same root.)
	wd2, err := NewWorkdir(bt.wd.Root())
	if err != nil {
		t.Fatal(err)
	}
	log2 := &cardLog{}
	wd2.ConfigureUnsandbox(log2.host(true, false))
	wd2.ShareCageFailures("sess-share-1")
	_ = runBash(NewBash(wd2), map[string]any{"command": "touch /x", "unsandboxed": true})
	if len(log2.calls) != 1 {
		t.Fatalf("the next turn's Workdir lost the record: cards %d", len(log2.calls))
	}

	// Another session never sees it.
	wd3, _ := NewWorkdir(bt.wd.Root())
	log3 := &cardLog{}
	wd3.ConfigureUnsandbox(log3.host(true, false))
	wd3.ShareCageFailures("sess-share-2")
	bt.wd.cageFailures().record("touch /y", bt.wd.Root(), false)
	_ = runBash(NewBash(wd3), map[string]any{"command": "touch /y", "unsandboxed": true})
	if len(log3.calls) != 0 {
		t.Fatalf("a record leaked to another session")
	}
}

func TestCageFailureStoreKeepsABoundedNumberOfSessions(t *testing.T) {
	s := &cageFailureStore{}
	first := s.forSession("s0")
	first.record("c", "/d", false)
	for i := 1; i <= cageFailSessions; i++ {
		s.forSession("s" + string(rune('A'+i%26)) + strings.Repeat("z", i))
	}
	if n := s.size(); n != cageFailSessions {
		t.Fatalf("sessions kept: %d, want %d", n, cageFailSessions)
	}
	if _, ok, _ := s.forSession("s0").lookup("c", "/d"); ok {
		t.Fatal("the oldest session was not dropped")
	}
}
