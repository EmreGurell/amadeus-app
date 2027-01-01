package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// H4.1c fix 1: the gate and the Memory tool must agree on every write. A
// call the gate lets through without asking has to be one the tool refuses
// (otherwise it is an unapproved write), and a call the tool carries out has
// to be one the gate asked about, under the signature of the layer and file
// actually written (otherwise a grant for one layer approves another). A call
// the tool refuses whatever its action - a layer outside the view, USER
// outside the shared layer, a file or scope the tool does not take - is not
// asked about: a card for it would approve nothing, and an "always" on it
// would store a grant that starts to matter once the view changes.

const gateToolAgent = "hera"
const gateToolProject = 2

type gateToolView struct {
	name string
	view memory.View
}

// gateToolViews is every kind of view a session can have: shared only (raw
// MCP, no agent), a brand chat, agent, project, both; each isolated; each
// read-only.
func gateToolViews() []gateToolView {
	base := []gateToolView{
		{"shared-only", memory.View{}},
		{"brand", memory.View{AgentID: "brand:claude"}},
		{"agent", memory.View{AgentID: gateToolAgent}},
		{"project", memory.View{ProjectID: gateToolProject}},
		{"agent+project", memory.View{AgentID: gateToolAgent, ProjectID: gateToolProject}},
		{"isolated", memory.View{Isolated: true}},
		{"isolated-agent", memory.View{AgentID: gateToolAgent, Isolated: true}},
		{"isolated-project", memory.View{ProjectID: gateToolProject, Isolated: true}},
		{"isolated-agent+project", memory.View{AgentID: gateToolAgent, ProjectID: gateToolProject, Isolated: true}},
	}
	out := append([]gateToolView(nil), base...)
	for _, v := range base {
		ro := v.view
		ro.ReadOnly = true
		out = append(out, gateToolView{v.name + "/read-only", ro})
	}
	return out
}

// gateToolTemplate is a store laid out by the store itself, every file of
// every layer the tests can name holding "eski\n" (so replace and remove find
// their text wherever they may land), as relative path -> content. Built
// once: the store's own writes sync to disk, which over thousands of cases
// is minutes.
func gateToolTemplate(t *testing.T, parent string) map[string]string {
	t.Helper()
	dir, err := os.MkdirTemp(parent, "template-")
	if err != nil {
		t.Fatal(err)
	}
	store, err := memory.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := memory.AgentScope(gateToolAgent)
	project, _ := memory.ProjectScope(gateToolProject)
	for _, f := range []struct {
		sc   memory.Scope
		file memory.File
	}{
		{memory.Shared(), memory.FileMemory},
		{memory.Shared(), memory.FileUser},
		{agent, memory.FileMemory},
		{project, memory.FileMemory},
		{memory.Shared(), memory.FileArchive},
		{agent, memory.FileArchive},
		{project, memory.FileArchive},
	} {
		if err := store.WriteScope(f.sc, f.file, "eski\n"); err != nil {
			t.Fatal(err)
		}
	}
	return gateToolSnapshot(t, dir)
}

