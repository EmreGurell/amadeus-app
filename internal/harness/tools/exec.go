package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/callerenv"
	"amadeus/internal/envfilter"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/shell"
)

const (
	bashMaxChars       = 30_000
	bashDefaultTimeout = 120 * time.Second
	bashMinTimeout     = 1 * time.Second
	bashMaxTimeout     = 10 * time.Minute
	bashWaitDelay      = 3 * time.Second
	// bashMaxDescription caps the optional label; it is shown on an
	// approval card and an activity row, not stored as prose.
	bashMaxDescription = 200
)

// bashTool runs a shell command in the session workdir.
//
// Scope note, stated plainly because it shapes what this tool can promise:
// the other file tools contain the model by resolving paths, but a shell can
// `cd` anywhere and no static inspection of a command line can prevent that.
// bash's real protections are the approval gate (every call is asked) and the
// blocklist (Adım 3) - not path containment. Sandboxed execution (Hermes's
// seven terminal backends) is out of scope for this slice, and that is
// recorded in Amadeus#20 rather than implied away here.
type bashTool struct{ wd *Workdir }

// NewBash builds the bash tool over wd.
func NewBash(wd *Workdir) Tool { return &bashTool{wd: wd} }

func (t *bashTool) Name() string { return ToolBash }

// Schema stays static on purpose: its bytes are part of the CLI's prompt
// cache prefix (TASKS.md "H2.2c"), so no date, counter, session id or path.
// There are two fixed variants: a session without a job manager gets the
// pre-H2.4 bytes unchanged (no run_in_background, no promise that a timeout
// keeps the command alive); one with a manager gets bashSchemaJobs.
func (t *bashTool) Schema() Schema {
	if t.wd.Jobs().Enabled() {
		return Schema{Name: ToolBash, Description: bashDescription + bashDescriptionJobs, Parameters: json.RawMessage(bashParametersJobs)}
	}
	return Schema{Name: ToolBash, Description: bashDescription, Parameters: json.RawMessage(bashParameters)}
}

const bashDescription = "Çalışma dizininde bir kabuk komutu çalıştırır. stdout ve stderr sırasıyla tek akışta döner. " +
	"Uzun çıktının başı ve sonu döner, ortası atlanır; tam çıktı bir dosyaya yazılır ve işaret satırında yolu verilir, " +
	"o dosyayı Read ile offset/limit vererek sayfalayabilirsin. Sıfır dışı çıkış command_failed olarak döner ve çıktı yine eklidir. " +
	"Başka bir dizinde çalıştırmak için cd yerine workdir ver."

const bashDescriptionJobs = " Uzun süren iş ve sunucular için & yerine run_in_background kullan. Süre dolunca komut öldürülmez, arka plana alınır. " +
	"Arka plan işi Monitor ile izlenir, TaskStop ile durdurulur; iş bitince kendiliğinden haber gelmez, sonucu görmek için turu bitirmeden Monitor ile bekle."

const bashParameters = `{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Çalıştırılacak komut"},
    "description": {"type": "string", "maxLength": 200, "description": "Komutun ne yaptığını anlatan kısa, tek satırlık etiket (onay kartında ve etkinlik satırında gösterilir; çalıştırılmaz)"},
    "workdir": {"type": "string", "description": "Komutun çalışacağı dizin: çalışma dizinine göreli ya da izin verilmiş mutlak yol (varsayılan: çalışma dizini)"},
    "timeout_ms": {"type": "integer", "minimum": 1000, "maximum": 600000, "description": "Zaman aşımı, milisaniye (varsayılan 120000)"},
    "unsandboxed": {"type": "boolean", "description": "Only meaningful while the sandbox is on. Asks the user, every time, to run this one command outside it. Use it only after a command failed because of the sandbox; do not use it otherwise"}
  },
  "required": ["command"],
  "additionalProperties": false
}`

