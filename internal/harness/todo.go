package harness

import (
	"fmt"
	"strconv"
	"strings"

	"amadeus/internal/harness/tools"
)

// TodoWrite in the native loop (H2.9e). The tool keeps no state: the current
// list is the input of the latest TodoWrite call in the conversation that
// passed validation (currentTodos). Nothing new is stored. Three things read
// that list:
//
//   - the reminder: when the list still has open items and the model has not
//     touched it for todoReminderSteps steps in the turn it was written in,
//     the next request carries a short note at the end of that step's last
//     tool result (todoReminders);
//   - pruning: the latest call's result is never pruned (it is a line long;
//     the call's input lives in the assistant message, which pruning never
//     touches);
//   - a summary: when the latest call falls in the summarized part and items
//     are still open, the summary block repeats the open items
//     (todoBlock), and a later reader takes the list from that block - only
//     from a block carrying Message.Summary.
//
// The reminder is derived, not stored: every request recomputes it from the
// conversation's structure (assistant tool calls, results, user messages), so
// a resend, a resumed approval or a retried turn renders the same bytes at the
// same place, the stored conversation, events, history and transcripts never
// contain it, and the system prompt and tool list stay as they are. The
// request log does hold it: it records each request exactly as it was sent.
const (
	// todoReminderSteps: a model step is one assistant answer that asked for
	// tools. After this many steps without a successful TodoWrite, while
	// items are open, a note goes out; then again every as many steps.
	// Kimi reminds after 10 steps, omp after 12 mutating results; ten is
	// long enough for a real sub-task between two updates (read, edit, test
	// a few times) and short enough that a finished item does not sit
	// unmarked for most of a turn.
	todoReminderSteps = 10
	// todoReminderMaxPerTurn caps the notes of one user turn: omp's limit.
	// A model that ignored two notes is not helped by a third, and every
	// note costs context.
	todoReminderMaxPerTurn = 2
)

// todoReminderNote is the note; %d open items, %d steps since the last
// update. It names neither the items nor the list: the model wrote them.
const todoReminderNote = "[Amadeus hatırlatma: görev listende %d açık madde var ve %d adımdır TodoWrite ile güncellenmedi. " +
	"Biten maddeyi completed yap ya da listeyi güncelle (tam liste).]"

// todoBlockHeader opens the list a summary block repeats; %d is how many
// items were completed. It is also how a later reader finds the block, so
// its wording must stay stable.
const (
	todoBlockHeaderPrefix = "Görev listesi (özetten önceki son TodoWrite; tamamlanan: "
	todoBlockHeaderSuffix = "). Güncellerken TodoWrite ile tam listeyi gönder:"
	todoBlockItemPrefix   = "- ["
)

// todoList is a TodoWrite list as far as it is known: in full from a call;
// from a summary block only the open items, completed ones as a count.
type todoList struct {
	items           []tools.TodoItem
	hiddenCompleted int
}

func (t todoList) open() []tools.TodoItem {
	var out []tools.TodoItem
	for _, it := range t.items {
		if it.Open() {
			out = append(out, it)
		}
	}
	return out
}

func (t todoList) completed() int {
	n := t.hiddenCompleted
	for _, it := range t.items {
		if !it.Open() {
			n++
		}
	}
	return n
}

// todoSource is where the current list was read from.
type todoSource struct {
	list  todoList
	found bool
	// msg is the index of the assistant message carrying the call, or of
	// the summary block; result is the index of the call's tool result, -1
	// for a summary block.
	msg, result int
}

// currentTodos returns the current TodoWrite list of a conversation: the
// input of the latest call whose result is not an error and whose input the
// tool accepts, or the list a summary block repeats when no such call follows
// it. A call whose result was pruned still counts (the input is intact). A
// summary block without a list means the summarized list had nothing open, or
// there was none: no list then. Not found when there is no list at all.
func currentTodos(messages []Message) todoSource {
	src, _ := walkTodos(messages)
	return src
}

