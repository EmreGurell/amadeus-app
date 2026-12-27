package memoryreview

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// H4.2d: skill suggestions. In the same answer as its memory proposals the
// model may name a task the person asked for that could come again. The task
// is only counted here (tasks.json). Once it was seen in TaskTimes different
// chats or days it is a suggestion: one notice in the chat, and a row on the
// Skills page from which the person opens the skill form with the text in it.
// Nothing here writes a skill, and nothing calls a model for it.

const (
	// TaskTimes is how many different chats or days make a task a suggestion.
	TaskTimes = 3
	// MaxTasks bounds tasks.json; maxShownTasks what the model is shown.
	MaxTasks      = 80
	maxShownTasks = 40
	// maxTasksPerReview bounds one answer.
	maxTasksPerReview = 2
	// TaskMemory: a task not seen for this long is forgotten, unless the
	// person answered it.
	TaskMemory = 60 * 24 * time.Hour

	maxTaskTitle = 80
	maxTaskSteps = 500
	maxTaskSeen  = 20
	// maxSkillNames and maxSkillName bound the skills the model is told of.
	maxSkillNames = 80
	maxSkillName  = 60

	// tasksWindow: a model loaded with a smaller window is not asked for
	// tasks; the memory files and the conversation need the room.
	tasksWindow = 16000

	tasksFile = "tasks.json"
)

// Task statuses. An answered task stays on file so that it is recognised and
// not suggested again.
const (
	TaskOpen      = "open"
	TaskDismissed = "dismissed"
	TaskDone      = "done"
)

// Task is one repeated piece of work. Title and Steps are the model's words;
// no quote of the conversation is kept.
type Task struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Steps  string `json:"steps"`
	Status string `json:"status"`
	// Seen are the chat and day pairs it was asked in, the newest last.
	Seen   []string  `json:"seen"`
	LastAt time.Time `json:"last_at"`
	// Noted: the chat was told of the suggestion.
	Noted bool `json:"noted,omitempty"`
	// Local: only ever named in chats on a local model. Its title is not
	// shown to a model that runs elsewhere.
	Local bool `json:"local,omitempty"`
}

func (t Task) suggested() bool { return t.Status == TaskOpen && len(t.Seen) >= TaskTimes }

type rawTask struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Steps    string `json:"steps"`
	Evidence string `json:"evidence"`
}

// taskList is tasks.json, read and written whole under mu.
type taskList struct {
	dir string
	now func() time.Time
	mu  sync.Mutex
}

type tasksBody struct {
	Tasks []Task `json:"tasks"`
}

func (l *taskList) read() ([]Task, error) {
	var body tasksBody
	if _, err := readJSON(l.dir, tasksFile, &body); err != nil {
		return nil, err
	}
	return body.Tasks, nil
}

// list is the tasks, the newest first, without the forgotten ones.
func (l *taskList) list() ([]Task, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tasks, err := l.read()
	if err != nil {
		return nil, err
	}
	return l.keep(tasks), nil
}

// keep sorts tasks newest first, drops the forgotten and bounds the rest: the
// oldest unanswered go first.
func (l *taskList) keep(tasks []Task) []Task {
	cutoff := l.now().Add(-TaskMemory)
	tasks = slices.DeleteFunc(tasks, func(t Task) bool { return t.Status == TaskOpen && t.LastAt.Before(cutoff) })
	slices.SortStableFunc(tasks, func(a, b Task) int { return b.LastAt.Compare(a.LastAt) })
	for len(tasks) > MaxTasks {
		drop := len(tasks) - 1
		for i := drop; i >= 0; i-- {
			if tasks[i].Status == TaskOpen {
				drop = i
				break
			}
		}
		tasks = slices.Delete(tasks, drop, drop+1)
	}
	return tasks
}

