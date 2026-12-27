package memoryreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// rawEdit is one proposal as the model wrote it.
type rawEdit struct {
	Scope    string `json:"scope"`
	File     string `json:"file"`
	Action   string `json:"action"`
	OldText  string `json:"old_text"`
	Text     string `json:"text"`
	Evidence string `json:"evidence"`
}

type rawAnswer struct {
	Edits *[]rawEdit `json:"edits"`
	// Tasks is read on its own (recordTasks): a bad one costs no edit.
	Tasks json.RawMessage `json:"tasks"`
}

var errBadAnswer = errors.New("memoryreview: answer is not the expected JSON object")

// answerBody is the model's answer without a ```json fence around it.
func answerBody(out string) (string, error) {
	if len(out) > MaxResponseBytes {
		return "", errBadAnswer
	}
	text := strings.TrimSpace(out)
	if strings.HasPrefix(text, "```") {
		rest := strings.TrimPrefix(text, "```")
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			return "", errBadAnswer
		}
		if lang := strings.TrimSpace(rest[:nl]); lang != "" && !strings.EqualFold(lang, "json") {
			return "", errBadAnswer
		}
		rest = strings.TrimSpace(rest[nl+1:])
		if !strings.HasSuffix(rest, "```") {
			return "", errBadAnswer
		}
		text = strings.TrimSpace(strings.TrimSuffix(rest, "```"))
	}
	return text, nil
}

// parseAnswer reads the model's answer: ONE JSON object, optionally inside a
// ```json fence. An unknown field, more text, or anything over
// MaxResponseBytes rejects all of it.
func parseAnswer(out string) ([]rawEdit, json.RawMessage, error) {
	text, err := answerBody(out)
	if err != nil {
		return nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()
	var answer rawAnswer
	if err := dec.Decode(&answer); err != nil || answer.Edits == nil {
		return nil, nil, errBadAnswer
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errBadAnswer
	}
	return *answer.Edits, answer.Tasks, nil
}