// todoReminders returns, by message index, the note each tool result carries
// in a request (see the package comment above); nil when none.
func todoReminders(messages []Message) map[int]string {
	_, notes := walkTodos(messages)
	return notes
}

// walkTodos reads the conversation once, front to back: the current list and
// the reminder notes. Only structure is read - roles, tool calls and their
// results' error flag, MidTurn, the Summary mark and the marked summary's
// list - never a tool result's text, so pruning a result changes neither.
//
// A summary block is trusted only with Message.Summary: a user message (or
// anything pasted into one) that merely starts with the summary header is an
// ordinary user message and changes no list. A summary saved before the mark
// existed is read the same way - its list is not read back, only TodoWrite
// calls after it count - so an unmarked summary can never be forged into a
// list.
//
// A turn starts at a user message that is neither MidTurn nor a marked
// summary. Notes come only in the turn the current list was written in (its
// call, or the summary that repeated it): once the user moved on with a new
// message, an old open list is likely abandoned, and nagging the model about
// it in an unrelated turn costs context for nothing; when the model writes
// the list again in the new turn, the rule applies again. So the step count
// effectively runs within one turn. The notes of a turn are capped. A summary
// block restarts the step count (it has just shown the list), so a turn
// compacted in the middle can get its notes again only after another
// todoReminderSteps steps.
func walkTodos(messages []Message) (todoSource, map[int]string) {
	results := map[string]int{}
	for i, m := range messages {
		if m.Role == RoleTool && m.ToolCallID != "" {
			results[m.ToolCallID] = i
		}
	}
	src := todoSource{msg: -1, result: -1}
	var notes map[int]string
	steps, given := 0, 0
	// turn counts user turns; listTurn is the turn the current list was
	// written in.
	turn, listTurn := 0, -1
	for i, m := range messages {
		switch {
		case m.Role == RoleUser && m.Summary:
			list, ok := parseTodoBlock(m.Content)
			src = todoSource{list: list, found: ok, msg: i, result: -1}
			listTurn = turn
			steps = 0
		case m.Role == RoleUser && !m.MidTurn:
			turn++
			given = 0
		case m.Role == RoleAssistant && len(m.ToolCalls) > 0:
			updated := false
			for _, c := range m.ToolCalls {
				if tools.CanonicalToolName(c.Name) != tools.ToolTodoWrite {
					continue
				}
				r, ok := results[c.ID]
				if !ok || messages[r].IsError {
					continue
				}
				items, ok := tools.ParseTodoWrite(c.Input)
				if !ok {
					continue
				}
				src = todoSource{list: todoList{items: items}, found: true, msg: i, result: r}
				listTurn = turn
				updated = true
			}
			if updated {
				steps = 0
				continue
			}
			steps++
			if !src.found || listTurn != turn || steps%todoReminderSteps != 0 || given >= todoReminderMaxPerTurn {
				continue
			}
			open := len(src.list.open())
			last := lastResultOf(messages, i)
			if open == 0 || last < 0 {
				continue
			}
			if notes == nil {
				notes = map[int]string{}
			}
			notes[last] = fmt.Sprintf(todoReminderNote, open, steps)
			given++
		}
	}
	return src, notes
}

// lastResultOf is the index of the last tool result answering the assistant
// message at i (results follow it directly; user messages that joined the
// turn after them do not belong to it); -1 when none is in yet.
func lastResultOf(messages []Message, i int) int {
	last := -1
	for j := i + 1; j < len(messages) && messages[j].Role == RoleTool; j++ {
		last = j
	}
	return last
}

// withTodoReminders returns messages with each reminder note appended to its
// tool result; messages itself is never modified, and comes back as it is
// when there is no note.
func withTodoReminders(messages []Message) []Message {
	notes := todoReminders(messages)
	if len(notes) == 0 {
		return messages
	}
	out := make([]Message, len(messages))
	copy(out, messages)
	for i, note := range notes {
		if out[i].Content == "" {
			out[i].Content = note
		} else {
			out[i].Content += "\n\n" + note
		}
	}
	return out
}

