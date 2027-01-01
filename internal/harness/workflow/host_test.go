package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The test binary is its own child, as the gateway is.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == Command {
		os.Exit(ChildMain(os.Args[2:], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

func echo(_ context.Context, _ int, tool string, args json.RawMessage) (string, bool) {
	var in struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(args, &in)
	if in.Path == "bad" {
		return "not_found: bad yok", true
	}
	return tool + ":" + in.Path, false
}

type seen struct {
	mu   sync.Mutex
	pid  int
	dirs []string
}

func testHost() (*Host, *seen) {
	h := NewHost()
	s := &seen{}
	h.Started = func(pid int, dir string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.pid, s.dirs = pid, append(s.dirs, dir)
	}
	return h, s
}

// gone fails unless every run's directory is removed and the last child dead.
func (s *seen) gone(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pid == 0 {
		t.Fatal("alt süreç hiç başlamadı")
	}
	for _, dir := range s.dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("geçici dizin duruyor: %v", err)
		}
	}
	if err := syscall.Kill(s.pid, 0); err != syscall.ESRCH {
		t.Errorf("alt süreç duruyor: %v", err)
	}
}

func run(t *testing.T, h *Host, script string) Outcome {
	t.Helper()
	return h.Run(context.Background(), Spec{Script: script, Tools: []string{"Read", "Grep", "Glob"}, Call: echo})
}

func TestLanguage(t *testing.T) {
	h, s := testHost()
	for name, c := range map[string]struct{ script, result string }{
		"object":    {`const a = await tools.Read({path: "a"}); return {a, n: 2, m: new Map([[1, 2]]).get(1)}`, `{"a":"Read:a","n":2,"m":2}`},
		"array":     {`const x = await Promise.all(["a","b"].map(p => tools.Grep({path: p}))); return [...x]`, `["Grep:a","Grep:b"]`},
		"number":    {`return 41 + 1`, `42`},
		"undefined": {`await tools.Glob()`, ``},
		"catch":     {`try { await tools.Read({path: "bad"}) } catch (e) { return [e instanceof Error, e.message] }`, `[true,"not_found: bad yok"]`},
		"cycle":     {`const o = {}; o.o = o; return o`, `"[object Object]"`},
		"template":  {"return `v${1 + 1} ${null ?? 'x'}`", `"v2 x"`},
		"comment":   {`return 1 // son`, `1`},
	} {
		out := run(t, h, c.script)
		if out.Status != StatusOK || string(out.Result) != c.result {
			t.Errorf("%s: %s %s %v", name, out.Status, out.Result, out.Notes)
		}
	}
	out := run(t, h, `log("a", {b: 1}, 3); log("token=abcdef123456"); return 1`)
	if len(out.Logs) != 2 || out.Logs[0] != `a {"b":1} 3` || strings.Contains(out.Logs[1], "abcdef") {
		t.Errorf("logs %q", out.Logs)
	}
	s.gone(t)
}

func TestAtMostEightCallsAtOnce(t *testing.T) {
	h, s := testHost()
	var now, peak, total atomic.Int64
	out := h.Run(context.Background(), Spec{
		Script: `const x = await Promise.all(Array.from({length: 20}, (_, i) => tools.Read({path: "" + i}))); return x.length`,
		Tools:  []string{"Read"},
		Call: func(context.Context, int, string, json.RawMessage) (string, bool) {
			n := now.Add(1)
			for {
				old := peak.Load()
				if n <= old || peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
			now.Add(-1)
			total.Add(1)
			return "x", false
		},
	})
	if out.Status != StatusOK || string(out.Result) != "20" || out.Calls != 20 || total.Load() != 20 || peak.Load() != 8 {
		t.Fatalf("%+v peak %d", out, peak.Load())
	}
	s.gone(t)
}

func TestWhatAScriptCannotDo(t *testing.T) {
	h, s := testHost()
	for _, c := range []struct{ script, want string }{
		{`require("fs")`, "require is not defined"},
		{`await import("fs")`, "import ve require kullanılamaz"},
		{`setTimeout(() => 1, 1)`, "setTimeout is not defined"},
		{`console.log(1)`, "console is not defined"},
		{`await tools.Bash({command: "ls"})`, "tools.Bash yok"},
		{`await tools.Edit({})`, "tools.Edit yok"},
		{`await tools.Workflow({})`, "tools.Workflow yok"},
		{`await tools.Explore({})`, "tools.Explore yok"},
		{`await tools.CodeGraph({})`, "tools.CodeGraph yok"},
		{`await tools.Read("a")`, "argüman bir nesne olmalı"},
		{"const a = 1\nconst b = ;", "(satır 2, sütun 11)"},
		{`const b = ;`, "(satır 1, sütun 11)"},
		{"const a = 1\n\nthrow new Error(\"patladı\")", "patladı (satır 3, sütun"},
		{"const a = 1\nawait tools.Read({path: \"bad\"})", "not_found: bad yok (satır 2, sütun"},
		{`await new Promise(() => {})`, "çözülmeyecek"},
		{`const f = () => f(); f()`, ""},
	} {
		out := run(t, h, c.script)
		if out.Status != StatusError || !strings.Contains(strings.Join(out.Notes, "; "), c.want) {
			t.Errorf("%q: %s %v (beklenen %q)", c.script, out.Status, out.Notes, c.want)
		}
	}
	s.gone(t)
}

func TestLimits(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		h, s := testHost()
		h.Limits.Timeout = 500 * time.Millisecond
		out := run(t, h, `log("başladı"); for (;;) {}`)
		if out.Status != StatusTimeout || len(out.Logs) != 1 {
			t.Fatalf("%+v", out)
		}
		s.gone(t)
	})
	t.Run("calls", func(t *testing.T) {
		h, s := testHost()
		out := run(t, h, `for (let i = 0; i < 501; i++) await tools.Read({path: "a"}); return 1`)
		if out.Status != StatusLimit || out.Calls != 500 {
			t.Fatalf("%s %d %v", out.Status, out.Calls, out.Notes)
		}
		s.gone(t)
	})
	t.Run("memory", func(t *testing.T) {
		h, s := testHost()
		h.Limits.MemLimit = 64 << 20
		out := run(t, h, `const a = []; for (;;) a.push(new Array(100000).fill("x" + a.length))`)
		if out.Status != StatusLimit || !strings.Contains(strings.Join(out.Notes, ""), "bellek") {
			t.Fatalf("%+v", out)
		}
		s.gone(t)
	})
	t.Run("result cut", func(t *testing.T) {
		h, _ := testHost()
		out := h.Run(context.Background(), Spec{
			Script: `const t = await tools.Read({}); return t.length`, Tools: []string{"Read"},
			Call: func(context.Context, int, string, json.RawMessage) (string, bool) {
				return strings.Repeat("a b ", 600_000), false
			},
		})
		var n int
		_ = json.Unmarshal(out.Result, &n)
		if out.Status != StatusOK || n < 1<<20 || n > 1<<20+40 || !strings.Contains(strings.Join(out.Notes, ""), "kırpıldı") {
			t.Fatalf("%s %d %v", out.Status, n, out.Notes)
		}
	})
	t.Run("logs", func(t *testing.T) {
		h, _ := testHost()
		out := run(t, h, `for (let i = 0; i < 1000; i++) log("satır " + i); return 1`)
		if out.Status != StatusOK || len(out.Logs) != maxLogLines || !strings.Contains(strings.Join(out.Notes, ""), "günlük sınırı") {
			t.Fatalf("%s %d %v", out.Status, len(out.Logs), out.Notes)
		}
		out = run(t, h, `log("y".repeat(100000)); log("z"); return 1`)
		if size := len(strings.Join(out.Logs, "")); size > maxLogBytes || len(out.Notes) != 1 {
			t.Fatalf("%d %v", size, out.Notes)
		}
	})
}

