package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// H6.2c acceptance 2: with the switch on, which session gets which board
// tools. The chat (native and bridge): the four, TodoWrite kept. A chat's
// sub-agent worker (native and bridge): TaskGet, TaskList, TaskUpdate and
// TodoWrite. Group rooms, loop rooms, queued runs: nothing.

type sharedEvents struct {
	mu   sync.Mutex
	list []string
}

func (e *sharedEvents) changed(_ context.Context, boardID string, c tools.TaskChange) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, boardID+"|"+c.Kind)
}

func (e *sharedEvents) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list)
}

func sharedTasksOn(f *sharedTasksFixture) *sharedEvents {
	events := &sharedEvents{}
	f.d.SharedTasks = &tools.SharedTasks{Changed: events.changed}
	f.store.SetSharedTasks(true)
	return events
}

func (f *sharedTasksFixture) registryOf(t *testing.T, k sessionKind) *tools.Registry {
	t.Helper()
	req := k.req(f)
	if k.tasks {
		req.Tasks = &tools.TaskHost{Store: f.store, BoardID: req.SessionID}
	}
	if k.bridge {
		b, err := f.d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		return b.Registry
	}
	built, err := f.d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	return built.Registry
}

func kindNamed(t *testing.T, name string) sessionKind {
	t.Helper()
	for _, k := range sharedTasksKinds() {
		if k.name == name {
			return k
		}
	}
	t.Fatalf("no kind %s", name)
	return sessionKind{}
}

func hasAll(names []string, want ...string) bool {
	for _, w := range want {
		if !slices.Contains(names, w) {
			return false
		}
	}
	return true
}

func TestSharedTasksGivesTheChatTheBoardAndKeepsTodoWrite(t *testing.T) {
	for _, name := range []string{"native-main", "bridge-main"} {
		t.Run(name, func(t *testing.T) {
			f := newSharedTasksFixture(t)
			sharedTasksOn(f)
			reg := f.registryOf(t, kindNamed(t, name))
			names := reg.Names()
			if !hasAll(names, tools.ToolTodoWrite, tools.ToolTaskCreate, tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate) {
				t.Fatalf("tools = %v", names)
			}
			// The four follow TodoWrite as a block, in their usual order.
			at := slices.Index(names, tools.ToolTaskCreate)
			if got := names[at : at+4]; !slices.Equal(got, taskNames) {
				t.Fatalf("task tools = %v", got)
			}
			create, _ := reg.Get(tools.ToolTaskCreate)
			if !strings.Contains(create.Schema().Description, "TodoWrite") {
				t.Fatalf("the board is not set apart from TodoWrite: %s", create.Schema().Description)
			}
			invite, _ := reg.Get(tools.ToolInviteAgent)
			if !strings.Contains(string(invite.Schema().Parameters), "task_ids") {
				t.Fatal("InviteAgent has no task_ids")
			}
			for _, n := range taskNames {
				tool, _ := reg.Get(n)
				if tools.TierOf(tool) != tools.TierRead {
					t.Fatalf("%s is not read tier: plan mode would refuse it", n)
				}
			}
		})
	}
}

func TestSharedTasksWithTaskToolsKeepsTodaysReplacement(t *testing.T) {
	f := newSharedTasksFixture(t)
	sharedTasksOn(f)
	reg := f.registryOf(t, kindNamed(t, "native-main-task-tools"))
	names := reg.Names()
	if slices.Contains(names, tools.ToolTodoWrite) {
		t.Fatalf("-task-tools still offers TodoWrite: %v", names)
	}
	if !hasAll(names, taskNames...) {
		t.Fatalf("tools = %v", names)
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			t.Fatalf("%s twice", n)
		}
		seen[n] = true
	}
	// Without TodoWrite the shared sentence would point at a tool that is not there.
	create, _ := reg.Get(tools.ToolTaskCreate)
	if strings.Contains(create.Schema().Description, "TodoWrite") {
		t.Fatalf("description names TodoWrite: %s", create.Schema().Description)
	}
	invite, _ := reg.Get(tools.ToolInviteAgent)
	if !strings.Contains(string(invite.Schema().Parameters), "task_ids") {
		t.Fatal("InviteAgent has no task_ids next to -task-tools")
	}
}

func TestSharedTasksGivesAWorkerItsThreeTools(t *testing.T) {
	for _, name := range []string{"native-worker", "bridge-worker"} {
		t.Run(name, func(t *testing.T) {
			f := newSharedTasksFixture(t)
			sharedTasksOn(f)
			reg := f.registryOf(t, kindNamed(t, name))
			names := reg.Names()
			if !hasAll(names, tools.ToolTodoWrite, tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate) {
				t.Fatalf("tools = %v", names)
			}
			if slices.Contains(names, tools.ToolTaskCreate) {
				t.Fatal("a worker can create tasks")
			}
			if slices.Contains(names, tools.ToolInviteAgent) {
				t.Fatal("a worker can invite")
			}
			update, _ := reg.Get(tools.ToolTaskUpdate)
			props := string(update.Schema().Parameters)
			if strings.Contains(props, "owner") || strings.Contains(props, "addBlockedBy") || strings.Contains(props, "deleted") || !strings.Contains(props, "note") {
				t.Fatalf("worker TaskUpdate schema = %s", props)
			}
			for _, n := range []string{tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate} {
				tool, _ := reg.Get(n)
				if tools.TierOf(tool) != tools.TierRead {
					t.Fatalf("%s is not read tier", n)
				}
			}
		})
	}
}