// estimateRequestMessages estimates msgs with their reminder notes, the way
// a request carries them: compaction compares and decides on what the
// provider would get, not on the stored conversation.
func estimateRequestMessages(msgs []Message, mc mediaCost) int {
	return estimateMessages(withTodoReminders(withMemoryNotes(msgs)), mc)
}

// summarizedTodos is the list a summary block repeats: the current list when
// it was read from the summarized part (head; the tail would carry its call
// verbatim) and still has open items; not found otherwise.
func summarizedTodos(messages []Message, cut int) (todoList, bool) {
	src := currentTodos(messages)
	if !src.found || src.msg >= cut || len(src.list.open()) == 0 {
		return todoList{}, false
	}
	return src.list, true
}

// todoBlock renders the list a summary block repeats: the open items with
// their status, completed ones as a count; "" when nothing is open. An item's
// line breaks become spaces, so every item stays one line and the block can
// be read back (parseTodoBlock).
func todoBlock(list todoList) string {
	open := list.open()
	if len(open) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(todoBlockHeaderPrefix + strconv.Itoa(list.completed()) + todoBlockHeaderSuffix + "\n")
	for _, it := range open {
		b.WriteString(todoBlockItemPrefix + it.Status + "] " + strings.Join(strings.Fields(it.Content), " ") + "\n")
	}
	return b.String()
}

// parseTodoBlock reads the list back from a summary block; false when the
// block has none. Only the part before the summary text is looked at: the
// model wrote that text, and a line in it that looks like the header is not
// the list.
func parseTodoBlock(content string) (todoList, bool) {
	head, _, _ := strings.Cut(content, "\n<özet>\n")
	lines := strings.Split(head, "\n")
	for i, line := range lines {
		rest, ok := strings.CutPrefix(line, todoBlockHeaderPrefix)
		if !ok {
			continue
		}
		num, ok := strings.CutSuffix(rest, todoBlockHeaderSuffix)
		if !ok {
			return todoList{}, false
		}
		completed, err := strconv.Atoi(num)
		if err != nil || completed < 0 {
			return todoList{}, false
		}
		list := todoList{hiddenCompleted: completed}
		for _, item := range lines[i+1:] {
			body, ok := strings.CutPrefix(item, todoBlockItemPrefix)
			if !ok {
				break
			}
			status, text, ok := strings.Cut(body, "] ")
			if !ok || (status != tools.TodoStatusPending && status != tools.TodoStatusInProgress) {
				break
			}
			list.items = append(list.items, tools.TodoItem{Content: text, Status: status})
		}
		return list, len(list.items) > 0
	}
	return todoList{}, false
}

// todoWriteOffered reports whether the session offers TodoWrite. A session
// with the Task tools in its place (H2.9f) does not: an old TodoWrite list in
// its conversation then earns neither a reminder nor a summary block, which
// would tell the model to call a tool it does not have.
func (l *Loop) todoWriteOffered() bool {
	_, ok := l.registry.Get(tools.ToolTodoWrite)
	return ok
}

// latestTaskBoards are the indexes of the results pruning keeps for the Task
// tools (H2.9f, the family that replaces TodoWrite with -task-tools): the
// latest successful TaskList result, and the latest successful result of any
// Task tool - each carries the whole board, so the newest one is what the
// list is now. At most two; TaskStop (background jobs) is not one of them.
// The board itself lives in the store, so nothing here is read back.
func latestTaskBoards(messages []Message) []int {
	var out []int
	list, latest := -1, -1
	for i := len(messages) - 1; i >= 0 && (list < 0 || latest < 0); i-- {
		m := messages[i]
		if m.Role != RoleTool || m.IsError || !tools.CarriesTaskBoard(m.ToolName) {
			continue
		}
		if latest < 0 {
			latest = i
			out = append(out, i)
		}
		if list < 0 && strings.TrimPrefix(m.ToolName, tools.BridgeToolPrefix) == tools.ToolTaskList {
			list = i
			if i != latest {
				out = append(out, i)
			}
		}
	}
	return out
}
