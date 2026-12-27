package tools

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/room"
)

type taskRig struct {
	store   *room.Store
	host    *TaskHost
	tools   map[string]Tool
	mu      sync.Mutex
	changes []TaskChange
}

func newTaskRig(t *testing.T) *taskRig {
	t.Helper()
	store, err := room.Open(filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return newTaskRigOn(t, store, "chat-a")
}

func newTaskRigOn(t *testing.T, store *room.Store, board string) *taskRig {
	t.Helper()
	r := &taskRig{store: store}
	r.host = &TaskHost{Store: store, BoardID: board, Changed: func(_ context.Context, c TaskChange) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.changes = append(r.changes, c)
	}}
	r.tools = map[string]Tool{}
	for _, tool := range NewTaskTools(r.host) {
		r.tools[tool.Name()] = tool
	}
	return r
}

type taskOut struct {
	Message string        `json:"message"`
	Task    *TaskView     `json:"task"`
	Tasks   []TaskSummary `json:"tasks"`
}

func (r *taskRig) call(t *testing.T, name, input string) (taskOut, Result) {
	t.Helper()
	res := r.tools[name].Execute(context.Background(), json.RawMessage(input))
	var out taskOut
	if !res.IsError {
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			t.Fatalf("%s output is not JSON: %v\n%s", name, err, res.Output)
		}
	}
	return out, res
}

func (r *taskRig) ok(t *testing.T, name, input string) taskOut {
	t.Helper()
	out, res := r.call(t, name, input)
	if res.IsError {
		t.Fatalf("%s(%s): %s", name, input, res.Output)
	}
	return out
}

func (r *taskRig) fails(t *testing.T, name, input, want string) {
	t.Helper()
	_, res := r.call(t, name, input)
	if !res.IsError {
		t.Fatalf("%s(%s) succeeded: %s", name, input, res.Output)
	}
	if !strings.Contains(res.Output, want) {
		t.Fatalf("%s(%s) = %q, want it to mention %q", name, input, res.Output, want)
	}
}

func summaryLine(list []TaskSummary) string {
	parts := make([]string, len(list))
	for i, s := range list {
		parts[i] = s.ID + ":" + s.Status + ":" + strings.Join(s.BlockedBy, ",")
	}
	return strings.Join(parts, " ")
}

// The four definitions in their fixed order, one family (no TodoWrite in it),
// read-only for the plan lock and the gate, parallel-safe only where they
// only read; the same bytes with or without a store.
func TestTaskToolsSchemasAreFixed(t *testing.T) {
	with := NewTaskTools(&TaskHost{BoardID: "chat-a"})
	without := NewTaskTools(nil)
	want := []string{ToolTaskCreate, ToolTaskGet, ToolTaskList, ToolTaskUpdate}
	if len(with) != len(want) {
		t.Fatalf("%d tools", len(with))
	}
	for i, tool := range with {
		if tool.Name() != want[i] {
			t.Fatalf("tool %d = %s, want %s", i, tool.Name(), want[i])
		}
		a, _ := json.Marshal(tool.Schema())
		b, _ := json.Marshal(without[i].Schema())
		if string(a) != string(b) {
			t.Fatalf("%s schema depends on the host", tool.Name())
		}
		var params map[string]any
		if err := json.Unmarshal(tool.Schema().Parameters, &params); err != nil {
			t.Fatalf("%s parameters: %v", tool.Name(), err)
		}
		if !IsReadOnly(tool) || TierOf(tool) != TierRead {
			t.Errorf("%s must be read-only (the session's own list)", tool.Name())
		}
		if got, want := IsParallelSafe(tool), tool.Name() == ToolTaskGet || tool.Name() == ToolTaskList; got != want {
			t.Errorf("%s parallel-safe = %v", tool.Name(), got)
		}
		if !strings.Contains(tool.Schema().Description, "TaskStop") {
			t.Errorf("%s description does not set it apart from TaskStop", tool.Name())
		}
	}
	// The contract's fields (Claude Code's names).
	props := func(name string) string {
		for _, tool := range with {
			if tool.Name() == name {
				var p struct {
					Properties map[string]json.RawMessage `json:"properties"`
					Required   []string                   `json:"required"`
				}
				json.Unmarshal(tool.Schema().Parameters, &p)
				keys := make([]string, 0, len(p.Properties))
				for _, k := range []string{"taskId", "subject", "description", "activeForm", "status", "owner", "addBlocks", "addBlockedBy"} {
					if _, ok := p.Properties[k]; ok {
						keys = append(keys, k)
					}
				}
				return strings.Join(keys, ",") + "|" + strings.Join(p.Required, ",")
			}
		}
		return ""
	}
	for name, want := range map[string]string{
		ToolTaskCreate: "subject,description,activeForm|subject,description",
		ToolTaskGet:    "taskId|taskId",
		ToolTaskList:   "|",
		ToolTaskUpdate: "taskId,subject,description,activeForm,status,owner,addBlocks,addBlockedBy|taskId",
	} {
		if got := props(name); got != want {
			t.Errorf("%s fields = %q, want %q", name, got, want)
		}
	}
}

