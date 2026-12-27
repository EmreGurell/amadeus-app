//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Background job tests (H2.4). Nothing here waits on the wall clock for a
// command to get somewhere: a command blocks on a FIFO "gate" until the test
// opens it, and the test learns that a line was printed through the job's
// own line watcher (waitLine), the same event Monitor wakes on.

// testEventTimeout only fails a hung test; no assertion depends on it.
const testEventTimeout = 20 * time.Second

type jobSession struct {
	t      *testing.T
	wd     *Workdir
	target SpillTarget
	scope  JobScope
	reg    *Registry
}

// newJobManager returns a manager whose jobs are all killed when the test
// ends, with a short stop grace (tests only).
func newJobManager(t *testing.T, limits JobLimits) *JobManager {
	t.Helper()
	if limits.StopGrace == 0 {
		limits.StopGrace = 200 * time.Millisecond
	}
	m := NewJobManagerWithLimits(limits)
	t.Cleanup(m.Close)
	return m
}

// newJobSession is one session's workdir the way engine.BuildBridge makes
// it: spill directory as a read-only root and spill target, job scope.
func newJobSession(t *testing.T, m *JobManager, root *SpillRoot, session string) *jobSession {
	t.Helper()
	s := &jobSession{t: t}
	if root != nil {
		s.wd, s.target = spillSession(t, root, session)
	} else {
		s.wd, _ = newTestWorkdir(t)
	}
	s.scope = JobScope{Manager: m, Session: session}
	s.wd.ConfigureJobs(s.scope)
	s.reg = NewCoreRegistry(s.wd)
	return s
}

func (s *jobSession) call(name string, args map[string]any) Result {
	s.t.Helper()
	return s.callCtx(context.Background(), name, args)
}

func (s *jobSession) callCtx(ctx context.Context, name string, args map[string]any) Result {
	s.t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		s.t.Fatal(err)
	}
	return s.reg.Dispatch(ctx, Call{ID: "call-1", Name: name, Input: input})
}

// gate makes a FIFO in the session's workdir; `cat <name>` blocks on it.
func (s *jobSession) gate(name string) string {
	s.t.Helper()
	path := filepath.Join(s.wd.Root(), name)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		s.t.Fatal(err)
	}
	return path
}

