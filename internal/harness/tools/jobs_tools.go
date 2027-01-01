package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"time"
)

const (
	monitorDefaultWait = 30 * time.Second
	monitorMaxWait     = 10 * time.Minute
	// monitorMaxPattern and monitorMaxProgram bound a Monitor pattern. RE2
	// never backtracks, but its cost is linear in input length x program
	// size, and matching runs on the job's write path (jobs_output.go): a
	// ten-byte `[ab]{1000}` compiles to a thousand instructions and took
	// 2.9 s on one 64 KiB line. The program bound is the real limit; with
	// jobMatchChunk it caps one match at about 7 ms (measured, H2-4-RAPOR.md).
	// The byte bound keeps the source readable on an approval-free call;
	// ordinary patterns ("listening on :\d+", an alternation of a few error
	// words) are a few dozen instructions.
	monitorMaxPattern = 300
	monitorMaxProgram = 300
	// monitorZeroWaitScan is how long wait_ms=0 may spend scanning the
	// unread backlog for a pattern before it answers anyway.
	monitorZeroWaitScan = 100 * time.Millisecond
	jobIDMaxLen         = 64
)

// compileMonitorPattern checks a pattern's size, its syntax and the size of
// its compiled program, then compiles it.
func compileMonitorPattern(pattern string) (*regexp.Regexp, Result, bool) {
	if len(pattern) > monitorMaxPattern {
		return nil, Fail(ClassInvalidInput, "pattern en fazla %d bayt olabilir, %d verildi", monitorMaxPattern, len(pattern)), false
	}
	// The same parse and compile regexp.Compile does (Perl flags), to read
	// the program's size before using it.
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, Fail(ClassInvalidInput, "pattern geçerli bir RE2 düzenli ifadesi değil: %v", err), false
	}
	prog, err := syntax.Compile(parsed.Simplify())
	if err != nil {
		return nil, Fail(ClassInvalidInput, "pattern geçerli bir RE2 düzenli ifadesi değil: %v", err), false
	}
	if n := len(prog.Inst); n > monitorMaxProgram {
		return nil, Fail(ClassInvalidInput, "pattern çok karmaşık: derlenmiş hali %d adım, en çok %d olabilir; büyük tekrar sayıları ({n}) ve uzun seçenek listeleri yerine satırın ayırt edici kısa bir parçasını ver", n, monitorMaxProgram), false
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, Fail(ClassInvalidInput, "pattern geçerli bir RE2 düzenli ifadesi değil: %v", err), false
	}
	return re, Result{}, true
}

// registerJobTools adds Monitor and TaskStop right after Bash when the
// session has a job manager. Without one they are not offered at all: a
// model handed tools that fail on every call wastes turns finding that out.
func registerJobTools(r *Registry, wd *Workdir) {
	scope := wd.Jobs()
	if !scope.Enabled() {
		return
	}
	r.Register(NewMonitor(scope))
	r.Register(NewTaskStop(scope))
}

// monitorTool follows the session's background jobs.
type monitorTool struct{ scope JobScope }

// NewMonitor builds the Monitor tool over one session's job scope.
func NewMonitor(scope JobScope) Tool { return &monitorTool{scope: scope} }

func (t *monitorTool) Name() string { return ToolMonitor }

// ReadOnly implements ReadOnlyTool: Monitor only observes. Reading moves
// the job's read cursor, which is the tool's own bookkeeping, not a change
// to any file, process or outside system.
func (t *monitorTool) ReadOnly() bool { return true }

