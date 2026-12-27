package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	todoMaxItems         = 50
	todoMaxContentChars  = 500
	todoStatusPending    = "pending"
	todoStatusInProgress = "in_progress"
	todoStatusCompleted  = "completed"
)

// TodoWrite statuses, for readers of a list outside the tool (the native
// loop's reminder and compaction, H2.9e).
const (
	TodoStatusPending    = todoStatusPending
	TodoStatusInProgress = todoStatusInProgress
	TodoStatusCompleted  = todoStatusCompleted
)

// TodoItem is one entry of a TodoWrite list.
type TodoItem struct {
	Content    string
	Status     string
	ActiveForm string
}

// Open reports whether the item is still to be done (pending or in_progress).
func (t TodoItem) Open() bool { return t.Status != todoStatusCompleted }

// ParseTodoWrite decodes a TodoWrite input with exactly the rules Execute
// applies; false when Execute would reject it. The tool keeps no state: the
// current list is the input of the latest call that passed (H2.9e).
func ParseTodoWrite(input json.RawMessage) ([]TodoItem, bool) {
	var in struct {
		Todos []todoWriteEntry `json:"todos"`
	}
	if _, ok := decode(input, &in); !ok {
		return nil, false
	}
	if _, _, ok := validateTodoEntries(in.Todos); !ok {
		return nil, false
	}
	out := make([]TodoItem, len(in.Todos))
	for i, e := range in.Todos {
		out[i] = TodoItem{Content: *e.Content, Status: *e.Status}
		if len(e.ActiveForm) > 0 {
			_ = json.Unmarshal(e.ActiveForm, &out[i].ActiveForm)
		}
	}
	return out, true
}

type todoWriteTool struct{}

type todoWriteEntry struct {
	Content    *string         `json:"content"`
	Status     *string         `json:"status"`
	ActiveForm json.RawMessage `json:"active_form"`
}

// NewTodoWrite builds the TodoWrite tool.
func NewTodoWrite() Tool { return &todoWriteTool{} }

func (t *todoWriteTool) Name() string { return ToolTodoWrite }

// ReadOnly implements ReadOnlyTool.
func (t *todoWriteTool) ReadOnly() bool { return true }

func (t *todoWriteTool) Schema() Schema {
	return Schema{
		Name:        ToolTodoWrite,
		Description: "Çok adımlı işlerde görev listesini tutar. Her durum değişikliğinde TAM listeyi gönder; kullanıcı ilerlemeyi canlı görür. Aynı anda yalnız bir madde in_progress olsun; bir madde bitince hemen completed yap. Tek adımlı işlerde kullanma.",
		Parameters: json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "todos": {
      "type": "array",
      "minItems": 1,
      "maxItems": %d,
      "items": {
        "type": "object",
        "properties": {
          "content": {"type": "string", "minLength": 1, "maxLength": %d},
          "status": {"type": "string", "enum": ["%s", "%s", "%s"]},
          "active_form": {"type": "string", "description": "in_progress durumunda gösterilecek şimdiki zaman hali"}
        },
        "required": ["content", "status"],
        "additionalProperties": false
      }
    }
  },
  "required": ["todos"],
  "additionalProperties": false
}`, todoMaxItems, todoMaxContentChars, todoStatusPending, todoStatusInProgress, todoStatusCompleted)),
	}
}

func (t *todoWriteTool) Execute(_ context.Context, input json.RawMessage) Result {
	var in struct {
		Todos []todoWriteEntry `json:"todos"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	completed, res, ok := validateTodoEntries(in.Todos)
	if !ok {
		return res
	}
	return Ok(fmt.Sprintf("%d/%d tamamlandı", completed, len(in.Todos)))
}

func validateTodoEntries(todos []todoWriteEntry) (int, Result, bool) {
	if todos == nil {
		return 0, Fail(ClassInvalidInput, "todos zorunlu olmalı"), false
	}
	if len(todos) == 0 {
		return 0, Fail(ClassInvalidInput, "todos boş olamaz"), false
	}
	if len(todos) > todoMaxItems {
		return 0, Fail(ClassInvalidInput, "en fazla %d görev olabilir, %d verildi", todoMaxItems, len(todos)), false
	}

	completed := 0
	inProgress := 0
	for i, todo := range todos {
		status, res, ok := validateTodoEntry(todo, i)
		if !ok {
			return 0, res, false
		}
		switch status {
		case todoStatusPending:
		case todoStatusInProgress:
			inProgress++
		case todoStatusCompleted:
			completed++
		}
	}
	if inProgress > 1 {
		return 0, Fail(ClassInvalidInput, "en fazla bir görev in_progress olabilir"), false
	}
	return completed, Result{}, true
}

func validateTodoEntry(todo todoWriteEntry, index int) (string, Result, bool) {
	if todo.Content == nil || strings.TrimSpace(*todo.Content) == "" {
		return "", Fail(ClassInvalidInput, "todos[%d].content boş olamaz", index), false
	}
	if utf8.RuneCountInString(*todo.Content) > todoMaxContentChars {
		return "", Fail(ClassInvalidInput, "todos[%d].content en fazla %d karakter olabilir", index, todoMaxContentChars), false
	}
	if todo.Status == nil {
		return "", Fail(ClassInvalidInput, "todos[%d].status zorunlu", index), false
	}
	switch *todo.Status {
	case todoStatusPending, todoStatusInProgress, todoStatusCompleted:
	default:
		return "", Fail(ClassInvalidInput, "todos[%d].status geçersiz: %q", index, *todo.Status), false
	}
	if len(todo.ActiveForm) > 0 {
		var activeForm string
		if bytes.Equal(bytes.TrimSpace(todo.ActiveForm), []byte("null")) || json.Unmarshal(todo.ActiveForm, &activeForm) != nil {
			return "", Fail(ClassInvalidInput, "todos[%d].active_form string olmalı", index), false
		}
	}
	return *todo.Status, Result{}, true
}