func TestSharedTasksLeavesEveryOtherSessionAlone(t *testing.T) {
	for _, name := range []string{"native-group-member", "bridge-group-member", "native-loop-worker", "native-loop-owner", "native-queued"} {
		t.Run(name, func(t *testing.T) {
			f := newSharedTasksFixture(t)
			sharedTasksOn(f)
			got := f.schemasOf(t, kindNamed(t, name))
			want := goldenOf(t, name)
			// The switch is on, but these sessions have no board: the one thing that
			// may differ is none at all.
			if !bytes.Equal(want, got) {
				var names []string
				var list []tools.Schema
				_ = json.Unmarshal(got, &list)
				for _, s := range list {
					names = append(names, s.Name)
				}
				t.Fatalf("%s changed with the switch on: %v", name, names)
			}
		})
	}
}

// The tool list is the session's for its whole life: the same bytes turn after
// turn, whatever the board holds and whether it has a task.
func TestSharedTasksToolListDoesNotMoveWithTheBoard(t *testing.T) {
	for _, name := range []string{"native-main", "bridge-main", "native-worker", "bridge-worker"} {
		t.Run(name, func(t *testing.T) {
			f := newSharedTasksFixture(t)
			sharedTasksOn(f)
			empty := f.schemasOf(t, kindNamed(t, name))
			for i := 0; i < 3; i++ {
				if _, err := f.store.CreateTask(context.Background(), room.NewTask{BoardID: "chat-1", Subject: "görev"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.store.AssignTasks(context.Background(), "chat-1", "coder", []int64{1, 2}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Leave(context.Background(), f.chatRoom, "coder", "çıktım"); err != nil {
				t.Fatal(err)
			}
			full := f.schemasOf(t, kindNamed(t, name))
			if !bytes.Equal(empty, full) {
				t.Fatalf("%s: the tool list changed with the board and the worker's state", name)
			}
		})
	}
}

func TestWorkerBoardToolsWorkThroughTheRegistryAndTheGate(t *testing.T) {
	f := newSharedTasksFixture(t)
	events := sharedTasksOn(f)
	ctx := context.Background()
	if _, err := f.store.CreateTask(ctx, room.NewTask{BoardID: "chat-1", Subject: "yaz"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AssignTasks(ctx, "chat-1", "coder", []int64{1}); err != nil {
		t.Fatal(err)
	}
	req := Request{SessionID: room.SessionIDFor(f.chatRoom, "coder"), AgentID: "coder", WorkDir: f.wd, ApprovalMode: agents.ApprovalModeAsk}
	built, err := f.d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate} {
		if _, ask := built.Gate.WouldAsk(tools.Call{ID: "c", Name: n, Input: json.RawMessage(`{"taskId":"1"}`)}); ask {
			t.Fatalf("%s asks in ask mode", n)
		}
	}
	tool, _ := built.Registry.Get(tools.ToolTaskUpdate)
	res := tool.Execute(ctx, json.RawMessage(`{"taskId":"1","status":"completed","note":"bitti"}`))
	if res.IsError {
		t.Fatal(res.Output)
	}
	if got, _ := f.store.BoardTask(ctx, "chat-1", 1); got.Status != room.TaskCompleted {
		t.Fatalf("task = %+v", got)
	}
	if got := events.all(); len(got) != 1 || got[0] != "chat-1|completed" {
		t.Fatalf("events = %v: the change must reach the chat's board, not the worker's", got)
	}
	// The identity is the session's: the same registry cannot be pointed at
	// somebody else's task by the input.
	if _, err := f.store.CreateTask(ctx, room.NewTask{BoardID: "chat-1", Subject: "başkasının"}); err != nil {
		t.Fatal(err)
	}
	if res := tool.Execute(ctx, json.RawMessage(`{"taskId":"2","status":"completed","owner":"coder"}`)); !res.IsError {
		t.Fatal("a worker took a task by naming itself")
	}
	if got, _ := f.store.BoardTask(ctx, "chat-1", 2); got.Owner != "" || got.Status != room.TaskPending {
		t.Fatalf("task 2 = %+v", got)
	}
}

func TestSharedTasksAreOffWithoutARoomStore(t *testing.T) {
	f := newSharedTasksFixture(t)
	f.d.SharedTasks = &tools.SharedTasks{}
	f.d.Room = nil
	reg := f.registryOf(t, kindNamed(t, "native-main"))
	for _, n := range taskNames {
		if _, ok := reg.Get(n); ok {
			t.Fatalf("%s without a store", n)
		}
	}
}

func goldenOf(t *testing.T, name string) []byte {
	t.Helper()
	b, err := readGolden(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
