package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// fixedTool returns whatever out says for the next call.
type fixedTool struct {
	name string
	mu   sync.Mutex
	out  Result
}

func (f *fixedTool) Name() string { return f.name }
func (f *fixedTool) Schema() Schema {
	return Schema{Name: f.name, Description: "t", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (f *fixedTool) Execute(context.Context, json.RawMessage) Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.out
}
func (f *fixedTool) set(r Result) {
	f.mu.Lock()
	f.out = r
	f.mu.Unlock()
}

func warned(r Result) bool {
	return strings.Contains(r.Output, "[uyarı: bu çağrıyı aynı argümanlarla")
}

func dispatchN(reg *Registry, name, input string, n int) []Result {
	out := make([]Result, n)
	for i := range out {
		out[i] = reg.Dispatch(context.Background(), Call{ID: fmt.Sprint(i), Name: name, Input: json.RawMessage(input)})
	}
	return out
}

func newFixedRegistry(names ...string) (*Registry, map[string]*fixedTool) {
	reg := NewRegistry()
	byName := map[string]*fixedTool{}
	for _, n := range names {
		t := &fixedTool{name: n, out: Ok("sonuç:" + n)}
		reg.Register(t)
		byName[n] = t
	}
	return reg, byName
}

// H2.6 criterion 2: the third identical call with an identical result gets
// the warning, the second does not, and the warning is the last line.
func TestRepeatWarnsFromTheThirdIdenticalCall(t *testing.T) {
	reg, _ := newFixedRegistry("Read")
	got := dispatchN(reg, "Read", `{"path":"a.go"}`, 4)
	if warned(got[0]) || warned(got[1]) {
		t.Fatalf("ilk iki çağrıda uyarı: %q / %q", got[0].Output, got[1].Output)
	}
	want3 := "sonuç:Read\n\n" + fmt.Sprintf(repeatWarning, 3)
	if got[2].Output != want3 {
		t.Errorf("üçüncü çağrı = %q, want %q", got[2].Output, want3)
	}
	if !strings.HasSuffix(got[3].Output, fmt.Sprintf(repeatWarning, 4)) {
		t.Errorf("dördüncü çağrı = %q, want 4. kez uyarısı", got[3].Output)
	}
}

// A different result is not a loop: polling a job, re-running a test while
// fixing code.
func TestRepeatIgnoresTheSameCallWithAChangingResult(t *testing.T) {
	reg, byName := newFixedRegistry("Monitor")
	for i := 0; i < 5; i++ {
		byName["Monitor"].set(Ok(fmt.Sprintf("çıktı %d", i)))
		if r := reg.Dispatch(context.Background(), Call{Name: "Monitor", Input: json.RawMessage(`{"job_id":"bg-1"}`)}); warned(r) {
			t.Fatalf("sonuç değiştiği halde uyarı (%d): %q", i, r.Output)
		}
	}
}

// Key order and whitespace do not make two calls different; a legacy name is
// the same tool.
func TestRepeatCanonicalizesArguments(t *testing.T) {
	reg, _ := newFixedRegistry("Read")
	reg.Dispatch(context.Background(), Call{Name: "Read", Input: json.RawMessage(`{"path":"a.go","limit":10}`)})
	reg.Dispatch(context.Background(), Call{Name: "read_file", Input: json.RawMessage(`{ "limit": 10,  "path": "a.go" }`)})
	r := reg.Dispatch(context.Background(), Call{Name: "Read", Input: json.RawMessage("{\n\"limit\":10,\"path\":\"a.go\"}")})
	if !warned(r) {
		t.Fatalf("anahtar sırası/boşluk farkı ayrı çağrı sayıldı: %q", r.Output)
	}
	// A different value is a different call.
	reg2, _ := newFixedRegistry("Read")
	dispatchN(reg2, "Read", `{"path":"a.go"}`, 2)
	if r := reg2.Dispatch(context.Background(), Call{Name: "Read", Input: json.RawMessage(`{"path":"b.go"}`)}); warned(r) {
		t.Fatalf("farklı argüman tekrar sayıldı: %q", r.Output)
	}
}

// A,B,A,B,A,B is a loop too: the window, not adjacency, decides.
func TestRepeatCatchesAnAlternatingCycle(t *testing.T) {
	reg, _ := newFixedRegistry("Read", "Grep")
	var got []Result
	for i := 0; i < 3; i++ {
		got = append(got, reg.Dispatch(context.Background(), Call{Name: "Read", Input: json.RawMessage(`{"path":"a"}`)}))
		got = append(got, reg.Dispatch(context.Background(), Call{Name: "Grep", Input: json.RawMessage(`{"pattern":"x"}`)}))
	}
	for i, r := range got {
		if want := i >= 4; warned(r) != want {
			t.Errorf("çağrı %d: uyarı %v, want %v (%q)", i, warned(r), want, r.Output)
		}
	}
}

// An old repeat that has left the window no longer counts.
func TestRepeatForgetsCallsOutsideTheWindow(t *testing.T) {
	filler := func(reg *Registry, n int) {
		for i := 0; i < n; i++ {
			reg.Dispatch(context.Background(), Call{Name: "Grep", Input: json.RawMessage(fmt.Sprintf(`{"pattern":"p%d"}`, i))})
		}
	}
	a := Call{Name: "Read", Input: json.RawMessage(`{"path":"a"}`)}

	// Inside: A, A, 7 others, A -> the window of 10 holds all three.
	in, _ := newFixedRegistry("Read", "Grep")
	in.Dispatch(context.Background(), a)
	in.Dispatch(context.Background(), a)
	filler(in, repeatWindow-3)
	if r := in.Dispatch(context.Background(), a); !warned(r) {
		t.Fatalf("pencere içindeki tekrar sayılmadı: %q", r.Output)
	}

	// Outside: A, A, 8 others, A -> the first A has left the window.
	out, _ := newFixedRegistry("Read", "Grep")
	out.Dispatch(context.Background(), a)
	out.Dispatch(context.Background(), a)
	filler(out, repeatWindow-2)
	if r := out.Dispatch(context.Background(), a); warned(r) {
		t.Fatalf("pencere dışına çıkan tekrar sayıldı: %q", r.Output)
	}
}

// The warning changes Output only: IsError, Code and FileChanges stay, and a
// failing call repeated is counted like any other (an unknown tool too).
func TestRepeatWarningKeepsTheRestOfTheResult(t *testing.T) {
	reg, byName := newFixedRegistry("Bash")
	failing := FailWithCode(CodeToolError, ClassCommandFailed, "çıkış kodu 1")
	byName["Bash"].set(failing)
	got := dispatchN(reg, "Bash", `{"command":"go test"}`, 3)
	r := got[2]
	if !warned(r) || !strings.HasPrefix(r.Output, failing.Output) {
		t.Fatalf("hatalı tekrarda uyarı yok ya da çıktı bozuldu: %q", r.Output)
	}
	if !r.IsError || r.Code != CodeToolError {
		t.Errorf("IsError/Code değişti: %+v", r)
	}

	unknown := dispatchN(reg, "Nope", `{}`, 3)
	if warned(unknown[1]) || !warned(unknown[2]) || !unknown[2].IsError {
		t.Errorf("bilinmeyen araç tekrarı: %q / %q", unknown[1].Output, unknown[2].Output)
	}
}

// An empty output gets the warning alone, without a leading blank line.
func TestRepeatWarningOnEmptyOutput(t *testing.T) {
	reg, byName := newFixedRegistry("Read")
	byName["Read"].set(Result{})
	got := dispatchN(reg, "Read", `{}`, 3)
	if got[2].Output != fmt.Sprintf(repeatWarning, 3) {
		t.Errorf("boş çıktıda uyarı = %q", got[2].Output)
	}
}

// Concurrent Dispatch: n identical calls at once produce exactly n-2
// warnings, numbered 3..n, whatever order they finish in. Run under -race.
func TestRepeatUnderConcurrentDispatch(t *testing.T) {
	const n = 16
	reg, _ := newFixedRegistry("Read")
	var wg sync.WaitGroup
	results := make([]Result, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = reg.Dispatch(context.Background(), Call{Name: "Read", Input: json.RawMessage(`{"path":"a"}`)})
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, r := range results {
		if warned(r) {
			seen[r.Output] = true
		}
	}
	// The window holds 10, so from the 10th call on every count is capped
	// at the window: occurrences 3..10, each at least once.
	for k := repeatWarnAt; k <= repeatWindow; k++ {
		if !seen["sonuç:Read\n\n"+fmt.Sprintf(repeatWarning, k)] {
			t.Errorf("%d. kez uyarısı yok: %v", k, seen)
		}
	}
	var count int
	for _, r := range results {
		if warned(r) {
			count++
		}
	}
	if count != n-2 {
		t.Errorf("uyarı sayısı = %d, want %d", count, n-2)
	}
}

func TestCanonicalJSON(t *testing.T) {
	cases := map[string]string{
		``:                          `{}`,
		`  `:                        `{}`,
		`{"b":1,"a":{"d":2,"c":3}}`: `{"a":{"c":3,"d":2},"b":1}`,
		`{"n":1.50}`:                `{"n":1.50}`,
		`not json`:                  `not json`,
		`{"a":1} {"b":2}`:           `{"a":1} {"b":2}`,
	}
	for in, want := range cases {
		if got := string(canonicalJSON(json.RawMessage(in))); got != want {
			t.Errorf("canonicalJSON(%q) = %q, want %q", in, got, want)
		}
	}
}

type panickingTool struct{}

func (panickingTool) Name() string { return "Patlar" }
func (panickingTool) Schema() Schema {
	return Schema{Name: "Patlar", Description: "panic", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (panickingTool) Execute(context.Context, json.RawMessage) Result { panic("istenen panik") }

// A tool's panic is a bug in that tool, not a reason to end the process:
// Dispatch returns it as an error result, and the registry keeps working.
func TestDispatchTurnsAToolPanicIntoAnErrorResult(t *testing.T) {
	r := NewRegistry()
	r.Register(panickingTool{})
	res := r.Dispatch(context.Background(), Call{ID: "c1", Name: "Patlar"})
	if !res.IsError || !strings.Contains(res.Output, "Patlar aracı beklenmedik bir hatayla durdu") {
		t.Fatalf("result = %+v", res)
	}
	if again := r.Dispatch(context.Background(), Call{ID: "c2", Name: "Patlar"}); !again.IsError {
		t.Fatalf("second call = %+v", again)
	}
}