// Acceptance 3: Create -> List -> Update(in_progress) -> Update(completed) ->
// Get; ids grow; deleted leaves the list. Every result carries the board.
func TestTaskToolsEndToEnd(t *testing.T) {
	r := newTaskRig(t)
	one := r.ok(t, ToolTaskCreate, `{"subject":"Şemayı yaz","description":"session_tasks tablosu","activeForm":"Şema yazılıyor"}`)
	if one.Task == nil || one.Task.ID != "1" || one.Task.Status != room.TaskPending || one.Task.Description != "session_tasks tablosu" {
		t.Fatalf("create = %+v", one)
	}
	if !strings.Contains(one.Message, "#1") || len(one.Tasks) != 1 {
		t.Fatalf("create message/board = %q %+v", one.Message, one.Tasks)
	}
	two := r.ok(t, ToolTaskCreate, `{"subject":"Testleri yaz","description":""}`)
	if two.Task.ID != "2" || summaryLine(two.Tasks) != "1:pending: 2:pending:" {
		t.Fatalf("second create = %+v", two)
	}
	list := r.ok(t, ToolTaskList, `{}`)
	if summaryLine(list.Tasks) != "1:pending: 2:pending:" || list.Tasks[0].Subject != "Şemayı yaz" {
		t.Fatalf("list = %+v", list)
	}
	started := r.ok(t, ToolTaskUpdate, `{"taskId":"1","status":"in_progress"}`)
	if started.Task.Status != room.TaskInProgress || started.Tasks[0].ActiveForm != "Şema yazılıyor" {
		t.Fatalf("started = %+v", started)
	}
	done := r.ok(t, ToolTaskUpdate, `{"taskId":"1","status":"completed"}`)
	if summaryLine(done.Tasks) != "1:completed: 2:pending:" {
		t.Fatalf("done = %+v", done)
	}
	got := r.ok(t, ToolTaskGet, `{"taskId":"1"}`)
	if got.Task == nil || got.Task.Status != room.TaskCompleted || got.Task.Subject != "Şemayı yaz" || got.Task.Description != "session_tasks tablosu" {
		t.Fatalf("get = %+v", got)
	}
	// A number for the id is taken too.
	if g := r.ok(t, ToolTaskGet, `{"taskId":2}`); g.Task.ID != "2" {
		t.Fatalf("numeric id: %+v", g)
	}
	gone := r.ok(t, ToolTaskUpdate, `{"taskId":"2","status":"deleted"}`)
	if summaryLine(gone.Tasks) != "1:completed:" {
		t.Fatalf("after delete = %+v", gone.Tasks)
	}
	r.fails(t, ToolTaskGet, `{"taskId":"2"}`, "bulunamadı")
	if three := r.ok(t, ToolTaskCreate, `{"subject":"Üç","description":"x"}`); three.Task.ID != "3" {
		t.Fatalf("id after delete = %s", three.Task.ID)
	}

	kinds := []string{}
	for _, c := range r.changes {
		kinds = append(kinds, c.Kind)
		if len(c.Tasks) == 0 && c.Kind != TaskChangeDeleted {
			t.Errorf("change %s without the board", c.Kind)
		}
		if c.Message == "" {
			t.Errorf("change %s without a notice", c.Kind)
		}
	}
	if got := strings.Join(kinds, ","); got != "created,created,started,completed,deleted,created" {
		t.Fatalf("changes = %s (reads tell nobody)", got)
	}
	if r.changes[0].Message != "Görev eklendi: #1 Şemayı yaz" || r.changes[3].Message != "Görev tamamlandı: #1 Şemayı yaz" {
		t.Fatalf("notices = %q, %q", r.changes[0].Message, r.changes[3].Message)
	}
}

