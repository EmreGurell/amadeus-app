package memoryreview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tasksAnswer(tasks ...rawTask) string {
	b, _ := json.Marshal(map[string]any{"edits": []rawEdit{}, "tasks": tasks})
	return string(b)
}

func weekly() rawTask {
	return rawTask{Title: "Haftalık satış raporu", Steps: "Tablodan topla, geçen haftayla karşılaştır, kısa özet yaz.", Evidence: evidenceText}
}

func (r *rig) reviewIn(chat string) {
	r.t.Helper()
	r.person(chat, Threshold)
	r.clock.Advance(Silence)
	r.settle()
}

func (r *rig) suggestions() []Suggestion {
	r.t.Helper()
	v, err := r.svc.View()
	if err != nil {
		r.t.Fatal(err)
	}
	return v.Suggestions
}

func TestATaskSeenInThreeChatsBecomesASuggestionOnce(t *testing.T) {
	r := newRig(t)
	r.be.answer = tasksAnswer(weekly())
	r.reviewIn("c1")
	r.reviewIn("c1") // the same chat on the same day is one
	r.reviewIn("c2")
	if got := r.suggestions(); len(got) != 0 || len(r.be.suggested) != 0 {
		t.Fatalf("suggested after two: %+v %q", got, r.be.suggested)
	}
	// The model recognises it and gives the id only.
	tasks, err := r.svc.tasks.list()
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	if !strings.Contains(r.be.lastPrompt, "Haftalık satış raporu") {
		t.Fatal("the model is not shown the known task")
	}
	r.be.answer = tasksAnswer(rawTask{ID: tasks[0].ID, Steps: "Aynı şekilde yap.", Evidence: evidenceText})
	r.reviewIn("c3")
	got := r.suggestions()
	if len(got) != 1 || got[0].Times != 3 || got[0].Steps != weekly().Steps {
		t.Fatalf("suggestions = %+v", got)
	}
	r.reviewIn("c4")
	if len(r.be.suggested) != 1 {
		t.Fatalf("the chat was told %d times", len(r.be.suggested))
	}
	// Not wanted: gone, and it does not come back.
	if err := r.svc.AnswerSuggestion(got[0].ID, TaskDismissed); err != nil {
		t.Fatal(err)
	}
	r.reviewIn("c5")
	if got := r.suggestions(); len(got) != 0 || len(r.be.suggested) != 1 {
		t.Fatal("a dismissed suggestion came back")
	}
	if err := r.svc.AnswerSuggestion("none", TaskDone); err != ErrNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestTheSameChatOnThreeDaysCounts(t *testing.T) {
	r := newRig(t)
	r.be.answer = tasksAnswer(weekly())
	for range 3 {
		r.reviewIn("c1")
		r.clock.Advance(25 * time.Hour)
	}
	if got := r.suggestions(); len(got) != 1 {
		t.Fatalf("suggestions = %+v", got)
	}
}

func TestTasksThatDoNotHoldAreNotCounted(t *testing.T) {
	for name, raw := range map[string]rawTask{
		"not the person's words": {Title: "Rapor", Steps: "Topla ve yaz.", Evidence: "Tamam, Türkçe yazacağım."},
		"no steps":               {Title: "Rapor", Evidence: evidenceText},
		"two lines":              {Title: "Rapor", Steps: "Topla\nyaz", Evidence: evidenceText},
		"long title":             {Title: strings.Repeat("r", maxTaskTitle+1), Steps: "Topla ve yaz.", Evidence: evidenceText},
		"unknown id":             {ID: "yok", Evidence: evidenceText},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.be.answer = tasksAnswer(raw)
			r.runReview()
			if tasks, err := r.svc.tasks.list(); err != nil || len(tasks) != 0 {
				t.Fatalf("tasks = %+v, %v", tasks, err)
			}
		})
	}
}

func TestABadTaskListCostsNoEdit(t *testing.T) {
	r := newRig(t)
	edit, _ := json.Marshal(addEdit("shared", "USER", "Kullanıcı Türkçe yanıt ister."))
	r.be.answer = `{"edits":[` + string(edit) + `],"tasks":"yok"}`
	r.runReview()
	if recs, _ := r.svc.changes.list(); len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
}

