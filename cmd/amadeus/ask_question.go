package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"amadeus/internal/harness/tools"
)

// AskQuestions implements tools.Questioner on the terminal (H2.9b): the
// model's questions are asked one after another, options numbered. A
// single-select question takes one number; a multi-select one takes numbers
// separated by commas. Anything else typed is the free-text answer ("Diğer").
// An empty line closes the questions unanswered, which the model is told and
// carries on from - unlike an approval, where an empty line is never an
// answer, here it is the cheap and safe one.
//
// Shares the approval prompt's lock and reader: a question and an approval
// never interleave on the one stdin.
func (a *terminalAsker) AskQuestions(ctx context.Context, _ string, questions []tools.Question) (tools.QuestionAnswers, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	raw := make(map[string]json.RawMessage, len(questions))
	for i, q := range questions {
		fmt.Fprintln(a.out)
		fmt.Fprintln(a.out, a.style.warn(fmt.Sprintf("Soru %d/%d [%s]: %s", i+1, len(questions), q.Header, q.Question)))
		for n, opt := range q.Options {
			line := fmt.Sprintf("  [%d] %s", n+1, opt.Label)
			if opt.Description != "" {
				line += a.style.dim(" - " + opt.Description)
			}
			fmt.Fprintln(a.out, line)
		}
		hint := "numara yaz ya da kendi cevabını yaz; boş satır = yanıtlamadan kapat"
		if q.MultiSelect {
			hint = "numaraları virgülle ayır (ör. 1,3) ya da kendi cevabını yaz; boş satır = yanıtlamadan kapat"
		}
		fmt.Fprintln(a.out, a.style.dim(hint))
		for {
			fmt.Fprint(a.out, a.style.bold("cevap? "))
			line, err := a.readLine(ctx)
			if err != nil {
				fmt.Fprintln(a.out)
				return tools.QuestionAnswers{}, err
			}
			line = strings.TrimSpace(line)
			if line == "" {
				fmt.Fprintln(a.out, a.style.dim("sorular yanıtlanmadan kapatıldı"))
				return tools.QuestionAnswers{Dismissed: true}, nil
			}
			value, ok := parseQuestionAnswer(q, line)
			if !ok {
				fmt.Fprintln(a.out, a.style.dim(fmt.Sprintf("anlaşılmadı - 1-%d arası numara ya da kendi cevabın", len(q.Options))))
				continue
			}
			// The gateway's own rules (length, repeats), so the terminal and
			// the app accept the same answers.
			if _, err := tools.ValidateQuestionAnswers([]tools.Question{q}, map[string]json.RawMessage{q.Question: value}); err != nil {
				// Checked alone, the question is "question 1" there; the
				// prefix would name the wrong one here.
				fmt.Fprintln(a.out, a.style.dim(strings.TrimPrefix(err.Error(), "question 1: ")))
				continue
			}
			raw[q.Question] = value
			break
		}
	}
	answers, err := tools.ValidateQuestionAnswers(questions, raw)
	if err != nil {
		return tools.QuestionAnswers{}, err
	}
	return tools.QuestionAnswers{Answers: answers}, nil
}

// parseQuestionAnswer reads one typed answer: numbers (one, or several with
// commas for a multi-select question) pick options; a line that is not made
// of numbers is free text. A number out of range is not understood rather
// than taken as text - "5" on a four-option card is a typo, not an answer.
func parseQuestionAnswer(q tools.Question, line string) (json.RawMessage, bool) {
	parts := strings.Split(line, ",")
	picks := make([]string, 0, len(parts))
	numeric := true
	for _, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			numeric = false
			break
		}
		if n < 1 || n > len(q.Options) {
			return nil, false
		}
		picks = append(picks, q.Options[n-1].Label)
	}
	var value any = line
	switch {
	case numeric && !q.MultiSelect && len(picks) != 1:
		return nil, false
	case numeric && !q.MultiSelect:
		value = picks[0]
	case numeric:
		value = picks
	case q.MultiSelect:
		value = []string{line}
	}
	out, err := json.Marshal(value)
	return out, err == nil
}