// Acceptance 4 through the tools.
func TestTaskToolsDependencies(t *testing.T) {
	r := newTaskRig(t)
	for _, s := range []string{"a", "b", "c"} {
		r.ok(t, ToolTaskCreate, `{"subject":"`+s+`","description":""}`)
	}
	out := r.ok(t, ToolTaskUpdate, `{"taskId":"3","addBlockedBy":["1","2"]}`)
	if summaryLine(out.Tasks) != "1:pending: 2:pending: 3:pending:1,2" {
		t.Fatalf("blocked = %s", summaryLine(out.Tasks))
	}
	got := r.ok(t, ToolTaskGet, `{"taskId":"1"}`)
	if strings.Join(got.Task.Blocks, ",") != "3" {
		t.Fatalf("1 blocks %v", got.Task.Blocks)
	}
	out = r.ok(t, ToolTaskUpdate, `{"taskId":"1","status":"completed"}`)
	if summaryLine(out.Tasks) != "1:completed: 2:pending: 3:pending:2" {
		t.Fatalf("after 1 completed = %s", summaryLine(out.Tasks))
	}
	r.ok(t, ToolTaskUpdate, `{"taskId":"2","addBlocks":["3"]}`) // already there: no change, no error
	r.fails(t, ToolTaskUpdate, `{"taskId":"3","addBlockedBy":["9"]}`, "9")
	r.fails(t, ToolTaskUpdate, `{"taskId":"3","addBlockedBy":["3"]}`, "kendine")
	r.fails(t, ToolTaskUpdate, `{"taskId":"2","addBlockedBy":["3"]}`, "döngü")
	r.fails(t, ToolTaskUpdate, `{"taskId":"3","addBlocks":["x"]}`, "addBlocks")
}

// Acceptance 5.
func TestTaskToolsRefuseBadInput(t *testing.T) {
	r := newTaskRig(t)
	r.ok(t, ToolTaskCreate, `{"subject":"bir","description":""}`)
	cases := []struct{ tool, input, want string }{
		{ToolTaskCreate, `{"subject":"   ","description":""}`, "subject"},
		{ToolTaskCreate, `{"description":"x"}`, "subject"},
		{ToolTaskCreate, `{"subject":"x"}`, "description"},
		{ToolTaskCreate, `{"subject":"` + strings.Repeat("a", room.TaskSubjectMaxChars+1) + `","description":""}`, "200"},
		{ToolTaskCreate, `{"subject":"x","description":"","metadata":{}}`, "metadata"},
		{ToolTaskUpdate, `{"taskId":"1","status":"done"}`, "done"},
		{ToolTaskUpdate, `{"taskId":"1"}`, "değişecek"},
		{ToolTaskUpdate, `{"taskId":"7","status":"completed"}`, "bulunamadı"},
		{ToolTaskUpdate, `{"status":"completed"}`, "taskId"},
		{ToolTaskGet, `{"taskId":"bir"}`, "taskId"},
		{ToolTaskGet, `{"taskId":"0"}`, "taskId"},
		{ToolTaskGet, `{}`, "taskId"},
		{ToolTaskList, `{"x":1}`, "TaskList"},
	}
	for _, c := range cases {
		_, res := r.call(t, c.tool, c.input)
		if !res.IsError || !strings.Contains(res.Output, c.want) {
			t.Errorf("%s(%s) = %v %q, want an error mentioning %q", c.tool, c.input, res.IsError, res.Output, c.want)
		}
		if res.IsError && !strings.HasPrefix(res.Output, ClassInvalidInput) && !strings.HasPrefix(res.Output, ClassNotFound) {
			t.Errorf("%s(%s) class: %q", c.tool, c.input, res.Output)
		}
	}
	list := r.ok(t, ToolTaskList, `{}`)
	if summaryLine(list.Tasks) != "1:pending:" {
		t.Fatalf("refusals changed the board: %s", summaryLine(list.Tasks))
	}
}

// Acceptance 6: two sessions, two boards.
func TestTaskToolsBoardsAreSeparate(t *testing.T) {
	a := newTaskRig(t)
	b := newTaskRigOn(t, a.store, "chat-b")
	a.ok(t, ToolTaskCreate, `{"subject":"A'nın","description":""}`)
	if list := b.ok(t, ToolTaskList, `{}`); len(list.Tasks) != 0 {
		t.Fatalf("b sees %+v", list.Tasks)
	}
	b.fails(t, ToolTaskGet, `{"taskId":"1"}`, "bulunamadı")
	b.fails(t, ToolTaskUpdate, `{"taskId":"1","status":"completed"}`, "bulunamadı")
	if got := b.ok(t, ToolTaskCreate, `{"subject":"B'nin","description":""}`); got.Task.ID != "1" {
		t.Fatalf("b's first id = %s", got.Task.ID)
	}
}

