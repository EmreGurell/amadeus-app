package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// probe is shared by the fake tools of one test. Every call logs start:<id>
// and end:<id>, tracks how many calls are inside Execute at once, and can
// wait on a per-group barrier: a barrier of size n opens only when n calls of
// its group have started, so a group that passes it provably ran together -
// no call of it could finish before all had begun. A sequential loop never
// opens a barrier of 2 or more; the long safety timeout turns that into a
// failing result instead of a hung test, it measures nothing.
type probe struct {
	mu       sync.Mutex
	log      []string
	active   int
	peak     int
	barriers map[string]*barrier
	started  chan string   // optional: receives every start
	release  chan struct{} // optional: calls with "hold" wait for it to close
}

type barrier struct {
	need, arrived int
	open          chan struct{}
}

const barrierSafety = 10 * time.Second

func newProbe(groups map[string]int) *probe {
	p := &probe{barriers: make(map[string]*barrier)}
	for g, n := range groups {
		p.barriers[g] = &barrier{need: n, open: make(chan struct{})}
	}
	return p
}

type probeInput struct {
	ID    string `json:"id"`
	Group string `json:"g"`
	// Hold waits for probe.release; UntilCancel waits for the call's ctx.
	Hold        bool `json:"hold"`
	UntilCancel bool `json:"until_cancel"`
	Panic       bool `json:"panic"`
}

func (p *probe) run(ctx context.Context, input json.RawMessage) tools.Result {
	var in probeInput
	_ = json.Unmarshal(input, &in)

	p.mu.Lock()
	p.log = append(p.log, "start:"+in.ID)
	p.active++
	if p.active > p.peak {
		p.peak = p.active
	}
	b := p.barriers[in.Group]
	if b != nil {
		b.arrived++
		if b.arrived == b.need {
			close(b.open)
		}
	}
	p.mu.Unlock()
	if p.started != nil {
		p.started <- in.ID
	}

	defer func() {
		p.mu.Lock()
		p.log = append(p.log, "end:"+in.ID)
		p.active--
		p.mu.Unlock()
	}()

	if in.Panic {
		panic("probe: istenen panik")
	}
	if b != nil {
		select {
		case <-b.open:
		case <-time.After(barrierSafety):
			return tools.Fail(tools.ClassTimeout, "bariyer açılmadı: %s grubu birlikte çalışmadı", in.Group)
		}
	}
	if in.Hold {
		select {
		case <-p.release:
		case <-time.After(barrierSafety):
			return tools.Fail(tools.ClassTimeout, "bırakılmadı")
		}
	}
	if in.UntilCancel {
		select {
		case <-ctx.Done():
			return tools.Fail(tools.ClassTimeout, "iptal edildi: %s", in.ID)
		case <-time.After(barrierSafety):
			return tools.Fail(tools.ClassTimeout, "iptal gelmedi")
		}
	}
	return tools.Ok("out:" + in.ID)
}

func (p *probe) events() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.log...)
}

func (p *probe) peakActive() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak
}

func (p *probe) activeNow() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// parallelProbe is a parallel-safe fake tool; seqProbe the same tool without
// the mark.
type parallelProbe struct {
	name string
	p    *probe
}

