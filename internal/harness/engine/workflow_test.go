package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
)

// H7.4a. The test binary is the Workflow tool's child, as the gateway is.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == workflow.Command {
		os.Exit(workflow.ChildMain(os.Args[2:], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

func workflowOn(f *sharedTasksFixture) { f.d.Workflow = &WorkflowDeps{Host: workflow.NewHost()} }

func TestWorkflowOnlyInTheMainChat(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	workflowOn(f)
	for _, k := range sharedTasksKinds() {
		want := k.name == "native-main" || k.name == "native-main-task-tools" || k.name == "bridge-main"
		if got := slices.Contains(namesOf(f.registryOf(t, k)), tools.ToolWorkflow); got != want {
			t.Fatalf("%s: Workflow present=%v, want %v", k.name, got, want)
		}
	}
	// Neither kind of search worker has it.
	req := f.seatWorker(t, "explore-aaaa111111")
	f.d.Explore.Web = true
	for _, web := range []bool{false, true} {
		req.ExploreWeb = web
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(b.Registry.Names(), tools.ToolWorkflow) {
			t.Fatalf("search worker (web=%v) has Workflow", web)
		}
	}
	// Plan mode keeps it; an agent with no file access does not get it.
	k := kindNamed(t, "bridge-main")
	plan := k.req(f)
	plan.PlanMode = true
	b, err := f.d.BuildBridge(plan)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Registry.Names(), tools.ToolWorkflow) {
		t.Fatal("Workflow missing in plan mode")
	}
	plan.PlanMode, plan.FilesystemAccess = false, agents.FilesystemAccessNone
	if b, err = f.d.BuildBridge(plan); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(b.Registry.Names(), tools.ToolWorkflow) {
		t.Fatal("Workflow without file access")
	}
}

type workflowAnswer struct {
	Status     string          `json:"status"`
	Result     json.RawMessage `json:"result"`
	Logs       []string        `json:"logs"`
	Calls      int             `json:"calls"`
	ToolErrors int             `json:"tool_errors"`
	Note       string          `json:"note"`
}

type workflowChat struct {
	f        *sharedTasksFixture
	registry *tools.Registry
	calls    int
}

// newWorkflowChat is a native main chat with Workflow on and the read record on.
func newWorkflowChat(t *testing.T, mode agents.ApprovalMode, files map[string]string) *workflowChat {
	t.Helper()
	f := newSharedTasksFixture(t)
	workflowOn(f)
	f.d.Files = tools.NewFileStateManager()
	f.d.AuditPath = filepath.Join(t.TempDir(), "approvals.jsonl")
	for name, content := range files {
		path := filepath.Join(f.wd, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	req := kindNamed(t, "native-main").req(f)
	req.ApprovalMode = mode
	built, err := f.d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	return &workflowChat{f: f, registry: built.Registry}
}

func (c *workflowChat) raw(script string) tools.Result {
	c.calls++
	input, _ := json.Marshal(map[string]string{"script": script, "title": "deneme"})
	return c.registry.Dispatch(context.Background(), tools.Call{ID: fmt.Sprintf("call-%d", c.calls), Name: tools.ToolWorkflow, Input: input})
}

func (c *workflowChat) run(t *testing.T, script string) workflowAnswer {
	t.Helper()
	res := c.raw(script)
	var out workflowAnswer
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("yanıt JSON değil: %v: %s", err, res.Output)
	}
	if n := utf8.RuneCountInString(res.Output); n > 30_000 {
		t.Fatalf("yanıt %d karakter", n)
	}
	if res.IsError != (out.Status != workflow.StatusOK) {
		t.Fatalf("IsError %v, status %s", res.IsError, out.Status)
	}
	return out
}

func TestWorkflowCountsAcrossThirtyFiles(t *testing.T) {
	files := map[string]string{}
	for i := range 30 {
		todos := 1
		switch i {
		case 7:
			todos = 9
		case 19:
			todos = 6
		case 3:
			todos = 4
		}
		files[fmt.Sprintf("pkg/f%02d.go", i)] = "package pkg // ara-icerik\n" + strings.Repeat("// TODO\n", todos)
	}
	c := newWorkflowChat(t, agents.ApprovalModeAsk, files)
	res := c.raw(`const names = (await tools.Glob({pattern: "**/*.go"})).split("\n").filter(n => n.endsWith(".go"));
const rows = await Promise.all(names.map(async path => ({path, n: (await tools.Read({path})).split("TODO").length - 1})));
return rows.sort((a, b) => b.n - a.n).slice(0, 3);`)
	var out workflowAnswer
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatal(err)
	}
	want := `[{"n":9,"path":"pkg/f07.go"},{"n":6,"path":"pkg/f19.go"},{"n":4,"path":"pkg/f03.go"}]`
	if out.Status != "ok" || string(out.Result) != want || out.Calls != 31 || out.ToolErrors != 0 {
		t.Fatalf("%s", res.Output)
	}
	if strings.Contains(res.Output, "ara-icerik") {
		t.Fatal("ara dosya içeriği yanıtta")
	}
	// The example in the tool's description works as written.
	out = c.run(t, `const out = await tools.Grep({pattern: "TODO", glob: "**/*.go", output_mode: "count", max_results: 500});
const rows = out.split("\n").map(l => l.match(/^(.*): (\d+)$/)).filter(Boolean);
return rows.map(m => ({file: m[1], n: Number(m[2])})).sort((a, b) => b.n - a.n).slice(0, 3);`)
	if out.Status != "ok" || !strings.HasPrefix(string(out.Result), `[{"file":"pkg/f07.go","n":9}`) || out.Calls != 1 {
		t.Fatalf("%+v %s", out, out.Result)
	}
}

func TestWorkflowGateRefusesWithoutACard(t *testing.T) {
	const value = "cok-gizli-deger-4711"
	outside := filepath.Join(t.TempDir(), "dis.txt")
	if err := os.WriteFile(outside, []byte("dis-icerik-4711"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			c := newWorkflowChat(t, mode, map[string]string{".env": "PAROLA_METNI=" + value + "\n", "a.txt": "x"})
			var asked atomic.Int64
			c.f.d.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
				asked.Add(1)
				return approval.DecisionOnce, nil
			})
			res := c.raw(fmt.Sprintf(`const out = [];
for (const path of [".env", "/etc/hosts", %q, "../a"]) {
  try { out.push(await tools.Read({path})) } catch (e) { out.push(e.message.split(":")[0]) }
}
for (const args of [{pattern: "."}, {pattern: ".", path: ".env"}, {pattern: ".", path: "/etc/hosts"}, {pattern: ".", path: %q}]) {
  try { out.push(await tools.Grep({...args, output_mode: "content"})) } catch (e) { out.push("ret") }
}
try { out.push(await tools.Glob({pattern: "**/*", path: "/etc"})) } catch (e) { out.push("ret") }
return out;`, outside, outside))
			var out workflowAnswer
			if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
				t.Fatal(err)
			}
			if out.Status != "ok" || out.ToolErrors < 7 {
				t.Fatalf("%s", res.Output)
			}
			for _, leak := range []string{value, "dis-icerik-4711", "localhost"} {
				if strings.Contains(res.Output, leak) {
					t.Fatalf("sızdı (%s): %s", leak, res.Output)
				}
			}
			if asked.Load() != 0 {
				t.Fatalf("kart açıldı (%d)", asked.Load())
			}
			audit, err := os.ReadFile(c.f.d.AuditPath)
			if err != nil || !strings.Contains(string(audit), "iş akışı") {
				t.Fatalf("ret kaydı yok: %v %s", err, audit)
			}
		})
	}
}