func TestTaskToolsWithoutAStore(t *testing.T) {
	for _, host := range []*TaskHost{nil, {BoardID: "chat-a"}, {BoardID: "chat-a", StoreErr: errors.New("disk dolu")}} {
		for _, tool := range NewTaskTools(host) {
			res := tool.Execute(context.Background(), json.RawMessage(`{}`))
			if !res.IsError || !strings.Contains(res.Output, "görev deposu") {
				t.Fatalf("%s without a store: %q", tool.Name(), res.Output)
			}
		}
	}
}

// Acceptance 12 through the tools: parallel updates of one task both land.
func TestTaskToolsConcurrentUpdates(t *testing.T) {
	r := newTaskRig(t)
	for i := 0; i < 3; i++ {
		r.ok(t, ToolTaskCreate, `{"subject":"g","description":""}`)
	}
	var wg sync.WaitGroup
	for _, in := range []string{`{"taskId":"1","addBlockedBy":["2"]}`, `{"taskId":"1","addBlockedBy":["3"],"owner":"hera"}`} {
		wg.Add(1)
		go func(in string) {
			defer wg.Done()
			if res := r.tools[ToolTaskUpdate].Execute(context.Background(), json.RawMessage(in)); res.IsError {
				t.Errorf("%s: %s", in, res.Output)
			}
		}(in)
	}
	wg.Wait()
	got := r.ok(t, ToolTaskGet, `{"taskId":"1"}`)
	if strings.Join(got.Task.BlockedBy, ",") != "2,3" || got.Task.Owner != "hera" {
		t.Fatalf("after two parallel updates: %+v", got.Task)
	}
}

// The compaction block: the open tasks, as untrusted data; nothing without
// open tasks or a store.
func TestTaskCompactBlock(t *testing.T) {
	r := newTaskRig(t)
	if got := r.host.CompactBlock(context.Background()); got != "" {
		t.Fatalf("empty board block = %q", got)
	}
	r.ok(t, ToolTaskCreate, `{"subject":"Bitti","description":""}`)
	r.ok(t, ToolTaskCreate, `{"subject":"<Sürüyor>","description":"","activeForm":"Sürdürülüyor"}`)
	r.ok(t, ToolTaskCreate, `{"subject":"Bekliyor","description":""}`)
	r.ok(t, ToolTaskUpdate, `{"taskId":"1","status":"completed"}`)
	if got := r.host.CompactBlock(context.Background()); got == "" {
		t.Fatal("open tasks but no block")
	}
	r.ok(t, ToolTaskUpdate, `{"taskId":"2","status":"in_progress"}`)
	r.ok(t, ToolTaskUpdate, `{"taskId":"3","addBlockedBy":["2"]}`)
	got := r.host.CompactBlock(context.Background())
	for _, want := range []string{"TaskList", "tamamlanan: 1", "#2 [in_progress] &lt;Sürüyor&gt;", "#3 [pending] Bekliyor (bekliyor: #2)", "<untrusted_tasks>"} {
		if !strings.Contains(got, want) {
			t.Errorf("block misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Bitti") {
		t.Errorf("block lists a completed task:\n%s", got)
	}
	r.ok(t, ToolTaskUpdate, `{"taskId":"2","status":"completed"}`)
	r.ok(t, ToolTaskUpdate, `{"taskId":"3","status":"deleted"}`)
	if got := r.host.CompactBlock(context.Background()); got != "" {
		t.Fatalf("no open task, block = %q", got)
	}
	if got := (&TaskHost{BoardID: "x"}).CompactBlock(context.Background()); got != "" {
		t.Fatalf("no store, block = %q", got)
	}
}

// CarriesTaskBoard names the tools whose result carries the board (the loop's
// pruning keeps the latest one), in either spelling; TaskStop is not one.
func TestCarriesTaskBoard(t *testing.T) {
	if !CarriesTaskBoard(ToolTaskCreate) || !CarriesTaskBoard(BridgeToolPrefix+ToolTaskList) || CarriesTaskBoard(ToolTaskStop) || CarriesTaskBoard(ToolTodoWrite) {
		t.Fatal("CarriesTaskBoard")
	}
}
