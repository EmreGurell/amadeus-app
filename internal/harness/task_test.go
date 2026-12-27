package harness

import (
	"context"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// taskCall is one Task tool call and its result (a board snapshot).
func taskCall(id, name, input, output string, isError bool) []Message {
	return []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall(id, name, input)}},
		{Role: RoleTool, ToolCallID: id, ToolName: name, Content: output, IsError: isError},
	}
}

func bigBoard(tag string) string {
	return `{"tasks":[{"id":"1","subject":"` + strings.Repeat(tag, 3000) + `","status":"pending","blockedBy":[]}]}`
}

// Acceptance 7: pruning keeps the latest TaskList result and the latest
// result of any Task tool (both carry the board); older ones, failed ones and
// TaskStop's are pruned like any result.
func TestPruneKeepsTheLatestTaskBoard(t *testing.T) {
	// Results at 2 (older list), 4 (latest list), 6 (older write), 8 (latest
	// board), 10 (a failed update), 12 (TaskStop), 14 (Read).
	msgs := []Message{{Role: RoleUser, Content: "iş"}}
	msgs = append(msgs, taskCall("l0", tools.ToolTaskList, `{}`, bigBoard("a"), false)...)
	msgs = append(msgs, taskCall("l1", tools.ToolTaskList, `{}`, bigBoard("b"), false)...)
	msgs = append(msgs, taskCall("u0", tools.ToolTaskUpdate, `{}`, bigBoard("c"), false)...)
	msgs = append(msgs, taskCall("u1", tools.ToolTaskCreate, `{}`, bigBoard("d"), false)...)
	msgs = append(msgs, taskCall("u2", tools.ToolTaskUpdate, `{}`, strings.Repeat("e", 3000), true)...)
	msgs = append(msgs, taskCall("s0", tools.ToolTaskStop, `{}`, strings.Repeat("f", 3000), false)...)
	msgs = append(msgs, readCall("r", 3000)...)
	msgs = append(msgs, Message{Role: RoleAssistant, Content: "tamam"})
	out, changed := pruneToolResults(msgs, 0, 0, mediaCost{})
	if !changed {
		t.Fatal("nothing pruned")
	}
	for i, keep := range map[int]bool{2: false, 4: true, 6: false, 8: true, 10: false, 12: false, 14: false} {
		pruned := strings.HasPrefix(out[i].Content, prunedToolResultPrefix)
		if keep && pruned {
			t.Errorf("message %d (%s) pruned", i, msgs[i].ToolName)
		}
		if !keep && !pruned {
			t.Errorf("message %d (%s) kept", i, msgs[i].ToolName)
		}
	}
}

// A chat that kept a TodoWrite list before the gateway ran with -task-tools
// (the Task tools in TodoWrite's place): its old list earns no TodoWrite
// reminder and no TodoWrite block in a summary, since the tool is not there
// to call. With TodoWrite registered both are as before.
func TestNoTodoWriteNoTodoNotes(t *testing.T) {
	prior := []Message{{Role: RoleUser, Content: "üç adımlı iş"}}
	prior = append(prior, todoWrite("t1", todoThree)...)
	prior = append(prior, readSteps("r", 11)...)
	prior = append(prior, Message{Role: RoleAssistant, Content: "ara"})

	run := func(reg *tools.Registry) string {
		p := &snapshotProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "tamam"}}}
		l := newLoop(t, p, reg)
		if _, err := l.Run(context.Background(), RunRequest{SessionID: "s", Prompt: "devam", Messages: prior}, nil); err != nil {
			t.Fatal(err)
		}
		var all strings.Builder
		for _, m := range p.reqs[0].Messages {
			all.WriteString(m.Content)
		}
		return all.String()
	}
	if !hasReminder(run(todoRegistry())) {
		t.Fatal("with TodoWrite: no reminder (the fixture is wrong)")
	}
	without := tools.NewRegistry()
	without.Register(&echoTool{name: "Read"})
	for _, tool := range tools.NewTaskTools(nil) {
		without.Register(tool)
	}
	if hasReminder(run(without)) {
		t.Fatal("a TodoWrite reminder without TodoWrite")
	}

	compact := func(reg *tools.Registry) string {
		l := newLoop(t, &ctxProvider{}, reg)
		msgs := append(append([]Message{}, prior...), storedConversation(6, 2000, 200)[1:]...)
		res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: msgs}, nil)
		if err != nil || res.Stage != "summary" {
			t.Fatalf("compact = %+v, %v", res.Stage, err)
		}
		return res.Messages[0].Content
	}
	withReg, _ := bigRegistry(10, false)
	withReg.Register(tools.NewTodoWrite())
	if !strings.Contains(compact(withReg), todoBlockHeaderPrefix) {
		t.Fatal("with TodoWrite: no list block (the fixture is wrong)")
	}
	withoutReg, _ := bigRegistry(10, false)
	if strings.Contains(compact(withoutReg), todoBlockHeaderPrefix) {
		t.Fatal("a TodoWrite list block without TodoWrite")
	}
}

// Acceptance 7: several notes ride a summary, in the order given (the goal,
// then the task list); an empty one adds nothing.
func TestCompactionCarriesEveryNote(t *testing.T) {
	compact := func(opts ...Option) string {
		reg, _ := bigRegistry(10, false)
		l := newLoop(t, &ctxProvider{}, reg, opts...)
		msgs := storedConversation(6, 2000, 200)
		res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: msgs}, nil)
		if err != nil || res.Stage != "summary" || !res.Messages[0].Summary {
			t.Fatalf("compact = %+v, %v", res.Stage, err)
		}
		return res.Messages[0].Content
	}
	plain := compact()
	goal := "[Amadeus hedefi] x"
	tasks := "[Amadeus görev listesi] y"
	got := compact(WithCompactNote(func(context.Context) string { return goal }),
		WithCompactNote(func(context.Context) string { return "" }),
		WithCompactNote(func(context.Context) string { return tasks }))
	if got != plain+"\n\n"+goal+"\n\n"+tasks {
		t.Fatalf("summary with two notes:\n%s", got)
	}
}