func TestReadOnlyMemoryCountsNoTask(t *testing.T) {
	r := newRig(t)
	r.be.answer = tasksAnswer(weekly())
	r.be.block = make(chan struct{})
	done := make(chan struct{})
	go func() { r.runReview(); close(done) }()
	r.waitFor("the call", func() bool { _, _, n := r.be.counts(); return n == 1 })
	r.be.mu.Lock()
	r.be.view.ReadOnly = true
	r.be.mu.Unlock()
	close(r.be.block)
	<-done
	if tasks, _ := r.svc.tasks.list(); len(tasks) != 0 {
		t.Fatalf("tasks = %+v", tasks)
	}
}

func TestOldOpenTasksAreForgottenAndAnsweredOnesKept(t *testing.T) {
	r := newRig(t)
	l := r.svc.tasks
	at := r.clock.Now().Add(-TaskMemory - time.Hour)
	if err := writeJSONAtomic(l.dir, tasksFile, tasksBody{Tasks: []Task{
		{ID: "a", Title: "eski", Status: TaskOpen, LastAt: at}, {ID: "b", Title: "istenmedi", Status: TaskDismissed, LastAt: at}}}); err != nil {
		t.Fatal(err)
	}
	tasks, err := l.list()
	if err != nil || len(tasks) != 1 || tasks[0].ID != "b" {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	var many []Task
	for i := range MaxTasks + 5 {
		many = append(many, Task{ID: string(rune('a' + i)), Status: TaskOpen, LastAt: r.clock.Now()})
	}
	many = append(many, Task{ID: "keep", Status: TaskDone, LastAt: at})
	kept := l.keep(many)
	if len(kept) != MaxTasks || kept[len(kept)-1].ID != "keep" {
		t.Fatalf("kept %d, last %q", len(kept), kept[len(kept)-1].ID)
	}
}

func TestABrokenTaskFileDoesNotBreakTheReviewOrThePage(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, tasksFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.be.answer = tasksAnswer(weekly())
	r.runReview()
	if l := r.last(); l == nil || l.Result != ResultEmpty {
		t.Fatalf("last = %+v", l)
	}
	if got := r.suggestions(); len(got) != 0 {
		t.Fatalf("suggestions = %+v", got)
	}
}

func TestATaskOfALocalChatIsNotShownToAModelElsewhere(t *testing.T) {
	r := newRig(t)
	l := r.svc.tasks
	raw := weekly()
	if _, err := l.see(raw, "c1", true); err != nil {
		t.Fatal(err)
	}
	shown := func(brand string) int { return len(r.svc.rv.known(Target{Brand: brand}).Tasks) }
	if shown("claude") != 0 || shown("ollama") != 1 {
		t.Fatalf("claude sees %d, ollama %d", shown("claude"), shown("ollama"))
	}
	// Asked for in a Claude chat too: no secret from it any more.
	if _, err := l.see(raw, "c2", false); err != nil {
		t.Fatal(err)
	}
	if shown("claude") != 1 {
		t.Fatal("still hidden")
	}
}

func TestTwoSuggestionsOfOneReviewAreBothTold(t *testing.T) {
	r := newRig(t)
	other := weekly()
	other.Title = "Fatura kontrolü"
	r.be.answer = tasksAnswer(weekly(), other)
	r.reviewIn("c1")
	r.reviewIn("c2")
	r.reviewIn("c3")
	if len(r.be.suggested) != 2 {
		t.Fatalf("told %q", r.be.suggested)
	}
}

func TestASmallWindowIsNotAskedForTasks(t *testing.T) {
	small, big := systemFor(8192), systemFor(0)
	if strings.Contains(small, "tasks") || !strings.Contains(big, "known tasks") || strings.Contains(small+big, "{{") {
		t.Fatal("wrong instruction")
	}
	r := newRig(t)
	prompt, err := userPrompt(nil, r.svc.rv.known(Target{ContextTokens: 8192, Skills: []string{"a"}}), nil)
	if err != nil || strings.Contains(prompt, "Skills") {
		t.Fatalf("%q %v", prompt, err)
	}
}
