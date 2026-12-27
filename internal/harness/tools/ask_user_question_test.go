package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const twoQuestions = `{"questions":[
 {"question":"Hangi veritabanı?","header":"Veritabanı","multiSelect":false,"options":[
   {"label":"SQLite (Önerilen)","description":"Tek dosya"},{"label":"Postgres","description":"Sunucu"}]},
 {"question":"Hangi testler?","header":"Testler","multiSelect":true,"options":[
   {"label":"Birim","description":""},{"label":"Uçtan uca","description":"Yavaş"},{"label":"Yük","description":""}]}]}`

func TestParseQuestionsAcceptsClaudeCodesShape(t *testing.T) {
	qs, err := ParseQuestions(json.RawMessage(twoQuestions))
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) != 2 || qs[0].Header != "Veritabanı" || qs[1].MultiSelect != true || len(qs[1].Options) != 3 {
		t.Fatalf("questions = %+v", qs)
	}
}

func TestParseQuestionsRejectsWhatTheSchemaForbids(t *testing.T) {
	opt := `{"label":"A","description":"a"},{"label":"B","description":"b"}`
	q := func(text, header, options string) string {
		return `{"question":"` + text + `","header":"` + header + `","multiSelect":false,"options":[` + options + `]}`
	}
	good := q("Soru?", "Başlık", opt)
	cases := map[string]string{
		"no questions":      `{"questions":[]}`,
		"five questions":    `{"questions":[` + strings.Join([]string{q("1?", "h", opt), q("2?", "h", opt), q("3?", "h", opt), q("4?", "h", opt), q("5?", "h", opt)}, ",") + `]}`,
		"one option":        `{"questions":[` + q("Soru?", "h", `{"label":"A","description":"a"}`) + `]}`,
		"five options":      `{"questions":[` + q("Soru?", "h", opt+`,{"label":"C","description":""},{"label":"D","description":""},{"label":"E","description":""}`) + `]}`,
		"header too long":   `{"questions":[` + q("Soru?", "on üç karakter", opt) + `]}`,
		"empty header":      `{"questions":[` + q("Soru?", " ", opt) + `]}`,
		"empty question":    `{"questions":[` + q(" ", "h", opt) + `]}`,
		"same question":     `{"questions":[` + good + `,` + good + `]}`,
		"same label":        `{"questions":[` + q("Soru?", "h", `{"label":"A","description":""},{"label":"A","description":""}`) + `]}`,
		"empty label":       `{"questions":[` + q("Soru?", "h", `{"label":"","description":""},{"label":"A","description":""}`) + `]}`,
		"no description":    `{"questions":[` + q("Soru?", "h", `{"label":"A"},{"label":"B","description":""}`) + `]}`,
		"no multiSelect":    `{"questions":[{"question":"Soru?","header":"h","options":[` + opt + `]}]}`,
		"unknown field":     `{"questions":[` + good + `],"other":1}`,
		"unknown in option": `{"questions":[` + q("Soru?", "h", `{"label":"A","description":"","x":1},{"label":"B","description":""}`) + `]}`,
	}
	for name, input := range cases {
		if _, err := ParseQuestions(json.RawMessage(input)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Twelve characters exactly is fine (runes, not bytes).
	if _, err := ParseQuestions(json.RawMessage(`{"questions":[` + q("Soru?", "Çğüşıö ÇĞÜŞİ", opt) + `]}`)); err != nil {
		t.Errorf("twelve-rune header refused: %v", err)
	}
}

func TestValidateQuestionAnswers(t *testing.T) {
	qs, err := ParseQuestions(json.RawMessage(twoQuestions))
	if err != nil {
		t.Fatal(err)
	}
	raw := func(s string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	got, err := ValidateQuestionAnswers(qs, raw(`{"Hangi veritabanı?":" SQLite (Önerilen) ","Hangi testler?":["Birim","Kendi metnim"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got["Hangi veritabanı?"] != "SQLite (Önerilen)" {
		t.Fatalf("single answer = %#v", got["Hangi veritabanı?"])
	}
	if list, ok := got["Hangi testler?"].([]string); !ok || len(list) != 2 || list[1] != "Kendi metnim" {
		t.Fatalf("multi answer = %#v", got["Hangi testler?"])
	}
	// Free text for a single-select question is the "Other" answer.
	if _, err := ValidateQuestionAnswers(qs, raw(`{"Hangi veritabanı?":"MySQL","Hangi testler?":["Yük"]}`)); err != nil {
		t.Fatalf("free text refused: %v", err)
	}
	long := strings.Repeat("ç", QuestionMaxAnswerChars+1)
	for name, body := range map[string]string{
		"unknown question":  `{"Hangi veritabanı?":"SQLite (Önerilen)","Hangi testler?":["Birim"],"Başka?":"x"}`,
		"missing question":  `{"Hangi veritabanı?":"SQLite (Önerilen)"}`,
		"list for single":   `{"Hangi veritabanı?":["SQLite (Önerilen)","Postgres"],"Hangi testler?":["Birim"]}`,
		"string for multi":  `{"Hangi veritabanı?":"Postgres","Hangi testler?":"Birim"}`,
		"empty multi":       `{"Hangi veritabanı?":"Postgres","Hangi testler?":[]}`,
		"repeat in multi":   `{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim","Birim"]}`,
		"blank single":      `{"Hangi veritabanı?":"  ","Hangi testler?":["Birim"]}`,
		"too long":          `{"Hangi veritabanı?":"` + long + `","Hangi testler?":["Birim"]}`,
		"too many in multi": `{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim","Uçtan uca","Yük","a","b"]}`,
	} {
		_, err := ValidateQuestionAnswers(qs, raw(body))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		// The error reaches HTTP responses and logs: it names the question
		// by position, never by its text, a label or the answer.
		for _, leak := range []string{"Hangi", "Başka", "SQLite", "Postgres", "Birim", "Uçtan", "Yük", "ç"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: error quotes %q: %v", name, leak, err)
			}
		}
	}
	for body, want := range map[string]string{
		`{"Hangi veritabanı?":"Postgres","Hangi testler?":"Birim"}`:                "question 2: multi-select takes a list of answers",
		`{"Hangi veritabanı?":["Postgres"],"Hangi testler?":["Birim"]}`:            "question 1: single-select takes one answer",
		`{"Hangi veritabanı?":"Postgres"}`:                                         "question 2: no answer",
		`{"Hangi veritabanı?":"` + long + `","Hangi testler?":["Birim"]}`:          "question 1: answer too long (max 2000)",
		`{"Hangi veritabanı?":"Postgres","Hangi testler?":["Birim"],"Başka?":"x"}`: "unknown question key",
	} {
		if _, err := ValidateQuestionAnswers(qs, raw(body)); err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %q", body, err, want)
		}
	}
}

type questionerFunc = QuestionerFunc

func TestAskUserQuestionReturnsAnswersAndTheDismissNote(t *testing.T) {
	var gotCall string
	tool := NewAskUserQuestion(questionerFunc(func(ctx context.Context, callID string, qs []Question) (QuestionAnswers, error) {
		gotCall = callID
		return QuestionAnswers{Answers: map[string]any{qs[0].Question: "Postgres", qs[1].Question: []string{"Birim"}}}, nil
	}))
	reg := NewRegistry()
	reg.Register(tool)
	res := reg.Dispatch(context.Background(), Call{ID: "toolu_1", Name: ToolAskUserQuestion, Input: json.RawMessage(twoQuestions)})
	if res.IsError || res.Output != `{"answers":{"Hangi testler?":["Birim"],"Hangi veritabanı?":"Postgres"}}` {
		t.Fatalf("result = %+v", res)
	}
	if gotCall != "toolu_1" {
		t.Fatalf("call id = %q", gotCall)
	}

	dismiss := NewAskUserQuestion(questionerFunc(func(context.Context, string, []Question) (QuestionAnswers, error) {
		return QuestionAnswers{Dismissed: true}, nil
	}))
	res = dismiss.Execute(context.Background(), json.RawMessage(twoQuestions))
	var out struct {
		Answers map[string]any `json:"answers"`
		Note    string         `json:"note"`
	}
	// Dismissing is an answer, not a failure: the model carries on.
	if res.IsError || json.Unmarshal([]byte(res.Output), &out) != nil || out.Answers == nil || len(out.Answers) != 0 || !strings.Contains(out.Note, "yanıtlamadan kapattı") {
		t.Fatalf("dismissed result = %+v", res)
	}
}

func TestAskUserQuestionFailsOnCancelAndBadInput(t *testing.T) {
	tool := NewAskUserQuestion(questionerFunc(func(ctx context.Context, _ string, _ []Question) (QuestionAnswers, error) {
		<-ctx.Done()
		return QuestionAnswers{}, ctx.Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(10 * time.Millisecond); cancel() }()
	if res := tool.Execute(ctx, json.RawMessage(twoQuestions)); !res.IsError || !strings.HasPrefix(res.Output, ClassDenied) {
		t.Fatalf("cancelled result = %+v", res)
	}
	called := false
	bad := NewAskUserQuestion(questionerFunc(func(context.Context, string, []Question) (QuestionAnswers, error) {
		called = true
		return QuestionAnswers{}, errors.New("unreachable")
	}))
	if res := bad.Execute(context.Background(), json.RawMessage(`{"questions":[]}`)); !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) || called {
		t.Fatalf("invalid input result = %+v (asked %v)", res, called)
	}
}

// One card at a time: a second call waits until the first is answered.
func TestAskUserQuestionQueuesASecondCall(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	release := make(chan struct{})
	tool := NewAskUserQuestion(questionerFunc(func(context.Context, string, []Question) (QuestionAnswers, error) {
		n := inFlight.Add(1)
		if n > maxInFlight.Load() {
			maxInFlight.Store(n)
		}
		<-release
		inFlight.Add(-1)
		return QuestionAnswers{Dismissed: true}, nil
	}))
	done := make(chan Result, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- tool.Execute(context.Background(), json.RawMessage(twoQuestions)) }()
	}
	time.Sleep(30 * time.Millisecond)
	if got := inFlight.Load(); got != 1 {
		t.Fatalf("%d questions on screen at once, want 1", got)
	}
	release <- struct{}{}
	<-done
	release <- struct{}{}
	<-done
	if maxInFlight.Load() != 1 {
		t.Fatalf("max in flight = %d", maxInFlight.Load())
	}
	if IsParallelSafe(tool) || !IsReadOnly(tool) {
		t.Fatal("AskUserQuestion must be read-only and not parallel-safe")
	}
}

// leakyQuestionInputs carry model-written text where the decoder would quote
// it: an unknown field's name at every level, and a syntax error.
var leakyQuestionInputs = map[string]string{
	"unknown top-level field": `{"questions":[{"question":"Soru?","header":"h","multiSelect":false,"options":[{"label":"A","description":""},{"label":"B","description":""}]}],"SECRET-TEXT":1}`,
	"unknown question field":  `{"questions":[{"question":"Soru?","header":"h","multiSelect":false,"SECRET-TEXT":1,"options":[{"label":"A","description":""},{"label":"B","description":""}]}]}`,
	"unknown option field":    `{"questions":[{"question":"Soru?","header":"h","multiSelect":false,"options":[{"label":"A","description":"","SECRET-TEXT":1},{"label":"B","description":""}]}]}`,
	"wrong type":              `{"questions":[{"question":"Soru?","header":"h","multiSelect":"SECRET-TEXT","options":[{"label":"A","description":""},{"label":"B","description":""}]}]}`,
	"syntax error":            `{"questions":[{"question":"Soru?","header":"h","multiSelect":false,"options":[]}]}SECRET-TEXT`,
}

// The tool's errors reach the tool result, the tool_result stream event and
// logs: they say where and which rule, never the model's text.
func TestAskUserQuestionErrorsDoNotQuoteTheInput(t *testing.T) {
	tool := NewAskUserQuestion(questionerFunc(func(context.Context, string, []Question) (QuestionAnswers, error) {
		return QuestionAnswers{}, errors.New("unreachable")
	}))
	for name, input := range leakyQuestionInputs {
		res := tool.Execute(context.Background(), json.RawMessage(input))
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
			t.Errorf("%s: result = %+v", name, res)
			continue
		}
		if strings.Contains(res.Output, "SECRET") {
			t.Errorf("%s: result quotes the input: %s", name, res.Output)
		}
	}
	// Every rule broken by text the model wrote: none of it comes back.
	q := func(text, header, label, desc string) string {
		return `{"questions":[{"question":"` + text + `","header":"` + header + `","multiSelect":false,"options":[{"label":"` + label + `","description":"` + desc + `"},{"label":"Bir","description":""}]}]}`
	}
	secret := "SECRET"
	for name, input := range map[string]string{
		"question too long": q(secret+strings.Repeat("x", questionMaxTextChars), "h", "A", ""),
		"header too long":   q("Soru?", secret+"-HEADER-LONG", "A", ""),
		"label too long":    q("Soru?", "h", secret+strings.Repeat("x", questionMaxLabelChars), ""),
		"desc too long":     q("Soru?", "h", "A", secret+strings.Repeat("x", questionMaxDescChars)),
		"same label":        q("Soru?", "h", "Bir", secret),
		"same question":     `{"questions":[` + strings.TrimSuffix(strings.TrimPrefix(q(secret+"?", "h", "A", ""), `{"questions":[`), `]}`) + `,` + strings.TrimSuffix(strings.TrimPrefix(q(secret+"?", "h", "A", ""), `{"questions":[`), `]}`) + `]}`,
	} {
		res := tool.Execute(context.Background(), json.RawMessage(input))
		if !res.IsError || strings.Contains(res.Output, secret) {
			t.Errorf("%s: result = %+v", name, res)
		}
	}
}

// The free-text limit, the same table the backend's device proxy checks
// (apps/dashboard/backend/src/gateway-proxy.spec.ts): Go's strings.TrimSpace
// first, then code points (runes), not bytes or UTF-16 units.
func TestAnswerValueLimitMatchesTheDeviceProxy(t *testing.T) {
	emoji := "\U0001F600" // outside the BMP: one rune, two UTF-16 units, four bytes
	for name, tc := range map[string]struct {
		in string
		ok bool
	}{
		"2000 chars":                       {strings.Repeat("x", 2000), true},
		"2000 chars and trailing space":    {strings.Repeat("x", 2000) + " \t\n", true},
		"2000 chars in NBSP and NEL":       {" " + strings.Repeat("x", 2000) + "\u0085", true},
		"2001 chars":                       {strings.Repeat("x", 2001), false},
		"2000 emoji":                       {strings.Repeat(emoji, 2000), true},
		"2001 emoji":                       {strings.Repeat(emoji, 2001), false},
		"2000 chars and a BOM (not space)": {strings.Repeat("x", 2000) + "\xef\xbb\xbf", false},
		"only spaces":                      {" 　 ", false},
	} {
		if _, err := answerValue(tc.in); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok %v", name, err, tc.ok)
		}
	}
}