// Schema is static (TASKS.md "H2.2c").
func (t *monitorTool) Schema() Schema {
	return Schema{
		Name: ToolMonitor,
		Description: "Bash'in arka plan işlerini izler (run_in_background ile başlatılan ya da süresi dolunca arka plana alınan). " +
			"job_id vermezsen bu oturumun işlerini listeler. job_id ile: iş bitene, pattern yeni bir çıktı satırıyla eşleşene ya da wait_ms dolana kadar bekler; " +
			"ilk satır durumu (çalışıyor / bitti ve çıkış kodu / durduruldu) ve neden döndüğünü söyler, ardından bir önceki okumadan beri gelen yeni çıktı gelir " +
			"(uzunsa baş + son; tam çıktı dosyada, Read ile okunur). İş bitince kendiliğinden haber gelmez.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "job_id": {"type": "string", "description": "İş kimliği (ör. bg-3f9a2c); verilmezse işler listelenir"},
    "wait_ms": {"type": "integer", "minimum": 0, "maximum": 600000, "description": "En çok bu kadar bekle, milisaniye (varsayılan 30000; 0 = beklemeden bak)"},
    "pattern": {"type": "string", "maxLength": 300, "description": "Go RE2 düzenli ifadesi: yeni bir çıktı satırı eşleşince erken döner. Kısa ve sade tut (büyük tekrar sayısı ya da uzun seçenek listesi reddedilir); 4 KiB'tan uzun satırlar 4 KiB'lık parçalar halinde eşleştirilir"}
  },
  "additionalProperties": false
}`),
	}
}

func (t *monitorTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		JobID   string `json:"job_id"`
		WaitMs  *int   `json:"wait_ms"`
		Pattern string `json:"pattern"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if t.scope.Manager == nil {
		return Fail(ClassInvalidInput, "arka plan işleri bu oturumda kullanılamıyor")
	}
	if strings.TrimSpace(in.JobID) == "" {
		if in.WaitMs != nil || in.Pattern != "" {
			return Fail(ClassInvalidInput, "wait_ms ve pattern bir job_id ile verilir; işleri listelemek için hiçbirini verme")
		}
		return t.list()
	}
	if res, ok := validJobID(in.JobID); !ok {
		return res
	}
	wait := monitorDefaultWait
	if in.WaitMs != nil {
		if *in.WaitMs < 0 || time.Duration(*in.WaitMs)*time.Millisecond > monitorMaxWait {
			return Fail(ClassInvalidInput, "wait_ms 0 ile %d arasında olmalı, %d verildi", monitorMaxWait.Milliseconds(), *in.WaitMs)
		}
		wait = time.Duration(*in.WaitMs) * time.Millisecond
	}
	var re *regexp.Regexp
	if in.Pattern != "" {
		var res Result
		var ok bool
		if re, res, ok = compileMonitorPattern(in.Pattern); !ok {
			return res
		}
	}

	m := t.scope.Manager
	j, err := m.get(t.scope.Session, in.JobID)
	if err != nil {
		return jobNotFound(in.JobID)
	}

	// The whole call is bounded by wait (or, for wait_ms=0, a small scan
	// budget), counted from here: the backlog scan below and the wait after
	// it share it.
	start := time.Now()
	scanBudget := wait
	if wait == 0 {
		scanBudget = monitorZeroWaitScan
	}
	deadline := start.Add(scanBudget)

	var hit <-chan struct{}
	reason := ""
	if re != nil {
		w, backlog := j.out.watch(re)
		defer j.out.unwatch(w)
		hit = w.hit
		matched, stopped := backlog.matches(re, func() bool {
			if ctx.Err() != nil || !time.Now().Before(deadline) {
				return true
			}
			select {
			case <-w.hit:
				return true
			default:
				return false
			}
		})
		switch {
		case matched:
			reason = fmt.Sprintf("desen eşleşti (%q)", in.Pattern)
		case stopped && ctx.Err() != nil:
			return Fail(ClassTimeout, "Monitor iptal edildi; %s işi etkilenmedi, çıktısı okunmadı", j.id)
		case stopped:
			select {
			case <-w.hit:
				reason = fmt.Sprintf("desen eşleşti (%q)", in.Pattern)
			default:
				// The job is not touched; what was not scanned is in the
				// output below (and in the file) all the same.
				if wait == 0 {
					reason = fmt.Sprintf("beklemeden bakıldı (wait_ms=0); eşleşme aranırken süre doldu (tarama bütçesi %s), birikmiş çıktının hepsi taranamadı", monitorZeroWaitScan)
				} else {
					reason = fmt.Sprintf("bekleme süresi (%s) doldu; eşleşme aranırken süre doldu, birikmiş çıktının hepsi taranamadı", wait)
				}
			}
		}
	}
	if reason == "" {
		select {
		case <-j.done:
			reason = "iş bitti"
		default:
		}
	}
	if reason == "" && wait == 0 {
		reason = "beklemeden bakıldı (wait_ms=0)"
	}
	if reason == "" {
		// No polling: the process exit, a matching line and the timer each
		// wake this select directly.
		timer := time.NewTimer(time.Until(start.Add(wait)))
		defer timer.Stop()
		select {
		case <-j.done:
			reason = "iş bitti"
		case <-hit:
			reason = fmt.Sprintf("desen eşleşti (%q)", in.Pattern)
		case <-timer.C:
			reason = fmt.Sprintf("bekleme süresi (%s) doldu, iş sürüyor", wait)
		case <-ctx.Done():
			// The turn stopped or the client left. The job is untouched and
			// its output stays unread for the next Monitor.
			return Fail(ClassTimeout, "Monitor iptal edildi; %s işi etkilenmedi, çıktısı okunmadı", j.id)
		}
	}
	return Ok(jobReport(m, j, reason, "yeni çıktı"))
}