func TestLifecycle(t *testing.T) {
	blocked := func(started chan<- struct{}) func(context.Context, int, string, json.RawMessage) (string, bool) {
		var once sync.Once
		return func(ctx context.Context, _ int, _ string, _ json.RawMessage) (string, bool) {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return "cancelled", true
		}
	}
	waiting := func(h *Host, ctx context.Context) (<-chan Outcome, <-chan struct{}) {
		started := make(chan struct{})
		done := make(chan Outcome, 1)
		go func() {
			done <- h.Run(ctx, Spec{Script: `await tools.Read({})`, Tools: []string{"Read"}, Call: blocked(started)})
		}()
		<-started
		return done, started
	}
	t.Run("turn cancelled", func(t *testing.T) {
		h, s := testHost()
		ctx, cancel := context.WithCancel(context.Background())
		done, _ := waiting(h, ctx)
		cancel()
		if out := <-done; out.Status != StatusCancelled {
			t.Fatalf("%+v", out)
		}
		s.gone(t)
	})
	t.Run("shutdown", func(t *testing.T) {
		h, s := testHost()
		done, _ := waiting(h, context.Background())
		h.Shutdown(5 * time.Second)
		if out := <-done; out.Status != StatusCancelled {
			t.Fatalf("%+v", out)
		}
		s.gone(t)
		if out := run(t, h, `return 1`); out.Status != StatusCancelled {
			t.Fatalf("kapandıktan sonra koştu: %+v", out)
		}
	})
	t.Run("child killed", func(t *testing.T) {
		h, s := testHost()
		done, _ := waiting(h, context.Background())
		s.mu.Lock()
		pid := s.pid
		s.mu.Unlock()
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if out := <-done; out.Status != StatusError || !strings.Contains(strings.Join(out.Notes, ""), "beklenmedik") {
			t.Fatalf("%+v", out)
		}
		s.gone(t)
	})
	t.Run("call panics", func(t *testing.T) {
		h, s := testHost()
		out := h.Run(context.Background(), Spec{Script: `await tools.Read({})`, Tools: []string{"Read"},
			Call: func(context.Context, int, string, json.RawMessage) (string, bool) { panic("boom") }})
		if out.Status != StatusError {
			t.Fatalf("%+v", out)
		}
		s.gone(t)
	})
	t.Run("run panics", func(t *testing.T) {
		h, s := testHost()
		record := h.Started
		h.Started = func(pid int, dir string) { record(pid, dir); panic("boom") }
		func() {
			defer func() { _ = recover() }()
			run(t, h, `return 1`)
		}()
		s.gone(t)
	})
}

