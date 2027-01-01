package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"amadeus/internal/harness/room"
)

// A Workflow in the background (H7.4d): the call answers at once with a run id,
// the script goes on after the turn, and its answer waits in the room database.
// Monitor reads it and TaskStop ends it, by the run id; the gateway wakes the
// chat when it is over (httpapi/chat_subagent_wake.go).

const (
	workflowRunPrefix = "wf-"
	// workflowRunLimit bounds the bookkeeping writes around a run.
	workflowRunLimit = 10 * time.Second
	workflowRunList  = 10
)

// workflowRunHead is how long a start waits for a script that ends at once (a
// syntax error, a refused bot): the model is told right there. A variable for tests.
var workflowRunHead = 1500 * time.Millisecond

const workflowBackgroundDescription = "\nUzun sürecek işte run_in_background: true ver: çağrı hemen run_id ile döner, betik turun bittikten sonra da sürer. " +
	"Durumu ve sonucu Monitor (job_id = run_id) okur, TaskStop durdurur. Arka planda kullanıcıdan izin istenmez: agent() izin gerektiriyorsa Error fırlar; o zaman aynı betiği run_in_background vermeden çalıştır."

const workflowParametersBackground = `{
  "type": "object",
  "properties": {
    "script": {"type": "string", "description": "JavaScript betiği (async fonksiyon gövdesi), en çok 32 KiB"},
    "title": {"type": "string", "maxLength": 80, "description": "Ne yaptığını anlatan kısa başlık (kullanıcıya gösterilir)"},
    "run_in_background": {"type": "boolean", "description": "true ise betik arka planda sürer ve çağrı hemen run_id ile döner"}
  },
  "required": ["script", "title"],
  "additionalProperties": false
}`

// WorkflowRuns are the gateway's background runs, shared by every turn.
type WorkflowRuns struct {
	Store *room.Store
	// Wakes says whether the chat is woken when a run ends. Where it is not,
	// nothing would tell the person of a run or let them stop it, so there is
	// no background run (nil: tests, there is).
	Wakes func() bool

	mu   sync.Mutex
	live map[string]*workflowRun
}

type workflowRun struct {
	id, chat, title string
	started         time.Time
	cancel          context.CancelFunc
	done            chan struct{} // closed once the answer is written
	// Guarded by WorkflowRuns.mu: over is set once the script has ended, and a
	// stop that comes later stopped nothing.
	stopped, over bool
}

// start records a run and lets work go on without the caller.
func (r *WorkflowRuns) start(ctx context.Context, chat, title string, work func(context.Context) Result) (*workflowRun, error) {
	run := &workflowRun{id: workflowRunPrefix + randomHex(4), chat: chat, title: title, started: time.Now(), done: make(chan struct{})}
	if err := r.Store.StartWorkflowRun(ctx, run.id, chat, title); err != nil {
		return nil, err
	}
	// Of the turn only the call's id goes on.
	runCtx, cancel := context.WithCancel(context.WithValue(context.Background(), toolCallIDKey{}, ToolCallID(ctx)))
	run.cancel = cancel
	r.mu.Lock()
	if r.live == nil {
		r.live = map[string]*workflowRun{}
	}
	r.live[run.id] = run
	r.mu.Unlock()
	go func() {
		defer close(run.done)
		defer cancel()
		res := guarded(runCtx, work)
		status := room.ResultOK
		if res.IsError {
			status = room.ResultFailed
		}
		r.mu.Lock()
		run.over = true
		if run.stopped {
			status = room.ResultInterrupted
		}
		r.mu.Unlock()
		// A write that fails would leave the run "running" until a restart: it is
		// tried for about half an hour.
		for try := 1; ; try++ {
			ctx, cancel := context.WithTimeout(context.Background(), workflowRunLimit)
			err := r.Store.FinishWorkflowRun(ctx, run.id, status, res.Output)
			cancel()
			if err == nil {
				break
			}
			if try == 1 || try == 60 {
				log.Printf("workflow: arka plan koşusunun sonucu yazılamadı (%s, %d. deneme): %v", run.id, try, err)
			}
			if try == 60 || errors.Is(err, room.ErrClosed) {
				break
			}
			time.Sleep(time.Duration(min(try, 30)) * time.Second)
		}
		r.mu.Lock()
		delete(r.live, run.id)
		r.mu.Unlock()
	}()
	return run, nil
}