func (t *parallelProbe) Name() string { return t.name }
func (t *parallelProbe) Schema() tools.Schema {
	return tools.Schema{Name: t.name, Description: "probe", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (t *parallelProbe) Execute(ctx context.Context, in json.RawMessage) tools.Result {
	return t.p.run(ctx, in)
}
func (t *parallelProbe) ParallelSafe() bool { return true }

type seqProbe struct {
	name string
	p    *probe
}

func (t *seqProbe) Name() string { return t.name }
func (t *seqProbe) Schema() tools.Schema {
	return tools.Schema{Name: t.name, Description: "probe", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (t *seqProbe) Execute(ctx context.Context, in json.RawMessage) tools.Result {
	return t.p.run(ctx, in)
}
func (t *seqProbe) ReadOnly() bool { return true }

func pcall(id, name, group string, extra ...string) ToolCall {
	in := fmt.Sprintf(`{"id":%q,"g":%q`, id, group)
	for _, e := range extra {
		in += "," + e
	}
	return toolCall(id, name, in+"}")
}

func toolMessages(msgs []Message) []Message {
	var out []Message
	for _, m := range msgs {
		if m.Role == RoleTool {
			out = append(out, m)
		}
	}
	return out
}

func toolEventOrder(events []router.StreamEvent) []string {
	var out []string
	for _, e := range events {
		switch e.Type {
		case "tool_use":
			out = append(out, "use:"+e.CallID)
		case "tool_result":
			out = append(out, "result:"+e.CallID)
		}
	}
	return out
}

func indexOf(log []string, entry string) int {
	for i, e := range log {
		if e == entry {
			return i
		}
	}
	return -1
}

// assertBefore fails unless every entry of first comes before every entry of
// second in log.
func assertBefore(t *testing.T, log []string, first, second []string) {
	t.Helper()
	for _, a := range first {
		for _, b := range second {
			ia, ib := indexOf(log, a), indexOf(log, b)
			if ia < 0 || ib < 0 || ia > ib {
				t.Errorf("%s, %s'den önce olmalıydı: %v", a, b, log)
			}
		}
	}
}

// H2.6 criterion 1: three Reads in one response run at the same time, and
// the results go back to the model in the order it asked for them.
func TestParallelReadsRunTogether(t *testing.T) {
	pr := newProbe(map[string]int{"g": 3})
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})

	calls := []ToolCall{pcall("c1", "Read", "g"), pcall("c2", "Read", "g"), pcall("c3", "Read", "g")}
	prov := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: calls},
		{StopReason: StopEndTurn, Content: "okudum"},
	}}
	l := newLoop(t, prov, reg)

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "oku"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ToolCalls != 3 {
		t.Fatalf("ToolCalls = %d, want 3", res.ToolCalls)
	}
	if got := pr.peakActive(); got != 3 {
		t.Errorf("aynı anda çalışan en çok %d çağrı, want 3", got)
	}

	msgs := toolMessages(prov.request(1).Messages)
	if len(msgs) != 3 {
		t.Fatalf("modele giden araç sonucu = %d, want 3", len(msgs))
	}
	for i, m := range msgs {
		id := calls[i].ID
		if m.ToolCallID != id || m.Content != "out:"+id || m.IsError {
			t.Errorf("sonuç %d = %+v, want %s'in sonucu, istenen sırada", i, m, id)
		}
	}

	want := []string{"use:c1", "use:c2", "use:c3", "result:c1", "result:c2", "result:c3"}
	if got := toolEventOrder(events); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("olay sırası = %v, want %v", got, want)
	}
}

// [P, P, S, P, P] is two batches with the sequential call between them as a
// barrier in both directions.
func TestBatchesSplitAtASequentialCall(t *testing.T) {
	pr := newProbe(map[string]int{"g1": 2, "g2": 2})
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	reg.Register(&seqProbe{name: "Edit", p: pr})

	calls := []ToolCall{
		pcall("a", "Read", "g1"), pcall("b", "Read", "g1"),
		pcall("s", "Edit", ""),
		pcall("c", "Read", "g2"), pcall("d", "Read", "g2"),
	}
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg)

	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	log := pr.events()
	assertBefore(t, log, []string{"end:a", "end:b"}, []string{"start:s"})
	assertBefore(t, log, []string{"end:s"}, []string{"start:c", "start:d"})
	if got := pr.peakActive(); got != 2 {
		t.Errorf("en çok %d eşzamanlı çağrı, want 2", got)
	}
	msgs := toolMessages(res.Messages)
	for i, m := range msgs {
		if m.ToolCallID != calls[i].ID {
			t.Errorf("sonuç %d = %s, want %s", i, m.ToolCallID, calls[i].ID)
		}
	}
	if len(msgs) != 5 || res.ToolCalls != 5 {
		t.Errorf("sonuç = %d, ToolCalls = %d, want 5", len(msgs), res.ToolCalls)
	}
}