// open lets a command blocked on `cat <gate>` continue (cat reads EOF), and
// returns once cat has let go of the gate.
//
// One open-and-close is not enough on macOS: a reader sleeping in open(2) is
// woken by the writer's open, but if the writer has closed again before the
// reader runs, the reader finds no writer and goes back to sleep for good
// (seen about once in 400 runs under load: `cat` hung and the test with it).
// So the gate is opened again, without blocking, until no reader is left:
// ENXIO means cat got through and has closed the FIFO.
func (s *jobSession) open(path string) {
	s.t.Helper()
	done := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			err = f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			s.t.Fatal(err)
		}
	case <-time.After(testEventTimeout):
		s.t.Fatalf("no reader ever opened gate %s", path)
	}
	deadline := time.Now().Add(testEventTimeout)
	for {
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			if err == syscall.ENXIO || os.IsNotExist(err) {
				return // no reader left: cat has moved on
			}
			s.t.Fatalf("gate %s: %v", path, err)
		}
		_ = syscall.Close(fd)
		if time.Now().After(deadline) {
			s.t.Fatalf("the reader of gate %s never let go of it", path)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

var jobIDPattern = regexp.MustCompile(`\bbg-[0-9a-f]{6}\b`)

func jobIDOf(t *testing.T, output string) string {
	t.Helper()
	id := jobIDPattern.FindString(output)
	if id == "" {
		t.Fatalf("no job id in %q", output)
	}
	return id
}

var jobFilePattern = regexp.MustCompile(`(?m)^çıktı dosyası: (\S+)$`)

func jobFileOf(t *testing.T, output string) string {
	t.Helper()
	m := jobFilePattern.FindStringSubmatch(output)
	if m == nil {
		t.Fatalf("no output file in %q", output)
	}
	return m[1]
}

// waitLine blocks until the job has printed a line matching pattern - an
// output event, not a sleep. It reads nothing: the job's read cursor stays.
func (s *jobSession) waitLine(id, pattern string) {
	s.t.Helper()
	j, err := s.scope.Manager.get(s.scope.Session, id)
	if err != nil {
		s.t.Fatal(err)
	}
	re := regexp.MustCompile(pattern)
	w, backlog := j.out.watch(re)
	defer j.out.unwatch(w)
	if matched, _ := backlog.matches(re, func() bool { return false }); matched {
		return
	}
	select {
	case <-w.hit:
	case <-time.After(testEventTimeout):
		s.t.Fatalf("job %s never printed a line matching %q", id, pattern)
	}
}

// waitDone blocks until the job has ended.
func (s *jobSession) waitDone(id string) {
	s.t.Helper()
	j, err := s.scope.Manager.get(s.scope.Session, id)
	if err != nil {
		s.t.Fatal(err)
	}
	select {
	case <-j.done:
	case <-time.After(testEventTimeout):
		s.t.Fatalf("job %s never ended", id)
	}
}

func (s *jobSession) background(command string) (string, Result) {
	s.t.Helper()
	res := s.call(ToolBash, map[string]any{"command": command, "run_in_background": true})
	if res.IsError {
		s.t.Fatalf("run_in_background failed: %s", res.Output)
	}
	return jobIDOf(s.t, res.Output), res
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// processGone reports whether pid has exited (gone, or a zombie waiting to
// be reaped by whoever inherited it).
func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return true
	}
	return strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestBashTimeoutMovesCommandToBackground is H2.4's criterion: a command that
// outlives timeout_ms is not killed; it keeps running to its own end, Monitor
// reports the end, the exit code and only the output after the handoff, and
// the whole output sits byte for byte in a file the session's Read pages.
func TestBashTimeoutMovesCommandToBackground(t *testing.T) {
	root, err := OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "olcut")
	gate := s.gate("kapi")

	// The command cannot end before the test opens the gate, so the 1 s
	// timeout (the tool's minimum) is guaranteed to hit while it runs.
	res := s.call(ToolBash, map[string]any{
		"command":    "echo 'önce: derleniyor'; cat kapi; echo 'sonra: 3 test geçti'; exit 3",
		"timeout_ms": 1000,
	})
	if res.IsError {
		t.Fatalf("a timed-out command must not be an error: %s", res.Output)
	}
	id := jobIDOf(t, res.Output)
	if want := "komut 1s içinde bitmedi; öldürülmedi, arka planda sürüyor: " + id; firstLine(res.Output) != want {
		t.Fatalf("first line = %q, want %q", firstLine(res.Output), want)
	}
	if !strings.HasSuffix(res.Output, "şimdiye kadarki çıktı:\nönce: derleniyor") {
		t.Fatalf("output so far missing: %q", res.Output)
	}
	if !strings.Contains(res.Output, "kendiliğinden haber gelmez") {
		t.Fatalf("handoff does not say nothing arrives by itself: %q", res.Output)
	}
	file := jobFileOf(t, res.Output)
	if filepath.Dir(file) != s.target.Dir {
		t.Fatalf("file %s is not in the session's spill dir %s", file, s.target.Dir)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("output file: %v, mode %v", err, info)
	}

	s.open(gate)
	mon := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	if mon.IsError {
		t.Fatalf("Monitor: %s", mon.Output)
	}
	if !regexp.MustCompile(`^` + id + `: bitti, çıkış kodu 3 \([0-9.]+m?s\) — iş bitti$`).MatchString(firstLine(mon.Output)) {
		t.Fatalf("status line = %q", firstLine(mon.Output))
	}
	if !strings.HasSuffix(mon.Output, "yeni çıktı:\nsonra: 3 test geçti") || strings.Contains(mon.Output, "önce") {
		t.Fatalf("Monitor after the handoff must return only the new output: %q", mon.Output)
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "önce: derleniyor\nsonra: 3 test geçti\n" {
		t.Fatalf("file = %q", data)
	}
	read := s.call(ToolRead, map[string]any{"path": file})
	if read.IsError || !strings.Contains(read.Output, "önce: derleniyor") || !strings.Contains(read.Output, "sonra: 3 test geçti") {
		t.Fatalf("Read of the job file: %s", read.Output)
	}
}

func TestBashTimeoutHandoffWithLargeOutputKeepsOneFile(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "buyuk")
	gate := s.gate("kapi")
	command, full := bigOutputCommand(5000) // overflows before the handoff
	res := s.call(ToolBash, map[string]any{"command": command + "; cat kapi; echo SON", "timeout_ms": 1000})
	if res.IsError {
		t.Fatalf("%.300s", res.Output)
	}
	id, file := jobIDOf(t, res.Output), jobFileOf(t, res.Output)
	// The handoff's own head + tail marker names the same file.
	if m := spillPathInMarker.FindStringSubmatch(res.Output); m == nil || m[1] != file {
		t.Fatalf("marker does not name the job file: %q", res.Output[:min(len(res.Output), 400)])
	}
	s.open(gate)
	s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	data, _ := os.ReadFile(file)
	if string(data) != full+"SON\n" {
		t.Fatalf("file has %d bytes, want %d", len(data), len(full)+4)
	}
	entries, _ := os.ReadDir(s.target.Dir)
	if len(entries) != 1 {
		t.Fatalf("spill dir has %d files, want the one job file", len(entries))
	}
}

