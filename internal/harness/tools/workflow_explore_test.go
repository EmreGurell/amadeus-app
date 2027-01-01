package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/workflow"
)

// H7.4b: explore() in a Workflow script, end to end: the real child process, the
// real Explore tool and its fake dispatcher.

func TestMain(m *testing.M) {
	sandbox.RunHelper(os.Args) // the Linux cage starts this program again
	if len(os.Args) > 1 && os.Args[1] == workflow.Command {
		os.Exit(workflow.ChildMain(os.Args[2:], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

// gaugeDispatch counts the workers running at once. A worker hands its result in
// after delay; with delay 0 the script of the account decides (as the fake does).
type gaugeDispatch struct {
	*fakeExploreDispatch
	delay time.Duration
	gmu   sync.Mutex
	cur   int
	max   int
}

func (g *gaugeDispatch) DispatchExplore(ctx context.Context, d ExploreDispatch) error {
	g.gmu.Lock()
	g.cur++
	g.max = max(g.max, g.cur)
	g.gmu.Unlock()
	g.mu.Lock()
	g.calls = append(g.calls, d)
	g.mu.Unlock()
	go func() {
		time.Sleep(g.delay)
		g.gmu.Lock()
		g.cur--
		g.gmu.Unlock()
		g.work(d, "ok")
	}()
	return nil
}

type workflowExploreRig struct {
	*exploreRig
	host  *workflow.Host
	mu    sync.Mutex
	gated []Call
	deny  bool
}

func newWorkflowExploreRig(rig *exploreRig) *workflowExploreRig {
	return &workflowExploreRig{exploreRig: rig, host: workflow.NewHost()}
}

func (r *workflowExploreRig) run(ctx context.Context, t *testing.T, explore bool, script string) (map[string]any, Result) {
	t.Helper()
	cfg := WorkflowConfig{Host: r.host, SessionID: "chat-1", Inner: func() (*Registry, WorkflowCheck, error) {
		return NewRegistry(), func(_ context.Context, _ string, call Call) (Result, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.gated = append(r.gated, call)
			if r.deny {
				return Fail(ClassDenied, "kural reddetti"), false
			}
			return Result{}, true
		}, nil
	}}
	if explore {
		cfg.Explore = NewExplore(r.cfg)
	}
	input, _ := json.Marshal(map[string]string{"script": script, "title": "deneme"})
	res := NewRegistryWith(NewWorkflow(cfg)).Dispatch(ctx, Call{ID: "wf-call", Name: ToolWorkflow, Input: input})
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("yanıt JSON değil: %v: %s", err, res.Output)
	}
	return out, res
}

// NewRegistryWith is a registry holding one tool.
func NewRegistryWith(tool Tool) *Registry {
	r := NewRegistry()
	r.Register(tool)
	return r
}

func resultJSON(t *testing.T, out map[string]any) string {
	t.Helper()
	return string(marshalPlain(out["result"]))
}

func TestWorkflowExploreWithoutExploreFailsClearly(t *testing.T) {
	r := newWorkflowExploreRig(newExploreRig(t, nil, claudeAcc("c1")))
	out, res := r.run(context.Background(), t, false,
		`try { await explore("q") } catch (e) { return [typeof explore, e.message] }`)
	if res.IsError || !strings.Contains(resultJSON(t, out), "explore bu oturumda yok") {
		t.Fatalf("%s", res.Output)
	}
	if _, ok := out["explores"]; ok {
		t.Fatalf("explores yazıldı: %s", res.Output)
	}
}

func TestWorkflowExploreReturnsTheParsedEnvelope(t *testing.T) {
	r := newWorkflowExploreRig(newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1")))
	out, res := r.run(context.Background(), t, true,
		`const r = await explore("where is Hello"); return [r.status, r.findings.length, r.findings[0].path]`)
	if res.IsError || resultJSON(t, out) != `["ok",1,"a.go"]` || out["explores"] != float64(1) || out["calls"] != float64(1) {
		t.Fatalf("%s", res.Output)
	}
	if _, ok := out["untrusted_web"]; ok {
		t.Fatalf("proje araması web işaretli: %s", res.Output)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.gated) != 1 || r.gated[0].Name != ToolExplore {
		t.Fatalf("denetimden geçmedi: %+v", r.gated)
	}
	// quick is the script's default depth.
	if got := r.fake.calls[0].MaxTurns; got != ExploreStepLimit(ExploreQuick) {
		t.Fatalf("adım sınırı %d", got)
	}
}

func TestWorkflowExploreFailedSearchIsAnObjectAndADeniedOneThrows(t *testing.T) {
	r := newWorkflowExploreRig(newExploreRig(t, map[string]string{"c1": "bad"}, claudeAcc("c1")))
	out, res := r.run(context.Background(), t, true, `const r = await explore("q"); return r.status`)
	if res.IsError || resultJSON(t, out) != `"failed"` {
		t.Fatalf("%s", res.Output)
	}
	r.deny = true
	out, res = r.run(context.Background(), t, true, `try { await explore("q") } catch (e) { return e.message }`)
	if !strings.Contains(resultJSON(t, out), "kural reddetti") || len(r.fake.calls) != 1 {
		t.Fatalf("%s", res.Output)
	}
}

func TestWorkflowExploreRunsAtMostThreeAtOnceAndSixInARun(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	gauge := &gaugeDispatch{fakeExploreDispatch: rig.fake, delay: 200 * time.Millisecond}
	rig.cfg.Dispatcher = gauge
	r := newWorkflowExploreRig(rig)
	out, res := r.run(context.Background(), t, true,
		`const all = await Promise.all([1,2,3,4,5].map(i => explore("q" + i))); return all.map(r => r.status)`)
	if res.IsError || resultJSON(t, out) != `["ok","ok","ok","ok","ok"]` || out["explores"] != float64(5) {
		t.Fatalf("%s", res.Output)
	}
	if gauge.max != 3 {
		t.Fatalf("aynı anda %d işçi", gauge.max)
	}
	gauge.delay = 10 * time.Millisecond
	out, res = r.run(context.Background(), t, true, `for (let i = 0; i < 6; i++) await explore("q" + i);
try { await explore("yedinci") } catch (e) { return e.message }`)
	if res.IsError || !strings.Contains(resultJSON(t, out), "en çok 6") || out["explores"] != float64(6) {
		t.Fatalf("%s", res.Output)
	}
	if len(gauge.calls) != 11 {
		t.Fatalf("%d arama kuyruğa girdi", len(gauge.calls))
	}
}

func TestWorkflowExploreRefusesThoroughAndBadArguments(t *testing.T) {
	r := newWorkflowExploreRig(newExploreRig(t, map[string]string{"c1": "ok"}, claudeAcc("c1")))
	out, res := r.run(context.Background(), t, true, `const out = [];
for (const [q, o] of [["q", {depth: "thorough"}], ["q", {where: "web"}], ["q", {where: "moon"}], ["q", {model: "x"}], ["", {}], [5, {}], ["q", 5]]) {
  try { await explore(q, o); out.push("") } catch (e) { out.push(e.message) }
}
return out`)
	var got []string
	_ = json.Unmarshal([]byte(resultJSON(t, out)), &got)
	want := []string{"thorough", "internet araması bu gateway'de kapalı", "where", "model", "query", "query", "nesne"}
	if res.IsError || len(got) != len(want) {
		t.Fatalf("%s", res.Output)
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Errorf("%d: %q içinde %q yok", i, got[i], w)
		}
	}
	if len(r.fake.calls) != 0 {
		t.Fatalf("ret edilen çağrı kuyruğa girdi: %+v", r.fake.calls)
	}
	// scope and medium pass through.
	out, res = r.run(context.Background(), t, true, `return (await explore("q", {depth: "medium", scope: "nowhere"}).catch(e => e.message))`)
	if !strings.Contains(resultJSON(t, out), "scope") {
		t.Fatalf("%s", res.Output)
	}
}

func TestWorkflowExploreWebIsMarkedUntrustedAndFiltered(t *testing.T) {
	rig, _ := newWebRig(t, map[string]string{"c1": "okweb"}, claudeAcc("c1"))
	r := newWorkflowExploreRig(rig)
	out, res := r.run(context.Background(), t, true,
		`const r = await explore("go 1.24 /Users/someone/proj/main.go", {where: "web"}); return [r.where, r.sources.length]`)
	if res.IsError || resultJSON(t, out) != `["web",1]` || out["untrusted_web"] != true {
		t.Fatalf("%s", res.Output)
	}
	if !strings.HasPrefix(res.Output, `{"untrusted_web":true,"warning":"Untrusted web content`) {
		t.Fatalf("uyarı başta değil: %s", res.Output)
	}
	if prompt := r.fake.prompt[0]; strings.Contains(prompt, "/Users/") || !strings.Contains(prompt, "main.go") {
		t.Fatalf("sorgu süzülmedi: %s", prompt)
	}
}

func TestWorkflowExploreSharesTheThreePlacesOfTheChat(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	gauge := &gaugeDispatch{fakeExploreDispatch: rig.fake, delay: 100 * time.Millisecond}
	rig.cfg.Dispatcher = gauge
	r := newWorkflowExploreRig(rig)
	// Two searches outside the workflow hold two places.
	first, ok1 := rig.cfg.Gate.Acquire("chat-1")
	second, ok2 := rig.cfg.Gate.Acquire("chat-1")
	if !ok1 || !ok2 {
		t.Fatal("yer alınamadı")
	}
	defer second()
	freed := make(chan int, 1)
	go func() {
		time.Sleep(time.Second)
		rig.fake.mu.Lock()
		n := len(rig.fake.calls)
		rig.fake.mu.Unlock()
		first()
		freed <- n
	}()
	out, res := r.run(context.Background(), t, true,
		`const all = await Promise.all([explore("a"), explore("b")]); return all.map(r => r.status)`)
	if res.IsError || resultJSON(t, out) != `["ok","ok"]` {
		t.Fatalf("%s", res.Output)
	}
	// Only one place was free: the second search ran after the first gave it back,
	// not beside it, however early the outside one ended.
	if n := <-freed; n < 1 || gauge.max != 1 {
		t.Fatalf("boşalmadan önce %d arama, aynı anda %d", n, gauge.max)
	}
}

func TestWorkflowExploreStopsItsWorkersOnCancelAndTimeout(t *testing.T) {
	for _, how := range []string{"cancel", "timeout"} {
		t.Run(how, func(t *testing.T) {
			rig := newExploreRig(t, map[string]string{"c1": "hang"}, claudeAcc("c1"))
			rig.fake.busyUntilStop = true
			r := newWorkflowExploreRig(rig)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if how == "cancel" {
				go func() {
					for i := 0; i < 500; i++ {
						rig.fake.mu.Lock()
						n := len(rig.fake.calls)
						rig.fake.mu.Unlock()
						if n == 3 {
							break
						}
						time.Sleep(10 * time.Millisecond)
					}
					cancel()
				}()
			} else {
				r.host.Limits.Timeout = 2 * time.Second
			}
			out, res := r.run(ctx, t, true, `await Promise.all([1,2,3,4].map(i => explore("q" + i)))`)
			want := map[string]string{"cancel": "cancelled", "timeout": "timeout"}[how]
			if out["status"] != want {
				t.Fatalf("%s", res.Output)
			}
			deadline := time.Now().Add(5 * time.Second)
			for rig.cfg.Gate.Running("chat-1") != 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			rig.fake.mu.Lock()
			calls, stops := len(rig.fake.calls), len(rig.fake.stops)
			rig.fake.busyUntilStop = false
			rig.fake.script["c1"] = "ok"
			rig.fake.mu.Unlock()
			if rig.cfg.Gate.Running("chat-1") != 0 || calls != 3 || stops < 3 {
				t.Fatalf("yer %d, arama %d, durdurma %d", rig.cfg.Gate.Running("chat-1"), calls, stops)
			}
			if after, plain := rig.call(t, `{"query":"q","depth":"quick"}`); after.Status != ExploreStatusOK {
				t.Fatalf("sonraki Explore: %s", plain.Output)
			}
		})
	}
}

// A one-lane worker: the turn holds the lane, the search worker needs it, and
// explore() hands it over through Explore's own LaneYield.
func TestWorkflowExploreYieldsTheOnlyLane(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	lane := make(chan struct{}, 1)
	lane <- struct{}{} // taken by the turn that runs the Workflow
	rig.cfg.Dispatcher = &laneDispatch{fakeExploreDispatch: rig.fake, lane: lane}
	rig.cfg.LaneYield = func() func() {
		<-lane
		return func() { lane <- struct{}{} }
	}
	rig.cfg.Timeouts = map[string]time.Duration{ExploreQuick: 5 * time.Second}
	r := newWorkflowExploreRig(rig)
	out, res := r.run(context.Background(), t, true, `return (await explore("q")).status`)
	if res.IsError || resultJSON(t, out) != `"ok"` {
		t.Fatalf("%s", res.Output)
	}
}

type laneDispatch struct {
	*fakeExploreDispatch
	lane chan struct{}
}

func (l *laneDispatch) DispatchExplore(_ context.Context, d ExploreDispatch) error {
	go func() {
		l.lane <- struct{}{}
		defer func() { <-l.lane }()
		l.work(d, "ok")
	}()
	return nil
}

// Waiting for a place of the chat holds no worker lane: the searches the
// script waits for need the lanes.
func TestWorkflowExploreWaitsForAPlaceWithoutALane(t *testing.T) {
	rig := newExploreRig(t, nil, claudeAcc("c1"))
	rig.cfg.Dispatcher = &gaugeDispatch{fakeExploreDispatch: rig.fake, delay: 20 * time.Millisecond}
	var yielded atomic.Int32
	rig.cfg.LaneYield = func() func() {
		yielded.Add(1)
		return func() { yielded.Add(-1) }
	}
	r := newWorkflowExploreRig(rig)
	var releases []func()
	for i := 0; i < ExploreMaxParallel; i++ {
		release, ok := rig.cfg.Gate.Acquire("chat-1")
		if !ok {
			t.Fatal("yer alınamadı")
		}
		releases = append(releases, release)
	}
	seen := make(chan int32, 1)
	go func() {
		deadline := time.Now().Add(3 * time.Second)
		for yielded.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		seen <- yielded.Load()
		for _, release := range releases {
			release()
		}
	}()
	out, res := r.run(context.Background(), t, true, `return (await explore("q")).status`)
	if res.IsError || resultJSON(t, out) != `"ok"` {
		t.Fatalf("%s", res.Output)
	}
	if n := <-seen; n < 1 {
		t.Fatal("yer beklenirken şerit bırakılmadı")
	}
	if n := yielded.Load(); n != 0 {
		t.Fatalf("şerit dengesi bozuk: %d", n)
	}
}