// No more than maxParallelTools calls of a batch run at once; the rest start
// as slots free up.
func TestBatchConcurrencyIsCapped(t *testing.T) {
	const n = maxParallelTools + 2
	pr := newProbe(nil)
	pr.started = make(chan string, n)
	pr.release = make(chan struct{})
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})

	var calls []ToolCall
	for i := 0; i < n; i++ {
		calls = append(calls, pcall(fmt.Sprintf("c%d", i), "Read", "", `"hold":true`))
	}
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg)

	type out struct {
		res RunResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
		done <- out{res, err}
	}()

	// All held calls: the first maxParallelTools start, the rest cannot
	// until one of them finishes - and none can before release.
	for i := 0; i < maxParallelTools; i++ {
		<-pr.started
	}
	if got := pr.activeNow(); got != maxParallelTools {
		t.Fatalf("bırakılmadan önce %d çağrı çalışıyor, want %d", got, maxParallelTools)
	}
	close(pr.release)
	r := <-done
	if r.err != nil {
		t.Fatalf("Run: %v", r.err)
	}
	if got := pr.peakActive(); got != maxParallelTools {
		t.Errorf("en çok %d eşzamanlı çağrı, want %d", got, maxParallelTools)
	}
	if r.res.ToolCalls != n || len(toolMessages(r.res.Messages)) != n {
		t.Errorf("ToolCalls = %d, sonuç = %d, want %d", r.res.ToolCalls, len(toolMessages(r.res.Messages)), n)
	}
}

// Read-only is not parallel-safe: an unmarked tool keeps the sequential
// shape, each call finished before the next one is announced. The real
// TodoWrite is read-only and unmarked.
func TestReadOnlyButUnmarkedToolRunsAlone(t *testing.T) {
	if !tools.IsReadOnly(tools.NewTodoWrite()) || tools.IsParallelSafe(tools.NewTodoWrite()) {
		t.Fatal("TodoWrite read-only olup paralel-güvenli olmamalı")
	}
	pr := newProbe(nil)
	reg := tools.NewRegistry()
	reg.Register(&seqProbe{name: "TodoWrite", p: pr})
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
		pcall("1", "TodoWrite", ""), pcall("2", "TodoWrite", ""),
	}}}}
	l := newLoop(t, prov, reg)

	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := "use:1 result:1 use:2 result:2"
	if got := strings.Join(toolEventOrder(events), " "); got != want {
		t.Errorf("olay sırası = %q, want %q", got, want)
	}
	if pr.peakActive() != 1 {
		t.Errorf("en çok %d eşzamanlı çağrı, want 1", pr.peakActive())
	}
}