func TestBackgroundJobMonitorReasons(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "izle")
	g1, g2, g3 := s.gate("g1"), s.gate("g2"), s.gate("g3")

	id, start := s.background("echo bir; cat g1; echo iki; echo üç; cat g2; echo dört; cat g3; echo son; exit 2")
	if !strings.HasPrefix(start.Output, "arka plan işi başladı: "+id+"\nçıktı dosyası: ") || !strings.Contains(start.Output, "Monitor") {
		t.Fatalf("start = %q", start.Output)
	}
	file := jobFileOf(t, start.Output)

	// wait_ms=0 while running: status, and everything printed so far.
	s.waitLine(id, "^bir$")
	now := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0})
	if now.IsError || !strings.HasPrefix(now.Output, id+": çalışıyor (") || !strings.Contains(firstLine(now.Output), "— beklemeden bakıldı (wait_ms=0)") {
		t.Fatalf("wait_ms=0 = %q", now.Output)
	}
	if !strings.HasSuffix(now.Output, "yeni çıktı:\nbir") {
		t.Fatalf("wait_ms=0 output = %q", now.Output)
	}
	// Nothing new since: the cursor moved.
	again := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0})
	if !strings.HasSuffix(again.Output, "bir önceki okumadan beri yeni çıktı yok") {
		t.Fatalf("second Monitor = %q", again.Output)
	}

	// pattern: returns on the matching line, with only the new output.
	s.open(g1)
	match := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000, "pattern": "^üç$"})
	if !strings.Contains(firstLine(match.Output), `— desen eşleşti ("^üç$")`) || !strings.Contains(firstLine(match.Output), "çalışıyor") {
		t.Fatalf("pattern Monitor = %q", match.Output)
	}
	if strings.Contains(match.Output, "bir") || !strings.Contains(match.Output, "yeni çıktı:\niki\nüç") {
		t.Fatalf("pattern Monitor output = %q", match.Output)
	}

	// wait_ms runs out: the job is blocked on g2 and can print nothing more.
	timeout := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 30, "pattern": "asla"})
	if !strings.Contains(firstLine(timeout.Output), "— bekleme süresi (30ms) doldu, iş sürüyor") {
		t.Fatalf("wait_ms Monitor = %q", timeout.Output)
	}

	// A cancelled call returns at once; the job lives and its output stays
	// unread for the next Monitor.
	s.open(g2)
	s.waitLine(id, "^dört$")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := s.callCtx(ctx, ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	if !cancelled.IsError || !strings.HasPrefix(cancelled.Output, ClassTimeout+": Monitor iptal edildi") {
		t.Fatalf("cancelled Monitor = %q", cancelled.Output)
	}
	if j, _ := s.scope.Manager.get(s.scope.Session, id); !j.isRunning() {
		t.Fatal("cancelling Monitor touched the job")
	}

	// The job ends: Monitor returns its exit, with what it had not read.
	s.open(g3)
	end := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	if end.IsError || !strings.Contains(firstLine(end.Output), ": bitti, çıkış kodu 2 (") || !strings.HasSuffix(firstLine(end.Output), "— iş bitti") {
		t.Fatalf("end Monitor = %q", end.Output)
	}
	if !strings.HasSuffix(end.Output, "yeni çıktı:\ndört\nson") {
		t.Fatalf("end Monitor output = %q", end.Output)
	}
	data, _ := os.ReadFile(file)
	if string(data) != "bir\niki\nüç\ndört\nson\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestMonitorPatternMatchesOutputPrintedBeforeTheCall(t *testing.T) {
	for _, spill := range []bool{true, false} {
		t.Run(fmt.Sprintf("spill=%v", spill), func(t *testing.T) {
			var root *SpillRoot
			if spill {
				root, _ = OpenSpillRoot(t.TempDir())
			}
			s := newJobSession(t, newJobManager(t, JobLimits{}), root, "gecmis")
			s.gate("g")
			id, _ := s.background("echo 'listening on :8080'; cat g")
			s.waitLine(id, "listening")
			res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000, "pattern": `listening on :\d+`})
			if !strings.Contains(firstLine(res.Output), "desen eşleşti") || !strings.HasSuffix(res.Output, "listening on :8080") {
				t.Fatalf("Monitor = %q", res.Output)
			}
			if !spill && !strings.Contains(res.Output, "çıktı dosyası yok") {
				t.Fatalf("without spill the result must say there is no file: %q", res.Output)
			}
		})
	}
}

func TestMonitorListsTheSessionsJobs(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "liste")
	empty := s.call(ToolMonitor, map[string]any{})
	if empty.IsError || !strings.HasPrefix(empty.Output, "Bu oturumda arka plan işi yok.") {
		t.Fatalf("empty list = %q", empty.Output)
	}
	s.gate("g")
	running, _ := s.background("cat g  # sunucu")
	done, _ := s.background("echo bitti")
	s.waitDone(done)
	list := s.call(ToolMonitor, map[string]any{})
	if list.IsError || !strings.HasPrefix(list.Output, "Bu oturumun arka plan işleri (2):\n") {
		t.Fatalf("list = %q", list.Output)
	}
	if !regexp.MustCompile(running + `  çalışıyor \(.+\)  cat g # sunucu\n  çıktı: \S+\n`).MatchString(list.Output) {
		t.Fatalf("running job line: %q", list.Output)
	}
	if !regexp.MustCompile(done + `  bitti, çıkış kodu 0 \(.+\)  echo bitti  \[okunmamış çıktı var\]\n`).MatchString(list.Output) {
		t.Fatalf("finished job line: %q", list.Output)
	}
	for _, bad := range []map[string]any{{"wait_ms": 10}, {"pattern": "x"}} {
		if res := s.call(ToolMonitor, bad); !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
			t.Fatalf("%v without job_id = %q", bad, res.Output)
		}
	}
}

func TestMonitorRejectsBadInput(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "girdi")
	for _, args := range []map[string]any{
		{"job_id": "bg-000000", "wait_ms": -1},
		{"job_id": "bg-000000", "wait_ms": 600001},
		{"job_id": "bg-000000", "pattern": "("},
		{"job_id": "bg-000000", "pattern": strings.Repeat("a", 1001)},
		{"job_id": "bg\n1"},
		{"job_id": "bg-000000", "extra": true},
	} {
		if res := s.call(ToolMonitor, args); !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("%v = %q, want invalid_input", args, res.Output)
		}
	}
	if res := s.call(ToolTaskStop, map[string]any{}); !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("TaskStop without job_id = %q", res.Output)
	}
	res := s.call(ToolMonitor, map[string]any{"job_id": "bg-000000", "wait_ms": 0})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassNotFound+`: "bg-000000" adlı arka plan işi bu oturumda yok.`) ||
		!strings.Contains(res.Output, "yeniden başladıysa") || !strings.Contains(res.Output, "spill dizininde") {
		t.Fatalf("unknown id = %q", res.Output)
	}
}

func TestTaskStopEndsTheWholeGroup(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{StopGrace: 100 * time.Millisecond}), root, "durdur")

	// Both the shell and its child ignore SIGTERM (an ignored signal is
	// inherited): only the SIGKILL after the grace ends them.
	id, _ := s.background("trap '' TERM; sleep 600 & echo $! > cocuk.pid; echo basladi; wait")
	s.waitLine(id, "^basladi$")
	child := readPid(t, filepath.Join(s.wd.Root(), "cocuk.pid"))

	res := s.call(ToolTaskStop, map[string]any{"job_id": id})
	if res.IsError || !regexp.MustCompile(`^`+id+`: durduruldu \(TaskStop, .+ çalıştı\) — durdurma tamamlandı$`).MatchString(firstLine(res.Output)) {
		t.Fatalf("TaskStop = %q", res.Output)
	}
	if !strings.HasSuffix(res.Output, "son çıktı:\nbasladi") {
		t.Fatalf("TaskStop output = %q", res.Output)
	}
	if !processGone(child) {
		t.Fatalf("child %d survived TaskStop", child)
	}

	again := s.call(ToolTaskStop, map[string]any{"job_id": id})
	if again.IsError || !strings.Contains(firstLine(again.Output), "durduruldu") || !strings.HasSuffix(firstLine(again.Output), "— zaten bitmişti") {
		t.Fatalf("TaskStop on a stopped job = %q", again.Output)
	}

	finished, _ := s.background("echo tamam")
	s.waitDone(finished)
	res = s.call(ToolTaskStop, map[string]any{"job_id": finished})
	if res.IsError || !strings.Contains(firstLine(res.Output), "bitti, çıkış kodu 0") || !strings.HasSuffix(res.Output, "okunmamış çıktı:\ntamam") {
		t.Fatalf("TaskStop on a finished job = %q", res.Output)
	}
}

