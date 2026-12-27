package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestTodoWriteAcceptsValidList(t *testing.T) {
	tool := NewTodoWrite()
	res := tool.Execute(context.Background(), json.RawMessage(`{"todos":[{"content":"İstekleri incele","status":"completed"},{"content":"Aracı uygula","status":"in_progress","active_form":"Aracı uyguluyor"}]}`))
	if res.IsError {
		t.Fatalf("TodoWrite rejected a valid list: %s", res.Output)
	}
}

func TestTodoWriteRejectsEmptyList(t *testing.T) {
	res := NewTodoWrite().Execute(context.Background(), json.RawMessage(`{"todos":[]}`))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("TodoWrite empty list = %+v, want invalid_input", res)
	}
}

func TestTodoWriteRejectsInvalidStatus(t *testing.T) {
	res := NewTodoWrite().Execute(context.Background(), json.RawMessage(`{"todos":[{"content":"Görevi yap","status":"working"}]}`))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("TodoWrite invalid status = %+v, want invalid_input", res)
	}
}

func TestTodoWriteAllowsAtMostOneInProgress(t *testing.T) {
	res := NewTodoWrite().Execute(context.Background(), json.RawMessage(`{"todos":[{"content":"Birinci görev","status":"in_progress"},{"content":"İkinci görev","status":"in_progress"}]}`))
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("TodoWrite multiple in_progress = %+v, want invalid_input", res)
	}
}

func TestTodoWriteRejectsLongContent(t *testing.T) {
	content, err := json.Marshal(strings.Repeat("ğ", todoMaxContentChars+1))
	if err != nil {
		t.Fatal(err)
	}
	input := append([]byte(`{"todos":[{"content":`), content...)
	input = append(input, []byte(`,"status":"pending"}]}`)...)
	res := NewTodoWrite().Execute(context.Background(), input)
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("TodoWrite long content = %+v, want invalid_input", res)
	}
}

func TestTodoWriteReturnsCompletedSummary(t *testing.T) {
	res := NewTodoWrite().Execute(context.Background(), json.RawMessage(`{"todos":[{"content":"Bir","status":"completed"},{"content":"İki","status":"pending"},{"content":"Üç","status":"completed"}]}`))
	if res.IsError {
		t.Fatalf("TodoWrite summary call failed: %s", res.Output)
	}
	if res.Output != "2/3 tamamlandı" {
		t.Fatalf("TodoWrite summary = %q, want %q", res.Output, "2/3 tamamlandı")
	}
}

// ParseTodoWrite accepts exactly what Execute accepts and returns the list.
func TestParseTodoWriteMatchesExecute(t *testing.T) {
	for _, input := range []string{
		`{"todos":[{"content":"Bir","status":"completed"},{"content":"İki","status":"in_progress","active_form":"İkiyi yapıyor"}]}`,
		`{"todos":[]}`,
		`{"todos":[{"content":"a","status":"working"}]}`,
		`{"todos":[{"content":"a","status":"in_progress"},{"content":"b","status":"in_progress"}]}`,
		`{"todos":[{"content":"a","status":"pending","extra":1}]}`,
		`{"todos":[{"content":"a","status":"pending","active_form":null}]}`,
		`not json`,
	} {
		_, ok := ParseTodoWrite(json.RawMessage(input))
		res := NewTodoWrite().Execute(context.Background(), json.RawMessage(input))
		if ok == res.IsError {
			t.Fatalf("%s: parse ok=%v, execute error=%v", input, ok, res.IsError)
		}
	}
	items, ok := ParseTodoWrite(json.RawMessage(`{"todos":[{"content":"Bir","status":"completed"},{"content":"İki","status":"in_progress","active_form":"İkiyi yapıyor"}]}`))
	if !ok || len(items) != 2 || items[1] != (TodoItem{Content: "İki", Status: TodoStatusInProgress, ActiveForm: "İkiyi yapıyor"}) || items[0].Open() || !items[1].Open() {
		t.Fatalf("items = %+v", items)
	}
}

// The description states the rules a model needs: multi-step only, the full
// list on every change, one in_progress, mark done at once.
func TestTodoWriteDescriptionStatesTheRules(t *testing.T) {
	d := NewTodoWrite().Schema().Description
	for _, rule := range []string{"Çok adımlı", "TAM listeyi", "yalnız bir madde in_progress", "bitince hemen completed", "Tek adımlı işlerde kullanma"} {
		if !strings.Contains(d, rule) {
			t.Fatalf("description lacks %q: %s", rule, d)
		}
	}
}
