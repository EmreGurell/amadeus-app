package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

func terminalQuestions(t *testing.T) []tools.Question {
	t.Helper()
	qs, err := tools.ParseQuestions(json.RawMessage(`{"questions":[
 {"question":"Hangi veritabanı?","header":"Veritabanı","multiSelect":false,"options":[
   {"label":"SQLite (Önerilen)","description":"Tek dosya"},{"label":"Postgres","description":"Sunucu"}]},
 {"question":"Hangi testler?","header":"Testler","multiSelect":true,"options":[
   {"label":"Birim","description":""},{"label":"Uçtan uca","description":""},{"label":"Yük","description":""}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return qs
}

func TestTerminalAsksQuestionsInTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		input string
		want  map[string]any
	}{
		"numbers":              {"2\n1,3\n", map[string]any{"Hangi veritabanı?": "Postgres", "Hangi testler?": []string{"Birim", "Yük"}}},
		"free text":            {"MySQL\nhepsi\n", map[string]any{"Hangi veritabanı?": "MySQL", "Hangi testler?": []string{"hepsi"}}},
		"typo again":           {"5\n1,1\n1\n2\n", map[string]any{"Hangi veritabanı?": "SQLite (Önerilen)", "Hangi testler?": []string{"Uçtan uca"}}},
		"two picks for single": {"1,2\n1\n3\n", map[string]any{"Hangi veritabanı?": "SQLite (Önerilen)", "Hangi testler?": []string{"Yük"}}},
	} {
		t.Run(name, func(t *testing.T) {
			asker, out := newAsker(tc.input)
			got, err := asker.AskQuestions(context.Background(), "c1", terminalQuestions(t))
			if err != nil {
				t.Fatal(err)
			}
			if got.Dismissed || !reflect.DeepEqual(got.Answers, tc.want) {
				t.Fatalf("answers = %#v, want %#v", got, tc.want)
			}
			for _, want := range []string{"Soru 1/2 [Veritabanı]: Hangi veritabanı?", "[1] SQLite (Önerilen)", "Soru 2/2 [Testler]", "virgülle"} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output lacks %q:\n%s", want, out.String())
				}
			}
		})
	}
}

// An empty line closes the questions; the model is told and carries on.
func TestTerminalEmptyLineDismissesQuestions(t *testing.T) {
	asker, _ := newAsker("1\n\n")
	got, err := asker.AskQuestions(context.Background(), "c1", terminalQuestions(t))
	if err != nil || !got.Dismissed || got.Answers != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// Stdin ending is nobody answering: an error, like an approval.
func TestTerminalQuestionEndsWithStdin(t *testing.T) {
	asker, _ := newAsker("2\n")
	if _, err := asker.AskQuestions(context.Background(), "c1", terminalQuestions(t)); err == nil {
		t.Fatal("ended stdin answered the question")
	}
}

// A refused answer is explained by its rule alone: the question is on the
// screen already, and "question 1" would name the wrong one.
func TestTerminalRefusedAnswerNamesTheRule(t *testing.T) {
	asker, out := newAsker("1\n1,1\n2\n")
	if _, err := asker.AskQuestions(context.Background(), "c1", terminalQuestions(t)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "repeated answer") || strings.Contains(out.String(), "question 1:") {
		t.Fatalf("refusal output:\n%s", out.String())
	}
}