// A call the gate will ask about splits the batch and is asked alone: the
// Reads before it have finished, those after it have not started, the pause
// is persisted with the rest of the turn, and no two approvals are ever open
// at once.
func TestCallThatAsksSplitsTheBatchAndIsAskedAlone(t *testing.T) {
	store := newPendingStore(t)
	pr := newProbe(map[string]int{"g1": 2, "g2": 2})
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	// Marked parallel-safe on purpose: the gate's answer, not the mark,
	// has to keep it out of a batch.
	reg.Register(&parallelProbe{name: "Write", p: pr})

	var asking, asks atomic.Int32
	saved := make(chan pending.Session, 1)
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		if asking.Add(1) != 1 {
			t.Error("aynı anda iki onay isteği açık")
		}
		defer asking.Add(-1)
		asks.Add(1)
		if a := pr.activeNow(); a != 0 {
			t.Errorf("onay sorulurken %d araç çalışıyor", a)
		}
		if sess, err := store.Load("s1"); err == nil {
			saved <- sess
		}
		return approval.DecisionOnce, nil
	}))

	calls := []ToolCall{
		pcall("a", "Read", "g1"), pcall("b", "Read", "g1"),
		toolCall("w", "Write", `{"id":"w","path":"x.txt","content":"x"}`),
		pcall("c", "Read", "g2"), pcall("d", "Read", "g2"),
	}
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg, WithGate(gate), WithPending(store))

	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if asks.Load() != 1 {
		t.Fatalf("onay %d kez soruldu, want 1", asks.Load())
	}
	log := pr.events()
	assertBefore(t, log, []string{"end:a", "end:b"}, []string{"start:w"})
	assertBefore(t, log, []string{"end:w"}, []string{"start:c", "start:d"})

	select {
	case sess := <-saved:
		if sess.PendingCall.ID != "w" {
			t.Errorf("PendingCall = %+v, want w", sess.PendingCall)
		}
		if len(sess.RemainingCalls) != 2 || sess.RemainingCalls[0].ID != "c" || sess.RemainingCalls[1].ID != "d" {
			t.Errorf("RemainingCalls = %+v, want c, d", sess.RemainingCalls)
		}
		prior, err := UnmarshalMessages(sess.Messages)
		if err != nil {
			t.Fatal(err)
		}
		got := toolMessages(prior)
		if len(got) != 2 || got[0].ToolCallID != "a" || got[1].ToolCallID != "b" {
			t.Errorf("duraklatılan konuşmadaki sonuçlar = %+v, want a, b", got)
		}
	default:
		t.Fatal("duraklatma diske yazılmadı")
	}
	if len(toolMessages(res.Messages)) != 5 {
		t.Errorf("sonuç sayısı = %d, want 5", len(toolMessages(res.Messages)))
	}
}

// A denied call in the middle refuses only itself; the batch after it runs.
func TestDeniedCallBetweenBatches(t *testing.T) {
	pr := newProbe(map[string]int{"g1": 2, "g2": 2})
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	reg.Register(&parallelProbe{name: "Write", p: pr})
	gate := approval.NewGate(approval.DenyAll)

	calls := []ToolCall{
		pcall("a", "Read", "g1"), pcall("b", "Read", "g1"),
		toolCall("w", "Write", `{"id":"w","path":"x.txt","content":"x"}`),
		pcall("c", "Read", "g2"), pcall("d", "Read", "g2"),
	}
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg, WithGate(gate))

	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if indexOf(pr.events(), "start:w") >= 0 {
		t.Fatal("reddedilen çağrı çalıştı")
	}
	msgs := toolMessages(res.Messages)
	if len(msgs) != 5 {
		t.Fatalf("sonuç sayısı = %d, want 5", len(msgs))
	}
	if !msgs[2].IsError || !strings.Contains(msgs[2].Content, tools.ClassDenied) {
		t.Errorf("reddedilen çağrının sonucu = %+v", msgs[2])
	}
	for _, i := range []int{0, 1, 3, 4} {
		if msgs[i].IsError {
			t.Errorf("sonuç %d hata: %+v", i, msgs[i])
		}
	}
}

// A blocklisted call never asks (WouldAsk is false for it) and still must
// not join a batch: it is refused alone, without reaching the tool.
func TestBlocklistedCallNeverJoinsABatch(t *testing.T) {
	pr := newProbe(nil)
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	reg.Register(&parallelProbe{name: "Bash", p: pr})
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Error("kara listedeki çağrı soruldu")
		return approval.DecisionDeny, nil
	}))
	calls := []ToolCall{
		pcall("a", "Read", ""),
		toolCall("x", "Bash", `{"id":"x","command":"rm -rf /"}`),
		pcall("b", "Read", ""),
	}
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg, WithGate(gate))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if indexOf(pr.events(), "start:x") >= 0 {
		t.Fatal("kara listedeki komut araca ulaştı")
	}
	if got := strings.Join(toolEventOrder(events), " "); got != "use:a result:a use:x result:x use:b result:b" {
		t.Errorf("olay sırası = %q", got)
	}
	if msgs := toolMessages(res.Messages); len(msgs) != 3 || !strings.Contains(msgs[1].Content, tools.ClassBlocked) {
		t.Errorf("sonuçlar = %+v", msgs)
	}
}