func TestTaskStopGracefulTerm(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{StopGrace: time.Hour}), nil, "nazik")
	// A plain process dies on SIGTERM; the hour-long grace proves SIGKILL
	// was never needed.
	id, _ := s.background("echo hazir; exec sleep 600")
	s.waitLine(id, "^hazir$")
	res := s.call(ToolTaskStop, map[string]any{"job_id": id})
	if res.IsError || !strings.Contains(firstLine(res.Output), "durduruldu (TaskStop") {
		t.Fatalf("TaskStop = %q", res.Output)
	}
}

func TestJobsAreIsolatedBySession(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	m := newJobManager(t, JobLimits{})
	a := newJobSession(t, m, root, "oturum-a")
	b := newJobSession(t, m, root, "oturum-b")
	a.gate("g")
	id, start := a.background("echo gizli; cat g")
	a.waitLine(id, "gizli")
	file := jobFileOf(t, start.Output)

	unknown := b.call(ToolMonitor, map[string]any{"job_id": "bg-ffffff", "wait_ms": 0})
	for name, args := range map[string]map[string]any{
		ToolMonitor:  {"job_id": id, "wait_ms": 0},
		ToolTaskStop: {"job_id": id},
	} {
		res := b.call(name, args)
		// Same answer as for an id that never existed: nothing leaks.
		if !res.IsError || strings.ReplaceAll(res.Output, id, "bg-ffffff") != unknown.Output {
			t.Fatalf("%s of another session's job = %q", name, res.Output)
		}
	}
	if list := b.call(ToolMonitor, map[string]any{}); !strings.HasPrefix(list.Output, "Bu oturumda arka plan işi yok.") {
		t.Fatalf("B lists A's job: %q", list.Output)
	}
	if read := b.call(ToolRead, map[string]any{"path": file}); !read.IsError || !strings.HasPrefix(read.Output, ClassOutsideWorkdir) {
		t.Fatalf("B read A's job file: %q", read.Output)
	}
	if j, _ := m.get("oturum-a", id); !j.isRunning() {
		t.Fatal("B's TaskStop stopped A's job")
	}
	if res := a.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); res.IsError || !strings.HasSuffix(res.Output, "gizli") {
		t.Fatalf("A's own Monitor = %q", res.Output)
	}
}

func TestJobLimits(t *testing.T) {
	m := newJobManager(t, JobLimits{RunningPerSession: 2, RunningTotal: 3})
	a := newJobSession(t, m, nil, "a")
	b := newJobSession(t, m, nil, "b")
	a.gate("g")
	b.gate("g")
	a.background("cat g")
	a.background("cat g")
	res := a.call(ToolBash, map[string]any{"command": "cat g", "run_in_background": true})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassBudgetExceeded+": arka plan işi başlatılamadı: bu oturumda aynı anda en çok 2") {
		t.Fatalf("session limit = %q", res.Output)
	}
	b.background("cat g")
	res = b.call(ToolBash, map[string]any{"command": "cat g", "run_in_background": true})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassBudgetExceeded+": arka plan işi başlatılamadı: gateway genelinde aynı anda en çok 3") {
		t.Fatalf("process limit = %q", res.Output)
	}

	// Limits full: a timed-out foreground command is killed as before H2.4,
	// and the message says why it was not kept.
	start := time.Now()
	res = a.call(ToolBash, map[string]any{"command": "echo calisti; cat g", "timeout_ms": 1000})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+": komut 1s içinde bitmedi; arka plana alınamadı (bu oturumda aynı anda en çok 2") ||
		!strings.HasSuffix(res.Output, "öldürüldü\ncalisti") {
		t.Fatalf("timeout with the limit full = %q", res.Output)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the killed command did not return promptly")
	}
	if m.Running() != 3 {
		t.Fatalf("running = %d, want the 3 jobs and no leftover", m.Running())
	}
}

func TestJobLifetimeLimit(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{MaxLifetime: 50 * time.Millisecond, StopGrace: 50 * time.Millisecond}), nil, "omur")
	s.gate("g")
	id, _ := s.background("cat g")
	s.waitDone(id) // only the lifetime limit can end it
	res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0})
	if res.IsError || !strings.HasPrefix(res.Output, id+": ömür sınırı (50ms) dolduğu için öldürüldü — iş bitti") {
		t.Fatalf("Monitor = %q", res.Output)
	}
}