// gateToolStore is a fresh store holding template.
func gateToolStore(t *testing.T, parent string, template map[string]string) (*memory.Store, string) {
	t.Helper()
	dir, err := os.MkdirTemp(parent, "mem-")
	if err != nil {
		t.Fatal(err)
	}
	for rel, content := range template {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := memory.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store, dir
}

// gateToolSnapshot is every file under dir with its content.
func gateToolSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(path, dir)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func gateToolSame(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// gateToolInput is a writing call whose text the store accepts once the
// layer and file are allowed: "" scope or file is left out of the input.
func gateToolInput(action, scope, file string) string {
	in := map[string]string{"action": action}
	if scope != "" {
		in["scope"] = scope
	}
	if file != "" {
		in["file"] = file
	}
	switch action {
	case "add", "write":
		in["content"] = "yeni"
	case "replace":
		in["old_text"], in["new_text"] = "eski", "yeni"
	case "remove":
		in["old_text"] = "eski"
	}
	b, _ := json.Marshal(in)
	return string(b)
}

type gateToolOutcome struct {
	asks      bool
	signature string
	refused   bool
	changed   bool
	written   string // the signature of what the tool wrote, "" when it wrote nothing
	output    string
}

// gateToolRun classifies input in view, then runs the real Memory tool bound
// to the same view on a fresh store, and reports both sides.
func gateToolRun(t *testing.T, parent string, template map[string]string, view memory.View, input string) gateToolOutcome {
	t.Helper()
	call := tools.Call{Name: tools.ToolMemory, Input: json.RawMessage(input)}
	req := ClassifyIn(call, view)
	_, gateAsks := NewGate(nil, WithMemoryView(view)).WouldAsk(call)
	if gateAsks != req.NeedsApproval() {
		t.Fatalf("%s: ClassifyIn needs approval %v, the gate would ask %v", input, req.NeedsApproval(), gateAsks)
	}
	out := gateToolOutcome{asks: req.NeedsApproval()}
	if len(req.Signatures) == 1 {
		out.signature = req.Signatures[0]
	} else if out.asks {
		t.Fatalf("%s: a Memory write signed %v", input, req.Signatures)
	}

	store, dir := gateToolStore(t, parent, template)
	before := gateToolSnapshot(t, dir)
	res := tools.NewMemoryFor(store, view).Execute(context.Background(), json.RawMessage(input))
	out.refused, out.output = res.IsError, res.Output
	out.changed = !gateToolSame(before, gateToolSnapshot(t, dir))
	if res.Memory != nil {
		out.written = memorySignature(string(res.Memory.Scope.Layer), string(res.Memory.File))
	}
	return out
}

// gateToolCheck is the two invariants every call must keep.
func gateToolCheck(t *testing.T, label, input string, o gateToolOutcome) {
	t.Helper()
	if !o.asks && (!o.refused || o.changed) {
		t.Errorf("%s %s: the gate asked nothing but the tool did not refuse (refused %v, changed %v): %s",
			label, input, o.refused, o.changed, o.output)
	}
	if o.refused && o.changed {
		t.Errorf("%s %s: the tool refused and still changed a file", label, input)
	}
	if !o.refused || o.changed {
		if !o.asks {
			t.Errorf("%s %s: the tool wrote (%s) and the gate did not ask", label, input, o.written)
		} else if o.signature != o.written {
			t.Errorf("%s %s: the gate asked for %s, the tool wrote %s", label, input, o.signature, o.written)
		}
	}
}

// Every view kind x scope (none included) x file (none included) x writing
// action: the two invariants, and per target (view, scope, file) "the tool
// refuses every action" <=> "the gate asks for none".
func TestMemoryGateAndToolAgreeOnEveryWrite(t *testing.T) {
	parent := t.TempDir()
	template := gateToolTemplate(t, parent)
	scopes := []string{"", "shared", "project", "agent", "SHARED", "x:y", " agent", "invalid"}
	files := []string{"", "MEMORY", "USER", "ARCHIVE", "user", "../USER", "invalid"}
	actions := []string{"add", "replace", "remove", "write"}

	combos := 0
	for _, v := range gateToolViews() {
		for _, scope := range scopes {
			for _, file := range files {
				label := fmt.Sprintf("[%s scope=%q file=%q]", v.name, scope, file)
				accepted, asked := 0, 0
				for _, action := range actions {
					input := gateToolInput(action, scope, file)
					o := gateToolRun(t, parent, template, v.view, input)
					gateToolCheck(t, label, input, o)
					if !o.refused {
						accepted++
					}
					if o.asks {
						asked++
					}
					combos++
				}
				switch {
				case accepted == 0 && asked != 0:
					t.Errorf("%s: the tool refuses every action, the gate still asks for %d of them", label, asked)
				case file == "ARCHIVE" && accepted != 0:
					// Everything but the whole-file write.
					if accepted != len(actions)-1 || asked != len(actions)-1 {
						t.Errorf("%s: the tool accepted %d and the gate asked for %d of %d actions", label, accepted, asked, len(actions))
					}
				case accepted != 0 && (accepted != len(actions) || asked != len(actions)):
					t.Errorf("%s: the tool accepted %d and the gate asked for %d of %d actions", label, accepted, asked, len(actions))
				}
			}
		}
	}
	t.Logf("%d combinations", combos)
}

// Inputs the tool decodes strictly (one JSON value, no unknown field, every
// field its type): the gate must read the same values from them, and where
// the tool cannot decode at all it refuses, so the gate asks nothing.
func TestMemoryGateAndToolAgreeOnOddInputs(t *testing.T) {
	parent := t.TempDir()
	template := gateToolTemplate(t, parent)
	inputs := []struct {
		input string
		asks  bool // in the agent+project view
	}{
		// A trailing value: the tool decodes the first one and writes there.
		{`{"action":"add","scope":"project","content":"yeni"} {}`, true},
		{`{"action":"add","scope":"shared","content":"yeni"} x`, true},
		// Key case: both decoders match it.
		{`{"Action":"add","SCOPE":"project","content":"yeni"}`, true},
		// A repeated key: the last one wins in both.
		{`{"action":"add","scope":"shared","scope":"project","content":"yeni"}`, true},
		{`{"action":"add","scope":null,"content":"yeni"}`, true},
		// Refused by the tool's decoding, whatever else is in them.
		{`{"action":"add","scope":"agent","content":"yeni","extra":1}`, false},
		{`{"action":"add","scope":5,"content":"yeni"}`, false},
		{`{"action":"add","scope":"agent","file":5,"content":"yeni"}`, false},
		{`{"action":"add","scope":"agent","content":5}`, false},
		{`["add"]`, false},
		{`"add"`, false},
		{``, false},
		{`{"action":"add","scope":"agent","content":"yeni"`, false},
	}
	combos := 0
	for _, v := range gateToolViews() {
		for _, tc := range inputs {
			o := gateToolRun(t, parent, template, v.view, tc.input)
			gateToolCheck(t, "["+v.name+"]", tc.input, o)
			if v.name == "agent+project" && o.asks != tc.asks {
				t.Errorf("[%s] %s: asks %v, want %v (%s)", v.name, tc.input, o.asks, tc.asks, o.output)
			}
			combos++
		}
	}
	t.Logf("%d combinations", combos)
}

// F1 as the person sees it: an isolated agent's write naming the shared
// layer reaches nobody, stores no grant, and the tool's own refusal is what
// the model gets. Once isolation is off, the same write asks.
func TestOutOfViewMemoryWriteAsksNothingAndStoresNoGrant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.json")
	list, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	always := AskerFunc(func(context.Context, Request) (Decision, error) {
		asked++
		return DecisionAlways, nil
	})
	isolated := memory.View{AgentID: gateToolAgent, Isolated: true}
	gate := NewGate(always, WithAllowlist(list), WithAgentID(gateToolAgent), WithMemoryView(isolated))
	for _, input := range []string{
		`{"action":"add","scope":"shared","content":"x"}`,
		`{"action":"write","scope":"shared","file":"USER","content":"x"}`,
		`{"action":"add","scope":"agent","file":"USER","content":"x"}`,
		`{"action":"add","scope":"project","content":"x"}`,
	} {
		if ok, _ := gate.Check(context.Background(), "s1", memoryCall(input)); !ok {
			t.Fatalf("%s: refused by the gate instead of reaching the tool", input)
		}
	}
	if asked != 0 {
		t.Fatalf("asked %d times for writes outside the view", asked)
	}
	if grants := gate.SessionGrants(); len(grants) != 0 {
		t.Fatalf("session grants = %v", grants)
	}
	if entries := list.List(); len(entries) != 0 {
		t.Fatalf("stored grants = %v", entries)
	}

	open := NewGate(DenyAll, WithAllowlist(list), WithAgentID(gateToolAgent), WithMemoryView(memory.View{AgentID: gateToolAgent}))
	if req, asks := open.WouldAsk(memoryCall(`{"action":"add","scope":"shared","content":"x"}`)); !asks {
		t.Fatalf("shared write with isolation off does not ask (%v)", req.Signatures)
	}
}