// After a pause, the rest of the turn goes through the same scheduling: two
// parallel-safe calls left behind the parked one run together.
func TestResumeRunsTheRestOfTheTurnInBatches(t *testing.T) {
	pr := newProbe(map[string]int{"g": 2})
	reg := tools.NewRegistry()
	writeTool := &echoTool{name: "Write"}
	reg.Register(writeTool)
	reg.Register(&parallelProbe{name: "Read", p: pr})
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Error("sürdürülen turda soru soruldu")
		return approval.DecisionDeny, nil
	}))
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "devam"}}}
	l := newLoop(t, prov, reg, WithGate(gate))

	call := toolCall("w", "Write", `{"path":"a.txt","content":"x"}`)
	rest := []ToolCall{pcall("c", "Read", "g"), pcall("d", "Read", "g")}
	var events []router.StreamEvent
	res, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: []Message{
			{Role: RoleUser, Content: "x"},
			{Role: RoleAssistant, ToolCalls: append([]ToolCall{call}, rest...)},
		}},
		Call: call, Decision: approval.DecisionOnce,
		Request:   approval.Classify(tools.Call{ID: "w", Name: "Write", Input: call.Input}),
		Remaining: rest,
	}, collect(&events))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if writeTool.count() != 1 || pr.peakActive() != 2 {
		t.Errorf("Write %d kez, en çok %d eşzamanlı Read; want 1 ve 2", writeTool.count(), pr.peakActive())
	}
	if res.ToolCalls != 3 {
		t.Errorf("ToolCalls = %d, want 3", res.ToolCalls)
	}
	want := "use:w result:w use:c use:d result:c result:d"
	if got := strings.Join(toolEventOrder(events), " "); got != want {
		t.Errorf("olay sırası = %q, want %q", got, want)
	}
	msgs := toolMessages(res.Messages)
	if len(msgs) != 3 || msgs[0].ToolCallID != "w" || msgs[1].ToolCallID != "c" || msgs[2].ToolCallID != "d" {
		t.Errorf("sonuçlar = %+v", msgs)
	}
}