func TestFinishedJobRetention(t *testing.T) {
	m := newJobManager(t, JobLimits{FinishedPerSession: 2})
	var mu sync.Mutex
	offset := time.Duration(0)
	m.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return time.Now().Add(offset)
	}
	s := newJobSession(t, m, nil, "saklama")
	var ids []string
	for i := 0; i < 3; i++ {
		id, _ := s.background(fmt.Sprintf("echo %d", i))
		s.waitDone(id)
		ids = append(ids, id)
	}
	// Only the two newest finished records are kept per session.
	if res := s.call(ToolMonitor, map[string]any{"job_id": ids[0], "wait_ms": 0}); !strings.HasPrefix(res.Output, ClassNotFound) {
		t.Fatalf("oldest record kept: %q", res.Output)
	}
	if list := s.call(ToolMonitor, map[string]any{}); !strings.HasPrefix(list.Output, "Bu oturumun arka plan işleri (2):") {
		t.Fatalf("list = %q", list.Output)
	}
	mu.Lock()
	offset = JobFinishedRetention
	mu.Unlock()
	if list := s.call(ToolMonitor, map[string]any{}); !strings.HasPrefix(list.Output, "Bu oturumda arka plan işi yok.") {
		t.Fatalf("records past retention kept: %q", list.Output)
	}

	// The process-wide cap of finished records.
	m2 := newJobManager(t, JobLimits{FinishedTotal: 1})
	x := newJobSession(t, m2, nil, "x")
	y := newJobSession(t, m2, nil, "y")
	first, _ := x.background("true")
	x.waitDone(first)
	second, _ := y.background("true")
	y.waitDone(second)
	if res := x.call(ToolMonitor, map[string]any{"job_id": first, "wait_ms": 0}); !strings.HasPrefix(res.Output, ClassNotFound) {
		t.Fatalf("process-wide cap not applied: %q", res.Output)
	}
}

func TestBackgroundJobSurvivesTheCallsContext(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "iptal")
	g := s.gate("g")
	ctx, cancel := context.WithCancel(context.Background())
	res := s.callCtx(ctx, ToolBash, map[string]any{"command": "cat g; echo yasiyor", "run_in_background": true})
	if res.IsError {
		t.Fatal(res.Output)
	}
	id := jobIDOf(t, res.Output)
	cancel() // the turn that started it ends
	s.open(g)
	end := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	if !strings.Contains(firstLine(end.Output), "bitti, çıkış kodu 0") || !strings.HasSuffix(end.Output, "yasiyor") {
		t.Fatalf("Monitor = %q", end.Output)
	}
}

func TestForegroundCommandStillDiesOnCancelWithJobs(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "on-plan")
	s.gate("g")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() {
		done <- s.callCtx(ctx, ToolBash, map[string]any{"command": "cat g"})
	}()
	// Whether the cancel lands before or after the shell started, the
	// command (blocked on the gate forever) must die with the call.
	cancel()
	select {
	case res := <-done:
		if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+": komut iptal edildi") {
			t.Fatalf("Output = %q", res.Output)
		}
	case <-time.After(testEventTimeout):
		t.Fatal("cancelled foreground command did not return")
	}
	if n := s.scope.Manager.Running(); n != 0 {
		t.Fatalf("a cancelled foreground command became a job (%d running)", n)
	}
}

func TestJobManagerCloseKillsEverything(t *testing.T) {
	m := newJobManager(t, JobLimits{StopGrace: 50 * time.Millisecond})
	a := newJobSession(t, m, nil, "a")
	b := newJobSession(t, m, nil, "b")
	ida, _ := a.background("trap '' TERM; sleep 600 & echo $! > cocuk.pid; echo basladi; wait")
	idb, _ := b.background("echo basladi; exec sleep 600")
	a.waitLine(ida, "basladi")
	b.waitLine(idb, "basladi")
	child := readPid(t, filepath.Join(a.wd.Root(), "cocuk.pid"))

	m.Close()
	if m.Running() != 0 {
		t.Fatalf("%d jobs still running after Close", m.Running())
	}
	if !processGone(child) {
		t.Fatalf("child %d survived Close", child)
	}
	res := a.call(ToolMonitor, map[string]any{"job_id": ida, "wait_ms": 0})
	if !strings.Contains(firstLine(res.Output), "kapanışta öldürüldü") {
		t.Fatalf("Monitor after Close = %q", res.Output)
	}
	// Closed: nothing new starts, and a timeout kills as before.
	if res := a.call(ToolBash, map[string]any{"command": "true", "run_in_background": true}); !res.IsError || !strings.Contains(res.Output, "kapanıyor") {
		t.Fatalf("start after Close = %q", res.Output)
	}
	m.Close() // idempotent
}

func TestStopSessionStopsOnlyThatSession(t *testing.T) {
	m := newJobManager(t, JobLimits{})
	a := newJobSession(t, m, nil, "a")
	b := newJobSession(t, m, nil, "b")
	a.gate("g")
	b.gate("g")
	ida, _ := a.background("cat g")
	idb, _ := b.background("cat g")
	m.StopSession("a")
	if j, _ := m.get("a", ida); j.isRunning() {
		t.Fatal("StopSession left a's job running")
	}
	if j, _ := m.get("b", idb); !j.isRunning() {
		t.Fatal("StopSession stopped b's job")
	}
}