// list renders the session's jobs, oldest first.
func (t *monitorTool) list() Result {
	m := t.scope.Manager
	jobs := m.list(t.scope.Session)
	if len(jobs) == 0 {
		return Ok("Bu oturumda arka plan işi yok. Gateway (ya da amadeus chat) yeniden başladıysa önceki işler durdurulmuş ve kayıtları silinmiştir; çıktı dosyaları oturumun spill dizininde durur.")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Bu oturumun arka plan işleri (%d):\n", len(jobs))
	for _, j := range jobs {
		status := j.snapshot().statusText(m.limits)
		fmt.Fprintf(&b, "%s  %s  %s", j.id, status, shortCommand(j.command))
		if j.out.unread() {
			b.WriteString("  [okunmamış çıktı var]")
		}
		b.WriteByte('\n')
		if path := j.out.filePath(); path != "" {
			fmt.Fprintf(&b, "  çıktı: %s\n", path)
		}
	}
	fmt.Fprintf(&b, "Yeni çıktı ve durum için %s'a job_id ver.", ToolMonitor)
	return Ok(b.String())
}

// taskStopTool ends one of the session's background jobs.
type taskStopTool struct{ scope JobScope }

// NewTaskStop builds the TaskStop tool over one session's job scope.
func NewTaskStop(scope JobScope) Tool { return &taskStopTool{scope: scope} }

func (t *taskStopTool) Name() string { return ToolTaskStop }

// Schema is static (TASKS.md "H2.2c").
func (t *taskStopTool) Schema() Schema {
	return Schema{
		Name: ToolTaskStop,
		Description: "Bu oturumun bir arka plan işini durdurur: süreç grubuna SIGTERM, birkaç saniye içinde çıkmazsa SIGKILL. " +
			"Son durumu ve bir önceki okumadan beri gelen çıktıyı döner. Zaten bitmiş işte hata vermez, durumunu söyler.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "job_id": {"type": "string", "description": "Durdurulacak işin kimliği (ör. bg-3f9a2c)"}
  },
  "required": ["job_id"],
  "additionalProperties": false
}`),
	}
}

func (t *taskStopTool) Execute(_ context.Context, input json.RawMessage) Result {
	var in struct {
		JobID string `json:"job_id"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if t.scope.Manager == nil {
		return Fail(ClassInvalidInput, "arka plan işleri bu oturumda kullanılamıyor")
	}
	if strings.TrimSpace(in.JobID) == "" {
		return Fail(ClassInvalidInput, "job_id zorunlu")
	}
	if res, ok := validJobID(in.JobID); !ok {
		return res
	}
	m := t.scope.Manager
	j, err := m.get(t.scope.Session, in.JobID)
	if err != nil {
		return jobNotFound(in.JobID)
	}
	if !j.isRunning() {
		return Ok(jobReport(m, j, "zaten bitmişti", "okunmamış çıktı"))
	}
	// Deliberately not bound to the call's context: a stop that began is
	// finished (bounded by StopGrace plus Bash's WaitDelay), so a cancelled
	// call never leaves a half-signalled process group behind.
	m.stop(j, stopTaskStop, m.limits.StopGrace)
	return Ok(jobReport(m, j, "durdurma tamamlandı", "son çıktı"))
}

// jobReport is the shared result of Monitor and TaskStop: the status line,
// the file, then the output since the last read (which this consumes).
func jobReport(m *JobManager, j *job, reason, outputLabel string) string {
	snap := j.snapshot()
	status := snap.statusText(m.limits)
	output := j.out.take()
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s — %s\n", j.id, status, reason)
	b.WriteString(jobFileLine(j.out.filePath()))
	if output == "" {
		b.WriteString("bir önceki okumadan beri yeni çıktı yok")
	} else {
		b.WriteString(outputLabel)
		b.WriteString(":\n")
		b.WriteString(output)
	}
	// A job that ended with a failure gets the same sandbox note a foreground
	// command does (H5.2b): the model reads it in Monitor or TaskStop. The job
	// remembers a denial seen in earlier reads, so the note comes with the final
	// report even when a previous Monitor took the text.
	if snap.state == jobExited && !snap.signaled && snap.exitCode != 0 && !j.out.bypassed {
		b.WriteString(sandboxNoteIf(j.out.sawDenial() || strings.Contains(output, sandboxDenialMarker)))
	}
	if !j.out.bypassed {
		b.WriteString(j.out.net.note(output, snap.state == jobExited && !snap.signaled && snap.exitCode != 0))
	}
	return b.String()
}

func validJobID(id string) (Result, bool) {
	if len(id) > jobIDMaxLen || !plainLabel(id) {
		return Fail(ClassInvalidInput, "job_id geçersiz"), false
	}
	return Result{}, true
}

// jobNotFound covers an id that never existed, one of another session (the
// message is the same, so it reveals nothing), and one lost to a restart or
// to record retention. The output file's location is described, not named.
func jobNotFound(id string) Result {
	return Fail(ClassNotFound, "%q adlı arka plan işi bu oturumda yok. Gateway (ya da amadeus chat) yeniden başladıysa iş durdurulmuş ve kaydı kaybolmuştur, "+
		"bitmiş işlerin kaydı da bir süre sonra silinir; çıktı dosyası oturumun spill dizininde durur. İşleri görmek için %s'u job_id vermeden çağır.", id, ToolMonitor)
}