// Every call of a batch leaves exactly one tool_use, one tool_result, one
// receipt and one history line, under its own call id, with the gate's
// decision recorded.
func TestBatchLeavesOneEventReceiptAndHistoryLinePerCall(t *testing.T) {
	dir := t.TempDir()
	w := receipt.NewWriter(dir)
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()

	pr := newProbe(map[string]int{"g": 3})
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	gate := approval.NewGate(approval.DenyAll)
	calls := []ToolCall{pcall("c1", "Read", "g"), pcall("c2", "Read", "g"), pcall("c3", "Read", "g")}
	prov := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: calls},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	l := newLoop(t, prov, reg, WithGate(gate), WithReceipts(w), WithHistory(hist))

	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "oku"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	uses, results := map[string]int{}, map[string]int{}
	for _, e := range events {
		switch e.Type {
		case "tool_use":
			uses[e.CallID]++
		case "tool_result":
			results[e.CallID]++
			if e.Output != "out:"+e.CallID {
				t.Errorf("%s sonucu = %q", e.CallID, e.Output)
			}
		}
	}
	for _, c := range calls {
		if uses[c.ID] != 1 || results[c.ID] != 1 {
			t.Errorf("%s: tool_use %d, tool_result %d; want 1/1", c.ID, uses[c.ID], results[c.ID])
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("makbuz dosyası: %v %v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var toolLines int
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var rec receipt.Receipt
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Result != receipt.ResultToolCall {
			continue
		}
		toolLines++
		if rec.ToolName != "Read" || rec.ToolDecision != string(approval.DecisionAuto) || rec.SessionID != "s1" {
			t.Errorf("makbuz = %+v", rec)
		}
	}
	if toolLines != 3 {
		t.Errorf("araç makbuzu = %d, want 3", toolLines)
	}

	msgs, err := hist.Session(context.Background(), "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	var toolRows []string
	for _, m := range msgs {
		if m.Role == history.RoleTool {
			toolRows = append(toolRows, m.Content)
		}
	}
	if strings.Join(toolRows, ",") != "out:c1,out:c2,out:c3" {
		t.Errorf("geçmişteki araç satırları = %v, want istenen sırada üç satır", toolRows)
	}
}

// Canceling during a batch: the running calls see the context and return,
// their results are kept, and Run reports the cancellation.
func TestCancelDuringABatch(t *testing.T) {
	pr := newProbe(nil)
	pr.started = make(chan string, 3)
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	after := &echoTool{name: "Edit"}
	reg.Register(after)
	calls := []ToolCall{
		pcall("c1", "Read", "", `"until_cancel":true`),
		pcall("c2", "Read", "", `"until_cancel":true`),
		pcall("c3", "Read", "", `"until_cancel":true`),
	}
	// The call after the batch is where the cancellation is noticed, as
	// between two sequential calls. (After a turn's last call the loop goes
	// on to the provider, which sees the dead context - unchanged by H2.6.)
	turn := append(append([]ToolCall(nil), calls...), toolCall("e", "Edit", `{}`))
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: turn}}}
	l := newLoop(t, prov, reg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for i := 0; i < 3; i++ {
			<-pr.started
		}
		cancel()
	}()
	res, err := l.Run(ctx, RunRequest{Prompt: "x"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if after.count() != 0 {
		t.Error("iptalden sonra kümenin ardındaki çağrı çalıştı")
	}
	msgs := toolMessages(res.Messages)
	if len(msgs) != 3 || res.ToolCalls != 3 {
		t.Fatalf("sonuç = %d, ToolCalls = %d, want 3", len(msgs), res.ToolCalls)
	}
	for i, m := range msgs {
		if m.ToolCallID != calls[i].ID || !strings.Contains(m.Content, "iptal edildi") {
			t.Errorf("sonuç %d = %+v", i, m)
		}
	}
}

// A call that had not started when the context ended does not start, and
// leaves no event and no message - like a call after the cancel point on the
// sequential path.
func TestCancelDuringABatchStartsNothingMore(t *testing.T) {
	const n = maxParallelTools + 2
	pr := newProbe(nil)
	pr.started = make(chan string, n)
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	var calls []ToolCall
	for i := 0; i < n; i++ {
		calls = append(calls, pcall(fmt.Sprintf("c%d", i), "Read", "", `"until_cancel":true`))
	}
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for i := 0; i < maxParallelTools; i++ {
			<-pr.started
		}
		cancel()
	}()
	var mu sync.Mutex
	var events []router.StreamEvent
	res, err := l.Run(ctx, RunRequest{Prompt: "x"}, func(e router.StreamEvent) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if got := len(toolMessages(res.Messages)); got != maxParallelTools || res.ToolCalls != maxParallelTools {
		t.Errorf("sonuç = %d, ToolCalls = %d, want %d", got, res.ToolCalls, maxParallelTools)
	}
	for _, e := range events {
		if e.CallID == calls[n-1].ID || e.CallID == calls[n-2].ID {
			t.Errorf("başlamayan çağrının olayı var: %+v", e)
		}
	}
}

// A panicking tool inside a batch becomes an error result for that call; the
// process, the other calls and the turn carry on.
func TestPanicInABatchBecomesAnErrorResult(t *testing.T) {
	pr := newProbe(nil)
	reg := tools.NewRegistry()
	reg.Register(&parallelProbe{name: "Read", p: pr})
	calls := []ToolCall{pcall("boom", "Read", "", `"panic":true`), pcall("ok", "Read", "")}
	prov := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: calls},
		{StopReason: StopEndTurn, Content: "devam"},
	}}
	l := newLoop(t, prov, reg)

	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Turns != 2 {
		t.Errorf("Turns = %d, want 2", res.Turns)
	}
	msgs := toolMessages(res.Messages)
	if len(msgs) != 2 {
		t.Fatalf("sonuç = %d", len(msgs))
	}
	if !msgs[0].IsError || !strings.Contains(msgs[0].Content, "beklenmedik") || msgs[0].ToolCallID != "boom" {
		t.Errorf("paniğin sonucu = %+v", msgs[0])
	}
	if msgs[1].IsError || msgs[1].Content != "out:ok" {
		t.Errorf("diğer çağrı = %+v", msgs[1])
	}
}