func TestBashWithoutJobManager(t *testing.T) {
	w, _ := newTestWorkdir(t)
	reg := NewCoreRegistry(w)
	for _, name := range []string{ToolMonitor, ToolTaskStop} {
		if _, ok := reg.Get(name); ok {
			t.Fatalf("%s registered without a job manager", name)
		}
	}
	res := run(t, NewBash(w), map[string]any{"command": "true", "run_in_background": true})
	if !res.IsError || res.Output != ClassInvalidInput+": run_in_background bu oturumda kullanılamıyor (arka plan iş yöneticisi yok); komutu ön planda çalıştır" {
		t.Fatalf("Output = %q", res.Output)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(NewBash(w).Schema().Parameters, &schema)
	if _, ok := schema.Properties["run_in_background"]; ok || strings.Contains(NewBash(w).Schema().Description, "Monitor") {
		t.Fatal("schema without a job manager advertises background jobs")
	}
}

func TestBashBackgroundInputRules(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "kurallar")
	res := s.call(ToolBash, map[string]any{"command": "true", "run_in_background": true, "timeout_ms": 5000})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+": timeout_ms arka plan işinde kullanılmaz") {
		t.Fatalf("Output = %q", res.Output)
	}
	res = s.call(ToolBash, map[string]any{"command": "true", "run_in_background": true, "workdir": "yok"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassNotFound) {
		t.Fatalf("bad workdir = %q", res.Output)
	}
	if err := os.Mkdir(filepath.Join(s.wd.Root(), "alt"), 0o755); err != nil {
		t.Fatal(err)
	}
	id, _ := s.background("true")
	s.waitDone(id)
	res = s.call(ToolBash, map[string]any{"command": "pwd", "run_in_background": true, "workdir": "alt"})
	id = jobIDOf(t, res.Output)
	s.waitDone(id)
	if mon := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); !strings.HasSuffix(mon.Output, string(filepath.Separator)+"alt") {
		t.Fatalf("background workdir = %q", mon.Output)
	}
	// The schema with a manager is static too, and lists the new field.
	first, _ := json.Marshal(NewBash(s.wd).Schema())
	second, _ := json.Marshal(NewBash(s.wd).Schema())
	if string(first) != string(second) || !strings.Contains(string(first), "run_in_background") {
		t.Fatal("job-enabled schema is not static or lacks run_in_background")
	}
	for _, tool := range []Tool{NewMonitor(s.scope), NewTaskStop(s.scope)} {
		other, _ := json.Marshal(tool.Schema())
		mine, _ := json.Marshal(tool.Schema())
		if string(other) != string(mine) || strings.Contains(string(mine), "kurallar") {
			t.Fatalf("%s schema not static", tool.Name())
		}
	}
	if !IsReadOnly(NewMonitor(s.scope)) || IsReadOnly(NewTaskStop(s.scope)) {
		t.Fatal("Monitor must be read-only, TaskStop must not")
	}
}

func TestRegistryOrderWithJobs(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "sira")
	got := strings.Join(NewFullRegistry(s.wd, nil, nil, nil).Names(), ",")
	if want := "Read,ReadMediaFile,Grep,Glob,Edit,Write,Bash,Monitor,TaskStop,WebFetch,TodoWrite"; got != want {
		t.Fatalf("names = %s, want %s", got, want)
	}
	for _, reg := range []*Registry{NewReadOnlyRegistry(s.wd, nil, nil, nil), NewNoFilesystemRegistry(s.wd, nil, nil, nil)} {
		for _, name := range []string{ToolMonitor, ToolTaskStop} {
			if _, ok := reg.Get(name); ok {
				t.Fatalf("%s offered without Bash", name)
			}
		}
	}
}

// TestBackgroundJobMemoryIsBounded: a job printing 200 MB holds no more
// than its head + tail views in memory.
func TestBackgroundJobMemoryIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("200 MB çıktı")
	}
	root, _ := OpenSpillRoot(t.TempDir())
	root.SetMaxFileBytes(1 << 20)
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "bellek")

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	id, start := s.background("yes satir | head -c 200000000")
	s.waitDone(id)
	res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0})
	runtime.ReadMemStats(&after)
	if res.IsError || !strings.Contains(firstLine(res.Output), "bitti, çıkış kodu 0") {
		t.Fatalf("Monitor = %.300q", res.Output)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
		t.Fatalf("allocated %d MiB for 200 MB of output, want it bounded", alloc>>20)
	}
	if !strings.Contains(res.Output, "dosya 1 MiB sınırında kesildi") {
		t.Fatalf("cap not reported: %.600q", res.Output)
	}
	info, _ := os.Stat(jobFileOf(t, start.Output))
	if info.Size() > 1<<20+200 {
		t.Fatalf("file %d bytes, want the 1 MiB cap", info.Size())
	}
}

// A segment read later than the first still points Read at the right line:
// the marker's offset counts from the start of the job's file.
func TestMonitorMarkerOffsetCountsFromTheFileStart(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "ofset")
	g := s.gate("g")
	first, _ := bigOutputCommand(5000)
	second := `awk 'BEGIN { for (i = 5001; i <= 10000; i++) printf "satır %06d abcdefghij\n", i }'`
	id, start := s.background(first + "; echo ILK_BITTI; cat g; " + second)
	file := jobFileOf(t, start.Output)
	s.waitLine(id, "^ILK_BITTI$")
	if res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); !strings.Contains(res.Output, "satırdan başlayarak") {
		t.Fatalf("first segment has no marker: %.200q", res.Output)
	}
	s.open(g)
	res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000})
	if !strings.Contains(firstLine(res.Output), "bitti, çıkış kodu 0") {
		t.Fatalf("Monitor = %.200q", res.Output)
	}
	_, _, offset := parseMarker(t, res.Output)
	if offset <= 5001 {
		t.Fatalf("offset %d counts from the segment, not the file", offset)
	}
	body := res.Output[strings.Index(res.Output, "yeni çıktı:\n")+len("yeni çıktı:\n"):]
	head := body[:strings.Index(body, "\n[...")]
	lastHead := head[strings.LastIndex(head, "\n")+1:]
	var n int
	if _, err := fmt.Sscanf(lastHead, "satır %d", &n); err != nil {
		t.Fatalf("head ends with %q", lastHead)
	}
	read := s.call(ToolRead, map[string]any{"path": file, "offset": offset, "limit": 1})
	if want := fmt.Sprintf("satır %06d abcdefghij", n+1); read.IsError || !strings.Contains(read.Output, want) {
		t.Fatalf("Read at the marker's offset %d = %q, want %q", offset, read.Output, want)
	}
}