func TestWorkflowReadIsNotTheModelsRead(t *testing.T) {
	c := newWorkflowChat(t, agents.ApprovalModeFullAuto, map[string]string{"a.txt": "bir\n"})
	if out := c.run(t, `return await tools.Read({path: "a.txt"})`); out.Status != "ok" {
		t.Fatalf("%+v", out)
	}
	edit := c.registry.Dispatch(context.Background(), tools.Call{ID: "e", Name: tools.ToolEdit,
		Input: json.RawMessage(`{"path":"a.txt","old_string":"bir","new_string":"iki"}`)})
	if !edit.IsError || !strings.HasPrefix(edit.Output, tools.ClassNotRead) {
		t.Fatalf("Edit: %s", edit.Output)
	}
}

func TestWorkflowMasksSecrets(t *testing.T) {
	const secret = "sk-abcdefghij0123456789"
	c := newWorkflowChat(t, agents.ApprovalModeAsk, map[string]string{"cfg.txt": "key " + secret + "\ndb_password = hunter2hunter\n"})
	res := c.raw(`const t = await tools.Read({path: "cfg.txt"});
log(t); log(t.split("").join(" "));
return {parts: t.split(""), whole: t, password: "duzmetin99", note: "api_key=zzzz1111"};`)
	for _, leak := range []string{secret, "abcdefghij", "hunter2hunter", "duzmetin99", "zzzz1111", "a b c d e f g h i j"} {
		if strings.Contains(res.Output, leak) {
			t.Fatalf("sızdı (%s): %s", leak, res.Output)
		}
	}
	if !json.Valid([]byte(res.Output)) {
		t.Fatal(res.Output)
	}
}

func TestWorkflowBoundsAndInput(t *testing.T) {
	c := newWorkflowChat(t, agents.ApprovalModeAsk, nil)
	for name, script := range map[string]string{
		"result": `return "ğ\"".repeat(100000)`,
		"logs":   `for (let i = 0; i < 200; i++) log("\"".repeat(200)); return "kalsın"`,
		"both":   `for (let i = 0; i < 200; i++) log("\"".repeat(200)); return Array.from({length: 20000}, (_, i) => i)`,
		"thrown": `throw new Error("x".repeat(1000000))`,
	} {
		out := c.run(t, script)
		if name != "thrown" && !strings.Contains(out.Note, "kırpıldı") {
			t.Errorf("%s: not yok: %q", name, out.Note)
		}
		if name == "logs" && string(out.Result) != `"kalsın"` {
			t.Errorf("önce günlük kırpılmalı: %s", out.Result[:20])
		}
	}
	if res := c.raw(strings.Repeat(" ", 32<<10+1)); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassInvalidInput) {
		t.Fatalf("uzun betik: %s", res.Output)
	}
	release, ok := c.f.d.Workflow.Host.Acquire("chat-1")
	if !ok {
		t.Fatal("slot")
	}
	if res := c.raw(`return 1`); !res.IsError || !strings.Contains(res.Output, "meşgul") {
		t.Fatalf("meşgul: %s", res.Output)
	}
	release()
	if out := c.run(t, `return 1`); out.Status != "ok" {
		t.Fatalf("%+v", out)
	}
}
