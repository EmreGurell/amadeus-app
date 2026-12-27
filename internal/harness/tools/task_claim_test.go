package tools

import (
	"strings"
	"testing"
)

// H6.2d: a worker's TaskUpdate takes a free task.

func TestWorkerTaskUpdateClaimsAFreeTaskAndTellsTheChat(t *testing.T) {
	f := newSharedToolsFixture(t)
	f.board("bir", "iki")
	call(t, f.invite, map[string]any{"agent_id": "coder", "task": "x"})
	f.changes.mu.Lock()
	f.changes.list = nil
	f.changes.mu.Unlock()
	update := f.workerTools("coder")[ToolTaskUpdate]
	res := call(t, update, map[string]any{"taskId": "2", "status": "in_progress", "note": "ben bakarım"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	got := f.task(2)
	if got.Owner != "coder" || got.Status != "in_progress" || !strings.Contains(got.Description, "[coder] ben bakarım") {
		t.Fatalf("task = %+v", got)
	}
	events := f.changes.all()
	if len(events) != 1 || events[0] != "chat-boss|started|[coder] aldı: #2 iki" {
		t.Fatalf("events = %v", events)
	}
	if !strings.Contains(res.Output, "[coder] aldı: #2 iki") {
		t.Fatalf("the worker's answer: %s", res.Output)
	}
	// A second one is refused with the task named, and nothing is announced.
	res = call(t, update, map[string]any{"taskId": "1", "status": "in_progress"})
	if !res.IsError || !strings.Contains(res.Output, "#1") || !strings.Contains(res.Output, "#2") {
		t.Fatalf("second claim: %+v", res)
	}
	if f.task(1).Owner != "" || len(f.changes.all()) != 1 {
		t.Fatal("the refused claim wrote or announced")
	}
	// The same call from the owner is an ordinary update again.
	res = call(t, update, map[string]any{"taskId": "2", "status": "completed"})
	if res.IsError || strings.Contains(res.Output, "aldı:") {
		t.Fatalf("complete: %+v", res)
	}
	if ev := f.changes.all(); !strings.HasPrefix(ev[len(ev)-1], "chat-boss|completed|") {
		t.Fatalf("events = %v", ev)
	}
}

func TestWorkerClaimRefusalsAreInTurkishAndNameTheTask(t *testing.T) {
	f := newSharedToolsFixture(t)
	f.board("bir", "iki", "üç")
	call(t, f.invite, map[string]any{"agent_id": "coder", "task": "x", "task_ids": []int{1}})
	call(t, f.invite, map[string]any{"agent_id": "tester", "task": "y"})
	update := f.workerTools("tester")[ToolTaskUpdate]
	for name, c := range map[string]struct {
		in   map[string]any
		want []string
	}{
		"somebody else's":   {map[string]any{"taskId": "1", "status": "in_progress"}, []string{"#1", "coder"}},
		"complete a free":   {map[string]any{"taskId": "3", "status": "completed"}, []string{"#3", "in_progress yaparak alabilirsin"}},
		"note only, a free": {map[string]any{"taskId": "3", "note": "selam"}, []string{"#3"}},
		"pending on a free": {map[string]any{"taskId": "3", "status": "pending"}, []string{"#3"}},
	} {
		res := call(t, update, c.in)
		if !res.IsError {
			t.Fatalf("%s accepted: %s", name, res.Output)
		}
		for _, w := range c.want {
			if !strings.Contains(res.Output, w) {
				t.Fatalf("%s: %q not in %s", name, w, res.Output)
			}
		}
	}
	if f.task(3).Owner != "" {
		t.Fatal("a refused call took the task")
	}
}

func TestWorkerDescriptionsSayWhenToClaim(t *testing.T) {
	f := newSharedToolsFixture(t)
	f.board("bir")
	call(t, f.invite, map[string]any{"agent_id": "coder", "task": "x"})
	desc := f.workerTools("coder")[ToolTaskUpdate].Schema().Description
	for _, want := range []string{"claim a free task", "pending, no owner, no open blocker", "one at a time", "only when your instructions ask you to take work from the board"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("TaskUpdate does not say %q: %s", want, desc)
		}
	}
	if strings.Contains(desc, "touch tasks that are not yours") {
		t.Fatalf("stale wording: %s", desc)
	}
	if !strings.Contains(taskIDsDescription, "leave tasks free") {
		t.Fatal("InviteAgent's task_ids text does not say the chat may leave tasks free")
	}
}