// termIgnoringChild: the shell dies on SIGTERM at once, while a child that
// ignores SIGTERM keeps the output pipe open (the shell's Wait then returns
// after Bash's WaitDelay, before any stop grace has passed).
const termIgnoringChild = `(trap "" TERM; sh -c 'echo $$ > child.pid; echo hazir; exec sleep 300') & echo basladi; wait`

// startTermIgnoringChild starts termIgnoringChild and returns the job id and
// the child's pid, once the child is running. The child is killed when the
// test ends whatever happens, so a failing test leaves no process behind.
func (s *jobSession) startTermIgnoringChild() (string, int) {
	s.t.Helper()
	id, _ := s.background(termIgnoringChild)
	s.waitLine(id, "^hazir$")
	child := readPid(s.t, filepath.Join(s.wd.Root(), "child.pid"))
	s.t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	return id, child
}

// waitGone blocks until pid has exited. The event is the process's death;
// the timeout only fails a test whose process never dies.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(testEventTimeout)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still alive", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestStopKillsAChildThatOutlivesTheShell: every stop the manager starts
// itself (TaskStop, Close, the lifetime limit) ends with SIGKILL to the
// group, also when the shell died on SIGTERM and the job ended (WaitDelay)
// before the grace ran out - the child that ignored SIGTERM dies too.
func TestStopKillsAChildThatOutlivesTheShell(t *testing.T) {
	// An hour of grace: the job is done (WaitDelay) long before it runs out,
	// which is exactly the path that used to skip SIGKILL.
	limits := JobLimits{StopGrace: time.Hour, ShutdownGrace: time.Hour}

	t.Run("TaskStop", func(t *testing.T) {
		s := newJobSession(t, newJobManager(t, limits), nil, "durdur")
		id, child := s.startTermIgnoringChild()
		start := time.Now()
		res := s.call(ToolTaskStop, map[string]any{"job_id": id})
		if res.IsError || !strings.Contains(firstLine(res.Output), "durduruldu (TaskStop") {
			t.Fatalf("TaskStop = %q", res.Output)
		}
		if took := time.Since(start); took > bashWaitDelay+5*time.Second {
			t.Fatalf("TaskStop took %s", took)
		}
		waitGone(t, child)
	})

	t.Run("Close", func(t *testing.T) {
		m := newJobManager(t, limits)
		s := newJobSession(t, m, nil, "kapanis")
		_, child := s.startTermIgnoringChild()
		m.Close()
		waitGone(t, child)
	})

	t.Run("lifetime", func(t *testing.T) {
		m := newJobManager(t, JobLimits{StopGrace: time.Hour, MaxLifetime: time.Hour})
		s := newJobSession(t, m, nil, "omur")
		id, child := s.startTermIgnoringChild()
		j, err := m.get(s.scope.Session, id)
		if err != nil {
			t.Fatal(err)
		}
		// The child is running: let the lifetime limit fire now.
		j.lifetime.Reset(time.Millisecond)
		s.waitDone(id)
		if res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 0}); !strings.Contains(firstLine(res.Output), "ömür sınırı") {
			t.Fatalf("Monitor = %q", res.Output)
		}
		waitGone(t, child)
	})
}