const bashParametersJobs = `{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Çalıştırılacak komut"},
    "description": {"type": "string", "maxLength": 200, "description": "Komutun ne yaptığını anlatan kısa, tek satırlık etiket (onay kartında ve etkinlik satırında gösterilir; çalıştırılmaz)"},
    "workdir": {"type": "string", "description": "Komutun çalışacağı dizin: çalışma dizinine göreli ya da izin verilmiş mutlak yol (varsayılan: çalışma dizini)"},
    "timeout_ms": {"type": "integer", "minimum": 1000, "maximum": 600000, "description": "Zaman aşımı, milisaniye (varsayılan 120000); dolunca komut öldürülmez, arka plana alınır"},
    "run_in_background": {"type": "boolean", "description": "true ise komut arka planda başlar ve araç hemen iş kimliğiyle döner; timeout_ms ile birlikte verilmez"},
    "unsandboxed": {"type": "boolean", "description": "Only meaningful while the sandbox is on. Asks the user, every time, to run this one command outside it. Use it only after a command failed because of the sandbox; do not use it otherwise"}
  },
  "required": ["command"],
  "additionalProperties": false
}`

func (t *bashTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		Command         string `json:"command"`
		Description     string `json:"description"`
		Workdir         string `json:"workdir"`
		TimeoutMs       int    `json:"timeout_ms"`
		RunInBackground bool   `json:"run_in_background"`
		Unsandboxed     bool   `json:"unsandboxed"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.Command) == "" {
		return Fail(ClassInvalidInput, "command zorunlu")
	}
	// description is a label, never executed and never shown in place of the
	// command (the approval summary is built from command alone). Bounded and
	// single-line so it cannot push the real command off a card.
	if n := utf8.RuneCountInString(in.Description); n > bashMaxDescription {
		return Fail(ClassInvalidInput, "description en fazla %d karakter olabilir, %d verildi", bashMaxDescription, n)
	}
	if !plainLabel(in.Description) {
		return Fail(ClassInvalidInput, "description tek satır, kontrol karakteri ve kaçış dizisi içermeyen düz metin olmalı")
	}

	jobs := t.wd.Jobs()
	if in.RunInBackground {
		if in.TimeoutMs != 0 {
			return Fail(ClassInvalidInput, "timeout_ms arka plan işinde kullanılmaz: iş Monitor ile izlenir, TaskStop ile durdurulur")
		}
		if !jobs.Enabled() {
			return Fail(ClassInvalidInput, "run_in_background bu oturumda kullanılamıyor (arka plan iş yöneticisi yok); komutu ön planda çalıştır")
		}
	}

	timeout := bashDefaultTimeout
	if in.TimeoutMs != 0 {
		timeout = time.Duration(in.TimeoutMs) * time.Millisecond
		if timeout < bashMinTimeout || timeout > bashMaxTimeout {
			return Fail(ClassInvalidInput, "timeout_ms %d ile %d arasında olmalı, %d verildi",
				bashMinTimeout.Milliseconds(), bashMaxTimeout.Milliseconds(), in.TimeoutMs)
		}
	}

	// The sandbox setting is read once for the whole call: it can change while the
	// gateway runs (H5.2e), and a call must not see half of a change.
	use := newCageUse()

	// -bash-sandbox=strict: no cage, no command (H5.2b).
	if res, ok := sandboxRequired(use.view); !ok {
		return res
	}

	dir := t.wd.Root()
	if in.Workdir != "" {
		resolved, res, ok := t.resolveDir(ctx, in.Workdir)
		if !ok {
			return res
		}
		dir = resolved
	}

	// unsandboxed means something only while a cage is on; otherwise it is
	// ignored without a word (the schema does not change with the mode). The
	// gate's checks ran before this call, so the card is the last step.
	if in.Unsandboxed && use.view.State == sandbox.StateOn {
		if res, ok := t.confirmUnsandboxed(ctx, in.Command, dir, in.RunInBackground); !ok {
			return res
		}
		use.bypass, use.net = true, nil
	}

	if in.RunInBackground {
		return withUnsandboxedNote(t.startBackground(ctx, jobs, in.Command, dir, use), use)
	}
	return withUnsandboxedNote(t.runForeground(ctx, jobs, in.Command, dir, timeout, use), use)
}

// command builds the shell process for one call. Never exec.CommandContext:
// a foreground command that outlives its timeout is handed to the job
// manager alive (H2.4), so no context may kill it behind the tool's back.
// The call's own cancellation is handled explicitly in runForeground.
func (t *bashTool) command(ctx context.Context, command, dir string) (*exec.Cmd, error) {
	return t.commandUnder(ctx, command, dir, newCageUse())
}

// commandUnder is command for a call that has read the sandbox setting already.
func (t *bashTool) commandUnder(ctx context.Context, command, dir string, use cageUse) (*exec.Cmd, error) {
	sh, err := shell.Path()
	if err != nil {
		return nil, err
	}
	argv := []string{sh, "-c", command}
	var cleanup func()
	// The command runs on behalf of the session: an `amadeus` it starts knows who is calling.
	// envfilter drops the gateway's own credentials first (H5.2a). The user's own
	// variables stay in the default mode: see the envfilter package doc.
	env := callerenv.Append(ctx, envfilter.Environ())
	if use.caged() {
		// One call, one policy: derived from the session's boundary as it is
		// now, so a root granted a minute ago is in it.
		policy := t.wd.sandboxPolicy(use.view.Config.Keychain)
		done := func() {}
		if use.net != nil {
			if env, done, err = use.net.limit(&policy, env); err != nil {
				return nil, err
			}
		}
		argv, cleanup, err = sandbox.Wrap(policy, sh, command)
		if err != nil {
			done()
			return nil, err
		}
		profile := cleanup
		cleanup = func() { profile(); done() }
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	configureCommandProcess(cmd)
	// After the shell exits, wait this long for the output pipe to drain and
	// then close it. Without it a child that inherited the pipe (a command
	// ending in &, a dev server) keeps Wait blocked.
	cmd.WaitDelay = bashWaitDelay
	if cleanup != nil {
		cleanups.Store(cmd, cleanup)
	}
	return cmd, nil
}

// cleanups holds the cleanup of a sandboxed command's profile file (only a
// profile too large for the argument list has one), keyed by its process;
// startCommand runs it once the process is over.
var cleanups sync.Map // *exec.Cmd -> func()

func runCleanup(cmd *exec.Cmd) {
	if f, ok := cleanups.LoadAndDelete(cmd); ok {
		f.(func())()
	}
}

// startCommand starts cmd and delivers its Wait result on the returned
// channel, exactly once. Whoever owns the process - the foreground call or,
// after a handoff, the job manager - receives from it.
func startCommand(cmd *exec.Cmd) (<-chan error, error) {
	if err := cmd.Start(); err != nil {
		runCleanup(cmd)
		return nil, err
	}
	wait := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		runCleanup(cmd)
		wait <- err
	}()
	return wait, nil
}

// runForeground runs the command and waits for whichever comes first: the
// command ends, the call is cancelled (killed, as always), or timeout passes
// (handed to the job manager when there is one, killed otherwise).
func (t *bashTool) runForeground(ctx context.Context, jobs JobScope, command, dir string, timeout time.Duration, use cageUse) Result {
	cmd, err := t.commandUnder(ctx, command, dir, use)
	if err != nil {
		return Fail(ClassCommandFailed, "komut çalıştırılamadı: %v", err)
	}

	// stdout and stderr share one writer on purpose: a model debugging a
	// failed build needs them interleaved in the order they happened, and
	// splitting them into two blocks loses exactly that ordering. The writer
	// keeps only head + tail in memory and streams the rest to the session's
	// spill file (output.go, spill.go). It sits behind a switch so a handoff
	// can redirect the rest of the stream to the job.
	capture := newOutputCapture(bashMaxChars, t.wd.Spill(), SpillFileStem(ToolBash, ToolCallID(ctx)))
	sink := &switchWriter{w: capture}
	cmd.Stdout = sink
	cmd.Stderr = sink

	start := time.Now()
	wait, err := startCommand(cmd)
	if err != nil {
		return Fail(ClassCommandFailed, "komut çalıştırılamadı: %v%s", err, withOutput(capture.Finish()))
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err = <-wait:
	case <-ctx.Done():
		// The turn was stopped or the MCP client went away: the command dies
		// with the call, as it always did. Jobs already in the background are
		// not touched.
		_ = killProcessGroup(cmd)
		<-wait
		output := capture.Finish()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Fail(ClassTimeout, "komut %s içinde bitmedi%s", timeout, withOutput(output))
		}
		return Fail(ClassTimeout, "komut iptal edildi%s", withOutput(output))
	case <-timer.C:
		select {
		case err = <-wait:
		default:
			return t.timedOut(ctx, jobs, cmd, command, dir, capture, sink, wait, start, timeout, use)
		}
	}
	elapsed := time.Since(start)
	// The shell exited cleanly but a child it left running still held the output
	// pipe, so WaitDelay closed the pipe. That is a success: everything the
	// command itself printed has been captured.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	output := capture.Finish()

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// A non-zero exit is NOT a tool failure in the harness sense - it
			// is a normal, informative outcome (`go test` failing is data the
			// model needs). It comes back as IsError so the model notices,
			// with the code and the output it printed.
			if use.caged() {
				// A command that failed inside the cage is the one thing that may
				// later be asked for outside it (H5.2e).
				t.wd.cageFailures().record(command, dir, strings.Contains(output, sandboxDenialMarker), use.net.refused()...)
			}
			return Fail(ClassCommandFailed, "komut %d koduyla çıktı (%s)%s%s",
				exitErr.ExitCode(), elapsed.Round(time.Millisecond), withOutput(output), sandboxNoteUse(use, output)+use.net.note(output, true))
		}
		return Fail(ClassCommandFailed, "komut çalıştırılamadı: %v%s", err, withOutput(output))
	}

	if output == "" {
		// Empty stdout on success is ambiguous to a model ("did it run?"), so
		// say what happened instead of returning nothing.
		return Ok(fmt.Sprintf("(çıktı yok, komut başarıyla bitti - %s)", elapsed.Round(time.Millisecond)) + use.net.note("", false))
	}
	return Ok(output + use.net.note("", false))
}

type noJobHandoffKey struct{}

// WithoutJobHandoff marks ctx so that a foreground Bash command still running
// at its timeout is killed, not handed to the job manager (H5.1d fix 1).
// Plan mode sets it: TaskStop is refused there, so a handed-off job would run
// with nobody able to stop it until the plan is approved.
func WithoutJobHandoff(ctx context.Context) context.Context {
	return context.WithValue(ctx, noJobHandoffKey{}, true)
}

// JobHandoffAllowed reports whether ctx lets a timed-out command become a
// background job (not marked by WithoutJobHandoff).
func JobHandoffAllowed(ctx context.Context) bool {
	no, _ := ctx.Value(noJobHandoffKey{}).(bool)
	return !no
}

// timedOut handles a foreground command still running at its timeout.
//
// With a job manager the command is NOT killed: it becomes a background job
// and the call returns what it printed so far. That is not an error
// (IsError=false): nothing failed, the work goes on, and an error result
// would read as "run it again" - exactly the waste this prevents. The first
// line says plainly that the command has not finished.
//
// Without a manager, or with its limits full, the command is killed and the
// call fails with timeout, as before H2.4; with a manager the message says
// why it could not be kept.
func (t *bashTool) timedOut(ctx context.Context, jobs JobScope, cmd *exec.Cmd, command, dir string, capture *outputCapture, sink *switchWriter, wait <-chan error, start time.Time, timeout time.Duration, use cageUse) Result {
	kill := func(reason string) Result {
		_ = killProcessGroup(cmd)
		<-wait
		output := capture.Finish()
		if reason == "" {
			return Fail(ClassTimeout, "komut %s içinde bitmedi%s", timeout, withOutput(output))
		}
		return Fail(ClassTimeout, "komut %s içinde bitmedi; arka plana alınamadı (%s), öldürüldü%s", timeout, reason, withOutput(output))
	}
	if !jobs.Enabled() {
		return kill("")
	}
	if !JobHandoffAllowed(ctx) {
		return kill("plan modu açık: arka plan işi plan onaylanana kadar durdurulamaz")
	}
	j, err := jobs.Manager.reserve(jobs.Session, command)
	if err != nil {
		return kill(jobs.Manager.jobLimitError(err))
	}

	// Under the switch's lock no write reaches either side: everything
	// printed so far is in capture, everything after goes to the job.
	sink.mu.Lock()
	file, ferr := capture.detachSpill()
	note := ""
	if ferr != nil {
		note = "tam çıktı dosyaya yazılamadı"
	} else if file != nil && file.capped {
		note = fmt.Sprintf("dosya %s sınırında kesildi, sonrası dosyada yok", formatSize(file.max))
	}
	out := newJobOutput(file, note, capture.lines())
	out.bypassed, out.net = use.bypass, use.net
	t.watchCageFailure(out, command, dir, use)
	// The line the command was in the middle of printing continues in the
	// job: a pattern must see it whole when it completes.
	out.adoptCarry(capture.unfinishedLine(jobMatchChunk))
	sink.w = out
	sink.mu.Unlock()
	if hook := jobs.Manager.beforeAdopt; hook != nil {
		hook()
	}
	jobs.Manager.adopt(j, cmd, out, start, wait)

	soFar := strings.TrimRight(capture.render(out.filePath(), note), "\n")
	var b strings.Builder
	select {
	case <-j.done:
		// Already over: shutdown began in the handoff window (adopt then
		// stops the job itself), or the command ended right at the timeout.
		// "Still running" would send the model to wait for nothing.
		fmt.Fprintf(&b, "komut %s içinde bitmedi; arka plana alındı ama iş devirde sona erdi: %s: %s\n",
			timeout, j.id, j.snapshot().statusText(jobs.Manager.limits))
		b.WriteString(jobFileLine(out.filePath()))
		fmt.Fprintf(&b, "Devirden sonra çıktı geldiyse %s (job_id %q) ile okunur.\n", ToolMonitor, j.id)
	default:
		fmt.Fprintf(&b, "komut %s içinde bitmedi; öldürülmedi, arka planda sürüyor: %s\n", timeout, j.id)
		b.WriteString(jobFileLine(out.filePath()))
		b.WriteString(jobHowTo(j.id))
	}
	if soFar == "" {
		b.WriteString("şimdiye kadar çıktı yok")
	} else {
		b.WriteString("şimdiye kadarki çıktı:\n")
		b.WriteString(soFar)
	}
	return Ok(b.String())
}

// startBackground starts command as a background job and returns at once.
// Its output always goes to a file in the session's spill directory (when
// spill is on), however small, so Read can page through it while it runs.
func (t *bashTool) startBackground(ctx context.Context, jobs JobScope, command, dir string, use cageUse) Result {
	j, err := jobs.Manager.reserve(jobs.Session, command)
	if err != nil {
		return Fail(ClassBudgetExceeded, "arka plan işi başlatılamadı: %s", jobs.Manager.jobLimitError(err))
	}
	var file *spillFile
	note := ""
	if spill := t.wd.Spill(); spill.Dir != "" {
		if file, err = openSpillFile(spill, SpillFileStem(ToolBash, ToolCallID(ctx))); err != nil {
			file, note = nil, "tam çıktı dosyaya yazılamadı"
		}
	}
	out := newJobOutput(file, note, 0)
	out.bypassed, out.net = use.bypass, use.net
	t.watchCageFailure(out, command, dir, use)
	cmd, err := t.commandUnder(ctx, command, dir, use)
	if err != nil {
		jobs.Manager.cancelReserve(j)
		if file != nil {
			_ = file.close()
			_ = os.Remove(file.path)
		}
		return Fail(ClassCommandFailed, "komut çalıştırılamadı: %v", err)
	}
	cmd.Stdout = out
	cmd.Stderr = out
	start := time.Now()
	wait, err := startCommand(cmd)
	if err != nil {
		jobs.Manager.cancelReserve(j)
		if file != nil {
			_ = file.close()
			_ = os.Remove(file.path)
		}
		return Fail(ClassCommandFailed, "komut çalıştırılamadı: %v", err)
	}
	jobs.Manager.adopt(j, cmd, out, start, wait)

	var b strings.Builder
	fmt.Fprintf(&b, "arka plan işi başladı: %s\n", j.id)
	b.WriteString(jobFileLine(out.filePath()))
	b.WriteString(strings.TrimSuffix(jobHowTo(j.id), "\n"))
	return Ok(b.String())
}

// jobFileLine names the job's output file, or says there is none.
func jobFileLine(path string) string {
	if path == "" {
		return "çıktı dosyası yok (yalnız Monitor'un baş + son görünümü)\n"
	}
	return "çıktı dosyası: " + path + "\n"
}

// jobHowTo is the one line telling the model how to follow a job. The last
// sentence matters most: nothing arrives by itself when the job ends.
func jobHowTo(id string) string {
	return fmt.Sprintf("İzlemek için %s (job_id %q), durdurmak için %s. İş bitince kendiliğinden haber gelmez; sonucu görmek için turu bitirmeden %s ile bekle.\n",
		ToolMonitor, id, ToolTaskStop, ToolMonitor)
}

// switchWriter forwards writes to w, which a handoff replaces under mu.
type switchWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *switchWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// resolveDir validates the workdir argument against the call's own view of
// the workdir (a one-time grant for this call counts, ForContext).
func (t *bashTool) resolveDir(ctx context.Context, path string) (string, Result, bool) {
	if strings.ContainsAny(path, "\x00\r\n") {
		return "", Fail(ClassInvalidInput, "workdir geçersiz karakter içeriyor"), false
	}
	dir, err := t.wd.ForContext(ctx).ResolveExecDir(path)
	switch {
	case err == nil:
		return dir, Result{}, true
	case errors.Is(err, ErrOutsideWorkdir), errors.Is(err, ErrSecretPath):
		return "", Fail(ClassOutsideWorkdir, "workdir %s yazılabilir çalışma kapsamının dışında", path), false
	case os.IsNotExist(err):
		return "", Fail(ClassNotFound, "workdir %s yok", path), false
	case errors.Is(err, errNotDirectory):
		return "", Fail(ClassInvalidInput, "workdir %s bir dizin değil", path), false
	default:
		return "", Fail(ClassInvalidInput, "workdir %s: %v", path, err), false
	}
}

// plainLabel reports whether s can be shown as one line of plain text: no
// control character (C0 incl. tab/CR/LF/ESC, DEL, C1 incl. U+0085 NEL and
// U+009B CSI) and no Unicode line or paragraph separator. ESC is what starts
// an ANSI sequence, so rejecting controls also rejects every terminal escape.
func plainLabel(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return false
		}
	}
	return true
}

// withOutput appends captured (already budgeted) output to an error message,
// or nothing when the command printed nothing at all.
func withOutput(output string) string {
	if output == "" {
		return ""
	}
	return "\n" + output
}