// see counts raw as asked for in chat today, and returns the task when it
// has just become a suggestion the chat was not told of.
func (l *taskList) see(raw rawTask, chat string, local bool) (*Task, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tasks, err := l.read()
	if err != nil {
		return nil, err
	}
	tasks = l.keep(tasks)
	now := l.now()
	i := slices.IndexFunc(tasks, func(t Task) bool { return raw.ID != "" && t.ID == raw.ID })
	if i < 0 {
		i = slices.IndexFunc(tasks, func(t Task) bool { return raw.Title != "" && foldText(t.Title) == foldText(raw.Title) })
	}
	if i < 0 {
		if raw.Title == "" || raw.Steps == "" {
			return nil, nil
		}
		tasks = append(tasks, Task{ID: newRecordID(), Title: raw.Title, Status: TaskOpen, Local: local})
		i = len(tasks) - 1
	}
	t := &tasks[i]
	t.Local = t.Local && local
	// The fullest account stays: a later chat often says only "as before".
	if utf8.RuneCountInString(raw.Steps) > utf8.RuneCountInString(t.Steps) {
		t.Steps = raw.Steps
	}
	t.LastAt = now
	if key := chat + " " + now.Local().Format(time.DateOnly); !slices.Contains(t.Seen, key) {
		t.Seen = append(t.Seen, key)
		t.Seen = t.Seen[max(0, len(t.Seen)-maxTaskSeen):]
	}
	var fresh *Task
	if t.suggested() && !t.Noted {
		t.Noted = true
		copied := *t
		fresh = &copied
	}
	if err := writeJSONAtomic(l.dir, tasksFile, tasksBody{Tasks: l.keep(tasks)}); err != nil {
		return nil, err
	}
	return fresh, nil
}

// answer is the person's word on a suggestion.
func (l *taskList) answer(id, status string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tasks, err := l.read()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(tasks, func(t Task) bool { return t.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	if tasks[i].Status == status {
		return nil
	}
	tasks[i].Status = status
	return writeJSONAtomic(l.dir, tasksFile, tasksBody{Tasks: tasks})
}

// checkTask cleans raw and says whether it may be counted: the person asked
// for it in this very input, and its text is one plain line without a secret.
func checkTask(raw rawTask, chk checker) (rawTask, bool) {
	raw.ID, raw.Title, raw.Steps = strings.TrimSpace(raw.ID), strings.TrimSpace(raw.Title), strings.TrimSpace(raw.Steps)
	if !chk.quoted(raw.Evidence) {
		return raw, false
	}
	if raw.Title != "" && (utf8.RuneCountInString(raw.Title) > maxTaskTitle || checkLine(raw.Title) != "") {
		return raw, false
	}
	if raw.Steps != "" && (utf8.RuneCountInString(raw.Steps) > maxTaskSteps || checkLine(raw.Steps) != "") {
		return raw, false
	}
	return raw, raw.ID != "" || raw.Title != "" && raw.Steps != ""
}

// recordTasks counts the tasks of one answer. It is a side line of the
// review: a failure is logged and changes nothing else. Like every write it
// looks at the switch and the policy under commitMu.
func (r *reviewer) recordTasks(ctx context.Context, job Job, local bool, data json.RawMessage, haystack []string) {
	if len(data) == 0 || r.tasks == nil {
		return
	}
	var raws []rawTask
	if err := json.Unmarshal(data, &raws); err != nil {
		r.log("memoryreview: tekrarlanan iş listesi okunamadı")
		return
	}
	var fresh []Task
	func() {
		r.changes.commitMu.Lock()
		defer r.changes.commitMu.Unlock()
		if ctx.Err() != nil || !r.enabled() {
			return
		}
		if _, ok := r.backend.Writable(job); !ok {
			return
		}
		for _, raw := range raws[:min(len(raws), maxTasksPerReview)] {
			raw, ok := checkTask(raw, checker{haystack: haystack})
			if !ok {
				continue
			}
			t, err := r.tasks.see(raw, job.ChatID, local)
			if err != nil {
				r.log("memoryreview: %s işlenemedi: %v", tasksFile, classOf(err))
				return
			}
			if t != nil {
				fresh = append(fresh, *t)
			}
		}
	}()
	for _, t := range fresh {
		r.backend.Suggest(job, t)
	}
}

// Suggestion is a task as the person sees it on the Skills page.
type Suggestion struct {
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Steps  string    `json:"steps"`
	Times  int       `json:"times"`
	LastAt time.Time `json:"last_at"`
}

// suggestions is the tasks waiting for the person's word.
func (l *taskList) suggestions() ([]Suggestion, error) {
	tasks, err := l.list()
	if err != nil {
		return nil, err
	}
	var out []Suggestion
	for _, t := range tasks {
		if t.suggested() {
			out = append(out, Suggestion{ID: t.ID, Title: t.Title, Steps: t.Steps, Times: len(t.Seen), LastAt: t.LastAt})
		}
	}
	return out, nil
}

// AnswerSuggestion records the person's word: TaskDismissed (not wanted) or
// TaskDone (made into a skill). ErrNotFound for an unknown task.
func (s *Service) AnswerSuggestion(id, status string) error {
	if status != TaskDismissed && status != TaskDone {
		return ErrNotFound
	}
	return s.tasks.answer(id, status)
}