func TestMonitorRejectsCostlyPatterns(t *testing.T) {
	s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "desen")
	for _, pattern := range []string{
		`[ab]{1000}`,    // ten bytes, a program of a thousand instructions
		`(?:a|b){400}x`, //
		strings.Repeat("a", monitorMaxPattern+1),
	} {
		res := s.call(ToolMonitor, map[string]any{"job_id": "bg-000000", "pattern": pattern})
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("pattern %.40q = %q, want invalid_input", pattern, res.Output)
		}
	}
	if res := s.call(ToolMonitor, map[string]any{"job_id": "bg-000000", "pattern": `[ab]{1000}`}); !strings.Contains(res.Output, "çok karmaşık") {
		t.Fatalf("complex pattern message = %q", res.Output)
	}
	// Ordinary patterns still pass validation (and reach the unknown id).
	for _, pattern := range []string{`listening on :\d+`, `(?i)(error|fail(ed|ure)?|panic|exception)`, `Compiled successfully|Failed to compile`} {
		if res := s.call(ToolMonitor, map[string]any{"job_id": "bg-000000", "pattern": pattern}); !strings.HasPrefix(res.Output, ClassNotFound) {
			t.Fatalf("pattern %q = %q, want not_found", pattern, res.Output)
		}
	}
	var schema struct {
		Properties map[string]struct {
			MaxLength int `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(NewMonitor(s.scope).Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if got := schema.Properties["pattern"].MaxLength; got != 300 {
		t.Fatalf("schema maxLength = %d, want 300", got)
	}
}

// A line longer than the matching piece is still matched piece by piece -
// as it is written, in the in-memory backlog and in the file backlog.
func TestMonitorPatternMatchesPiecesOfLongLines(t *testing.T) {
	longLine := `awk 'BEGIN { s = ""; for (i = 0; i < 10000; i++) s = s "x"; print s "IGNE" s }'`
	for _, spill := range []bool{true, false} {
		t.Run(fmt.Sprintf("backlog spill=%v", spill), func(t *testing.T) {
			var root *SpillRoot
			if spill {
				root, _ = OpenSpillRoot(t.TempDir())
			}
			s := newJobSession(t, newJobManager(t, JobLimits{}), root, "uzun")
			s.gate("g")
			id, _ := s.background(longLine + "; echo SON; cat g")
			s.waitLine(id, "^SON$")
			res := s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000, "pattern": "IGNE"})
			if !strings.Contains(firstLine(res.Output), "desen eşleşti") {
				t.Fatalf("Monitor = %.300q", res.Output)
			}
		})
	}
	t.Run("live", func(t *testing.T) {
		s := newJobSession(t, newJobManager(t, JobLimits{}), nil, "uzun-canli")
		g := s.gate("g")
		s.gate("g2")
		id, _ := s.background("cat g; " + longLine + "; cat g2")
		j, _ := s.scope.Manager.get(s.scope.Session, id)
		w, _ := j.out.watch(regexp.MustCompile("IGNE"))
		defer j.out.unwatch(w)
		s.open(g)
		select {
		case <-w.hit:
		case <-time.After(testEventTimeout):
			t.Fatal("the long line's piece was never matched")
		}
	})
}

// TestMonitorScanOfALargeBacklogIsBounded: a pattern checked against a large
// unread backlog stops at once when the call is cancelled, and soon after
// wait_ms otherwise; the job is not touched either way.
func TestMonitorScanOfALargeBacklogIsBounded(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "birikmis")
	// 2048 lines of "abab…" (4094 bytes): each one is a worst case for the
	// pattern below, which never matches (there is no x). A full scan takes
	// seconds; none of the bounds below comes near that.
	id, _ := s.background(`awk 'BEGIN { s = ""; for (i = 0; i < 2047; i++) s = s "ab"; for (i = 0; i < 2048; i++) print s }'`)
	s.waitDone(id)
	const pattern = `(?:a|b){290}x`

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	res := s.callCtx(ctx, ToolMonitor, map[string]any{"job_id": id, "wait_ms": 600000, "pattern": pattern})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+": Monitor iptal edildi") {
		t.Fatalf("cancelled Monitor = %.300q", res.Output)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("cancelled Monitor returned after %s", took)
	}

	for i, wait := range []int{100, 0} {
		if i > 0 {
			// The previous Monitor read the backlog: a fresh one.
			id, _ = s.background(`awk 'BEGIN { s = ""; for (i = 0; i < 2047; i++) s = s "ab"; for (i = 0; i < 2048; i++) print s }'`)
			s.waitDone(id)
		}
		start = time.Now()
		res = s.call(ToolMonitor, map[string]any{"job_id": id, "wait_ms": wait, "pattern": pattern})
		if res.IsError || !strings.Contains(firstLine(res.Output), "eşleşme aranırken süre doldu") {
			t.Fatalf("wait_ms=%d Monitor = %.300q", wait, firstLine(res.Output))
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("wait_ms=%d Monitor returned after %s", wait, took)
		}
	}
}

// The part of the last line printed before a timeout handoff, without its
// newline yet, belongs to the line the job completes after the handoff.
func TestHandoffKeepsTheUnfinishedLineForPatterns(t *testing.T) {
	root, _ := OpenSpillRoot(t.TempDir())
	s := newJobSession(t, newJobManager(t, JobLimits{}), root, "yarim")
	g := s.gate("kapi")
	s.gate("kapi2")
	res := s.call(ToolBash, map[string]any{"command": "printf 'yarim '; cat kapi; echo 'satir HEDEF'; cat kapi2", "timeout_ms": 1000})
	if res.IsError {
		t.Fatal(res.Output)
	}
	id := jobIDOf(t, res.Output)
	j, _ := s.scope.Manager.get(s.scope.Session, id)
	w, _ := j.out.watch(regexp.MustCompile(`^yarim satir HEDEF$`))
	defer j.out.unwatch(w)
	s.open(g)
	select {
	case <-w.hit:
	case <-time.After(testEventTimeout):
		t.Fatal("the line completed after the handoff did not match with its first part")
	}
}

// A job that has already ended when the handoff result is written (here: the
// manager closed in the handoff window) is reported as ended, not running.
// In plan mode (WithoutJobHandoff, H5.1d fix 1) a foreground command that
// outlives its timeout is killed, not handed to the job manager: plan mode
// refuses TaskStop, so a handed-off job would run with nobody able to stop it
// until the plan is approved. The session still has a manager; only this call
// opts out.
func TestBashTimeoutWithoutHandoffKills(t *testing.T) {
	m := newJobManager(t, JobLimits{})
	s := newJobSession(t, m, nil, "plan")
	s.gate("kapi")
	ctx := WithoutJobHandoff(context.Background())
	if JobHandoffAllowed(ctx) || !JobHandoffAllowed(context.Background()) {
		t.Fatal("WithoutJobHandoff does not mark the context")
	}
	res := s.callCtx(ctx, ToolBash, map[string]any{"command": "echo $$ > pid; echo once; cat kapi", "timeout_ms": 1000})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+":") || !strings.Contains(res.Output, "plan modu") ||
		!strings.Contains(res.Output, "öldürüldü") || !strings.Contains(res.Output, "once") || jobIDPattern.MatchString(res.Output) {
		t.Fatalf("Output = %q", res.Output)
	}
	if jobs := m.list("plan"); len(jobs) != 0 {
		t.Fatalf("%d jobs after a plan-mode timeout", len(jobs))
	}
	if pid := readPid(t, filepath.Join(s.wd.Root(), "pid")); !processGone(pid) {
		t.Fatalf("shell %d still running", pid)
	}
}

func TestHandoffReportsAJobAlreadyEnded(t *testing.T) {
	m := newJobManager(t, JobLimits{})
	s := newJobSession(t, m, nil, "devir")
	s.gate("kapi")
	m.beforeAdopt = m.Close
	res := s.call(ToolBash, map[string]any{"command": "echo once; cat kapi", "timeout_ms": 1000})
	id := jobIDOf(t, res.Output)
	want := "komut 1s içinde bitmedi; arka plana alındı ama iş devirde sona erdi: " + id + ": kapanışta öldürüldü"
	if res.IsError || !strings.HasPrefix(firstLine(res.Output), want) {
		t.Fatalf("first line = %q, want prefix %q", firstLine(res.Output), want)
	}
	if strings.Contains(res.Output, "arka planda sürüyor") || !strings.HasSuffix(res.Output, "şimdiye kadarki çıktı:\nonce") {
		t.Fatalf("Output = %q", res.Output)
	}
}