// A child whose parent is gone exits by itself, even in an endless loop.
func TestChildLeavesWhenStdinCloses(t *testing.T) {
	cmd := exec.Command(os.Args[0], Command)
	cmd.Env = []string{}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	fmt.Fprintln(stdin, `{"t":"run","script":"log(1); for(;;){}","tools":[]}`)
	if _, err := stdout.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("alt süreç yetim kaldı")
	}
}

func TestOneRunPerChat(t *testing.T) {
	h := NewHost()
	release, ok := h.Acquire("a")
	if !ok {
		t.Fatal("ilk")
	}
	if _, ok := h.Acquire("a"); ok {
		t.Fatal("ikinci kabul edildi")
	}
	if other, ok := h.Acquire("b"); !ok {
		t.Fatal("başka sohbet")
	} else {
		other()
	}
	release()
	if _, ok := h.Acquire("a"); !ok {
		t.Fatal("bırakıldıktan sonra")
	}
}

// A call that ignores its cancel outlives the run; until it is gone no new run
// starts, so such calls cannot pile up in the gateway.
func TestNoNewRunWhileAnInnerCallIsLeftBehind(t *testing.T) {
	h, _ := testHost()
	h.LeftBehindAfter = 50 * time.Millisecond
	started := make(chan struct{})
	letGo := make(chan struct{})
	stubborn := func(context.Context, int, string, json.RawMessage) (string, bool) {
		close(started)
		<-letGo // does not look at its context
		return "late", false
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Outcome, 1)
	go func() {
		done <- h.Run(ctx, Spec{Script: `await tools.Read({})`, Tools: []string{"Read"}, Call: stubborn})
	}()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("koşu, iptali görmeyen çağrıyı sonsuza dek bekledi")
	}
	if _, ok := h.Acquire("another-session"); ok {
		t.Fatal("geride çağrı varken yeni koşuya izin verildi")
	}
	close(letGo)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if release, ok := h.Acquire("another-session"); ok {
			release()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("geride kalan çağrı bitince de yeni koşu açılmadı")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The run's own time stands still while a helper works; the wall does not.
func TestAgentTimeIsNotTheScripts(t *testing.T) {
	h, _ := testHost()
	h.Limits.Timeout = 400 * time.Millisecond
	slow := func(d time.Duration) func(context.Context, int, json.RawMessage) (string, bool) {
		return func(ctx context.Context, _ int, _ json.RawMessage) (string, bool) {
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
			return `{"status":"ok"}`, false
		}
	}
	out := h.Run(context.Background(), Spec{Agent: slow(700 * time.Millisecond), Script: `
const both = await Promise.all([agent("a"), agent("b")]);
return both.map(x => x.status).join()`})
	if out.Status != StatusOK || string(out.Result) != `"ok,ok"` {
		t.Fatalf("%+v", out)
	}
	if out = h.Run(context.Background(), Spec{Agent: slow(time.Millisecond), Script: `await agent("a"); for (;;) {}`}); out.Status != StatusTimeout {
		t.Fatalf("after the helper: %+v", out)
	}
	h.Limits.Wall = 300 * time.Millisecond
	if out = h.Run(context.Background(), Spec{Agent: slow(time.Minute), Script: `await agent("a")`}); out.Status != StatusTimeout || !strings.Contains(strings.Join(out.Notes, ""), "300ms") {
		t.Fatalf("wall: %+v", out)
	}
}