// guarded keeps a panic of a run, which no turn catches, inside the run.
func guarded(ctx context.Context, work func(context.Context) Result) (res Result) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("workflow: arka plan koşusu çöktü: %v", p)
			res = Fail(ClassInvalidInput, "iş akışı beklenmedik bir hatayla durdu")
		}
	}()
	return work(ctx)
}

func (r *WorkflowRuns) find(chat, id string) *workflowRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run := r.live[id]; run != nil && run.chat == chat {
		return run
	}
	return nil
}

// stop ends a run, its helpers with it (workflowAgentRun.stop), and says
// whether there was still something to end.
func (r *WorkflowRuns) stop(run *workflowRun) bool {
	r.mu.Lock()
	run.stopped = !run.over
	stopped := run.stopped
	r.mu.Unlock()
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(workflowAgentStop):
	}
	return stopped
}

// Running is the chat's run under way (a chat has at most one), for the person's strip.
func (r *WorkflowRuns) Running(chat string) (title string, since time.Time, ok bool) {
	if r == nil {
		return "", time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range r.live {
		if run.chat == chat && !run.stopped && !run.over {
			return run.title, run.started, true
		}
	}
	return "", time.Time{}, false
}

// StopChat ends the chat's run for the person and says whether there was one.
func (r *WorkflowRuns) StopChat(chat string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	var mine *workflowRun
	for _, run := range r.live {
		if run.chat == chat && !run.stopped && !run.over {
			mine = run
		}
	}
	r.mu.Unlock()
	if mine == nil {
		return false
	}
	return r.stop(mine)
}

// background answers a Workflow call with run_in_background.
func (t *workflowTool) background(ctx context.Context, title string, work func(context.Context) Result, release func()) Result {
	runs := t.cfg.Background
	run, err := runs.start(ctx, t.cfg.SessionID, title, work)
	if err != nil {
		release()
		log.Printf("workflow: arka plan koşusu kaydedilemedi (session %s): %v", t.cfg.SessionID, err)
		return Fail(ClassInvalidInput, "arka plan koşusu başlatılamadı; betiği run_in_background vermeden çalıştır")
	}
	head := time.NewTimer(workflowRunHead)
	defer head.Stop()
	select {
	case <-run.done:
		if res, ok := runs.collect(ctx, t.cfg.SessionID, run.id); ok {
			return res
		}
	case <-ctx.Done():
		runs.stop(run)
		return Fail(ClassTimeout, "tur durduruldu, arka plan koşusu da durduruldu")
	case <-head.C:
	}
	note := "Betik arka planda sürüyor; bitince bu sohbet kendiliğinden uyandırılır, beklemene gerek yok. Kullanıcıya işin sürdüğünü söyleyip turu bitirebilirsin. Ara durum için " +
		ToolMonitor + " (job_id: " + run.id + ")"
	return Ok(string(marshalPlain(map[string]string{"status": room.WorkflowRunning, "run_id": run.id, "note": note + "."})))
}

// collect is the answer of a run that ended at once.
func (r *WorkflowRuns) collect(ctx context.Context, chat, id string) (Result, bool) {
	row, found, err := r.Store.WorkflowRunFor(ctx, chat, id)
	if err != nil || !found || row.Status == room.WorkflowRunning {
		return Result{}, false
	}
	_ = r.Store.CollectWorkflowRun(ctx, id)
	return Result{Output: row.Output, IsError: row.Status != room.ResultOK}, true
}

// report is Monitor's and TaskStop's answer about one run.
func (r *WorkflowRuns) report(ctx context.Context, chat, id string) Result {
	row, found, err := r.Store.WorkflowRunFor(ctx, chat, id)
	if err != nil {
		return Fail(ClassInvalidInput, "arka plan koşusu okunamadı: %v", err)
	}
	if !found {
		return Fail(ClassNotFound, "%q adlı arka plan iş akışı bu sohbette yok", id)
	}
	head := workflowRunLine(row)
	if row.Status == room.WorkflowRunning {
		return Ok(head)
	}
	if err := r.Store.CollectWorkflowRun(ctx, id); err != nil {
		log.Printf("workflow: koşu okundu diye yazılamadı (%s): %v", id, err)
	}
	return Ok(head + "\nyanıt:\n" + row.Output)
}

func workflowRunLine(row room.WorkflowRun) string {
	status := ""
	switch row.Status {
	case room.WorkflowRunning:
		status = fmt.Sprintf("çalışıyor (%s)", roundElapsed(time.Since(row.CreatedAt)))
	case room.ResultOK:
		status = "bitti"
	case room.ResultInterrupted:
		status = "durduruldu"
	default:
		status = "yarım kaldı"
	}
	return fmt.Sprintf("%s: %s — Workflow: %s", row.ID, status, shortCommand(row.Title))
}

// WorkflowRunTools gives Monitor and TaskStop of the chat its background runs;
// false when the chat has no such tools, and so no background run either.
func WorkflowRunTools(r *Registry, runs *WorkflowRuns, sessionID string) bool {
	monitor, ok := r.Get(ToolMonitor)
	stop, ok2 := r.Get(ToolTaskStop)
	if !ok || !ok2 || runs == nil || runs.Store == nil || (runs.Wakes != nil && !runs.Wakes()) {
		return false
	}
	r.Replace(ToolMonitor, &workflowMonitorTool{Tool: monitor, runs: runs, sessionID: sessionID})
	r.Replace(ToolTaskStop, &workflowStopTool{Tool: stop, runs: runs, sessionID: sessionID})
	return true
}

// workflowRunID is the run a call names, "" when it is about something else.
func workflowRunID(input json.RawMessage) string {
	var in struct {
		JobID string `json:"job_id"`
	}
	if json.Unmarshal(input, &in) != nil || !strings.HasPrefix(in.JobID, workflowRunPrefix) || len(in.JobID) > jobIDMaxLen {
		return ""
	}
	return in.JobID
}

type workflowMonitorTool struct {
	Tool
	runs      *WorkflowRuns
	sessionID string
}

func (t *workflowMonitorTool) ReadOnly() bool { return true }

func (t *workflowMonitorTool) Schema() Schema {
	s := t.Tool.Schema()
	s.Description += " Arka plandaki Workflow koşularını da (wf-...) gösterir ve bitince yanıtlarını verir; onlarda pattern kullanılmaz."
	return s
}

func (t *workflowMonitorTool) Execute(ctx context.Context, input json.RawMessage) Result {
	id := workflowRunID(input)
	if id == "" {
		res := t.Tool.Execute(ctx, input)
		var in map[string]any
		if res.IsError || (json.Unmarshal(input, &in) == nil && len(in) > 0) {
			return res
		}
		rows, err := t.runs.Store.WorkflowRunsOf(ctx, t.sessionID, workflowRunList)
		if err != nil || len(rows) == 0 {
			return res
		}
		res.Output += "\n\nArka plan iş akışları (yeniden eskiye):"
		for _, row := range rows {
			res.Output += "\n" + workflowRunLine(row)
			if !row.Collected && (row.Status == room.ResultOK || row.Status == room.ResultFailed) {
				res.Output += "  [okunmamış yanıt var]"
			}
		}
		return res
	}
	var in struct {
		JobID   string `json:"job_id"`
		WaitMs  *int   `json:"wait_ms"`
		Pattern string `json:"pattern"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if in.Pattern != "" {
		return Fail(ClassInvalidInput, "Workflow koşusunda pattern kullanılmaz; yalnız wait_ms ver")
	}
	wait := monitorDefaultWait
	if in.WaitMs != nil {
		wait = time.Duration(*in.WaitMs) * time.Millisecond
		if wait < 0 || wait > monitorMaxWait {
			return Fail(ClassInvalidInput, "wait_ms 0 ile %d arasında olmalı, %d verildi", monitorMaxWait.Milliseconds(), *in.WaitMs)
		}
	}
	if run := t.runs.find(t.sessionID, id); run != nil && wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-run.done:
		case <-timer.C:
		case <-ctx.Done():
			return Fail(ClassTimeout, "Monitor iptal edildi; %s koşusu etkilenmedi", id)
		}
	}
	return t.runs.report(ctx, t.sessionID, id)
}

type workflowStopTool struct {
	Tool
	runs      *WorkflowRuns
	sessionID string
}

func (t *workflowStopTool) Schema() Schema {
	s := t.Tool.Schema()
	s.Description += " Arka plandaki bir Workflow koşusunu da (wf-...) yardımcı botlarıyla birlikte durdurur."
	return s
}

func (t *workflowStopTool) Execute(ctx context.Context, input json.RawMessage) Result {
	id := workflowRunID(input)
	if id == "" {
		return t.Tool.Execute(ctx, input)
	}
	if run := t.runs.find(t.sessionID, id); run != nil {
		t.runs.stop(run)
	}
	return t.runs.report(context.WithoutCancel(ctx), t.sessionID, id)
}