// Real tools: three Reads of one file at once keep the H2.5a read record
// consistent, so the Edit that follows is accepted. Run under -race.
func TestParallelRealReadsKeepTheReadRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("satır bir\nsatır iki\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigureFiles(tools.FileScope{Manager: tools.NewFileStateManager(), Session: "s1"})
	reg := tools.NewCoreRegistry(wd)

	read := `{"path":"a.txt"}`
	prov := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("r1", "Read", read), toolCall("r2", "Read", read), toolCall("r3", "Read", `{"path":"a.txt","offset":2}`),
			toolCall("e", "Edit", `{"path":"a.txt","old_string":"satır iki","new_string":"satır 2"}`),
		}},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	l := newLoop(t, prov, reg)

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := strings.Join(toolEventOrder(events), " "); got != "use:r1 use:r2 use:r3 result:r1 result:r2 result:r3 use:e result:e" {
		t.Errorf("olay sırası = %q - üç Read tek kümede çalışmalı", got)
	}
	msgs := toolMessages(res.Messages)
	if len(msgs) != 4 {
		t.Fatalf("sonuç = %d", len(msgs))
	}
	for _, m := range msgs[:3] {
		if m.IsError || !strings.Contains(m.Content, "satır") {
			t.Errorf("Read sonucu = %+v", m)
		}
	}
	if msgs[3].IsError {
		t.Errorf("Edit reddedildi: %s", msgs[3].Content)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(data) != "satır bir\nsatır 2\n" {
		t.Errorf("dosya = %q", data)
	}
}

// The repeat warning survives the loop's own processing (masking, the
// tool_result event, the message to the model) and changes nothing else.
// Three identical calls in one batch: exactly one of them - whichever
// finished last - carries it.
func TestRepeatWarningThroughTheLoop(t *testing.T) {
	const warning = "[uyarı: bu çağrıyı aynı argümanlarla 3. kez yaptın ve sonuç aynı; tekrar etmek yerine farklı bir yol dene]"
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Glob", result: tools.Ok("a.go\nb.go")})
	same := toolCall("", "Glob", `{"pattern":"*.go"}`)
	turn := func(id string) ProviderResult {
		c := same
		c.ID = id
		return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{c}}
	}
	prov := &scriptedProvider{turns: []ProviderResult{turn("1"), turn("2"), turn("3"), {StopReason: StopEndTurn, Content: "tamam"}}}
	l := newLoop(t, prov, reg)
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	msgs := toolMessages(res.Messages)
	if len(msgs) != 3 || strings.Contains(msgs[1].Content, "[uyarı:") || msgs[2].Content != "a.go\nb.go\n\n"+warning || msgs[2].IsError {
		t.Fatalf("sonuçlar = %+v", msgs)
	}
	var last router.StreamEvent
	for _, e := range events {
		if e.Type == "tool_result" {
			last = e
		}
	}
	if !strings.HasSuffix(last.Output, warning) {
		t.Errorf("tool_result olayında uyarı yok: %q", last.Output)
	}

	pr := newProbe(map[string]int{"g": 3})
	preg := tools.NewRegistry()
	preg.Register(&parallelProbe{name: "Read", p: pr})
	in := `{"id":"x","g":"g"}`
	pprov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
		toolCall("1", "Read", in), toolCall("2", "Read", in), toolCall("3", "Read", in),
	}}}}
	pres, err := newLoop(t, pprov, preg).Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var warned int
	for _, m := range toolMessages(pres.Messages) {
		if strings.HasSuffix(m.Content, warning) {
			warned++
		}
	}
	if warned != 1 {
		t.Errorf("kümede %d sonuç uyarı taşıyor, want 1", warned)
	}
}

// A call that was batchable when the batch was judged may no longer be by the
// time its turn to start comes: the user can switch the approval mode while
// the first calls run, and a batch longer than maxParallelTools starts its
// later calls late. Such a call must not be evaluated inside the batch (an
// ask there would wait for a human without the pause being saved). The batch
// ends in front of it and the call is asked alone, parked like any other.
func TestModeChangeDuringABatchEndsItBeforeTheCallThatNowAsks(t *testing.T) {
	store := newPendingStore(t)
	pr := newProbe(nil)
	pr.started = make(chan string, maxParallelTools+1)
	pr.release = make(chan struct{})
	reg := tools.NewRegistry()
	// "Write" is what the gate asks about outside full_auto; marked
	// parallel-safe here so that only the gate's answer keeps it out.
	reg.Register(&parallelProbe{name: "Write", p: pr})

	var asks atomic.Int32
	saved := make(chan pending.Session, 1)
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asks.Add(1)
		if a := pr.activeNow(); a != 0 {
			t.Errorf("onay sorulurken %d araç çalışıyor", a)
		}
		if sess, err := store.Load("s1"); err == nil {
			saved <- sess
		}
		return approval.DecisionOnce, nil
	}), approval.WithApprovalMode(agents.ApprovalModeFullAuto))

	// maxParallelTools held calls fill the batch's slots; the last call can
	// only start after one of them has finished.
	var calls []ToolCall
	for i := 0; i < maxParallelTools; i++ {
		id := fmt.Sprintf("c%d", i)
		calls = append(calls, toolCall(id, "Write", fmt.Sprintf(`{"id":%q,"path":"f%d.txt","content":"x","hold":true}`, id, i)))
	}
	calls = append(calls, toolCall("son", "Write", `{"id":"son","path":"son.txt","content":"x"}`))
	prov := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
	l := newLoop(t, prov, reg, WithGate(gate), WithPending(store))

	type out struct {
		res RunResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
		done <- out{res, err}
	}()
	for i := 0; i < maxParallelTools; i++ {
		<-pr.started
	}
	// The batch is running and "son" has not started. The user leaves
	// full_auto; from here on "son" has to be asked.
	if err := gate.SetMode(agents.ApprovalModeAsk); err != nil {
		t.Fatal(err)
	}
	close(pr.release)
	r := <-done
	if r.err != nil {
		t.Fatalf("Run: %v", r.err)
	}
	if asks.Load() != 1 {
		t.Fatalf("onay %d kez soruldu, want 1", asks.Load())
	}
	select {
	case sess := <-saved:
		if sess.PendingCall.ID != "son" {
			t.Errorf("PendingCall = %+v, want son", sess.PendingCall)
		}
		prior, err := UnmarshalMessages(sess.Messages)
		if err != nil {
			t.Fatal(err)
		}
		if got := toolMessages(prior); len(got) != maxParallelTools {
			t.Errorf("duraklatılan konuşmada %d sonuç var, want %d", len(got), maxParallelTools)
		}
	default:
		t.Fatal("duraklatma diske yazılmadı: çağrı küme içinde soruldu")
	}
	got := toolMessages(r.res.Messages)
	if r.res.ToolCalls != len(calls) || len(got) != len(calls) {
		t.Fatalf("ToolCalls = %d, sonuç = %d, want %d", r.res.ToolCalls, len(got), len(calls))
	}
	for i, m := range got {
		if m.ToolCallID != calls[i].ID {
			t.Errorf("sonuç %d = %s, want %s", i, m.ToolCallID, calls[i].ID)
		}
	}
}
