package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// AskUserQuestion limits (H2.9b). The shape is Claude Code's own tool, which
// most harnesses copy: 1-4 questions, 2-4 options each, a header of at most 12
// characters. "Other" is never an option the model writes; every client adds
// a free-text answer to each question itself.
const (
	questionMaxQuestions    = 4
	questionMinOptions      = 2
	questionMaxOptions      = 4
	questionMaxHeaderChars  = 12
	questionMaxTextChars    = 1000
	questionMaxLabelChars   = 200
	questionMaxDescChars    = 1000
	QuestionMaxAnswerChars  = 2000
	questionDismissedNoteTR = "Kullanıcı soruyu yanıtlamadan kapattı; en iyi kararınla devam et ya da gerekirse düz metinle sor."
)

// Question is one question of an AskUserQuestion call.
type Question struct {
	Question    string           `json:"question"`
	Header      string           `json:"header"`
	Options     []QuestionOption `json:"options"`
	MultiSelect bool             `json:"multiSelect"`
}

// QuestionOption is one offered answer.
type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// QuestionAnswers is the person's reply: answers keyed by question text (a
// label or free text; a list of them for a multi-select question), or
// Dismissed when they closed the card without answering.
type QuestionAnswers struct {
	Answers   map[string]any
	Dismissed bool
}

// Questioner puts questions in front of the person on the other side of the
// session and blocks until they answer or dismiss them. callID is the tool
// call that asks (on the bridge the CLI's tool_use id), so a client can match
// the card to the call. There is no timeout; ctx ending (the turn, or the CLI
// letting go of the call) is the only other way out, and is an error.
type Questioner interface {
	AskQuestions(ctx context.Context, callID string, questions []Question) (QuestionAnswers, error)
}

// QuestionerFunc adapts a function to Questioner.
type QuestionerFunc func(ctx context.Context, callID string, questions []Question) (QuestionAnswers, error)

// AskQuestions calls f.
func (f QuestionerFunc) AskQuestions(ctx context.Context, callID string, questions []Question) (QuestionAnswers, error) {
	return f(ctx, callID, questions)
}

type askUserQuestionTool struct {
	asker Questioner
	// turn holds one card at a time: a second call waits for the first to be
	// answered instead of stacking two cards (the bridge may receive both at
	// once; the native loop runs it alone anyway, it is not parallel-safe).
	turn chan struct{}
}

// NewAskUserQuestion builds the AskUserQuestion tool over asker. Registered
// only where a person can answer (engine.Request.Questioner): an interactive
// chat turn or the terminal, never a room participant, a queued or routine
// turn, or a sub-agent.
func NewAskUserQuestion(asker Questioner) Tool {
	return &askUserQuestionTool{asker: asker, turn: make(chan struct{}, 1)}
}

func (t *askUserQuestionTool) Name() string { return ToolAskUserQuestion }

// ReadOnly implements ReadOnlyTool: asking changes nothing, so it runs in plan
// mode and raises no approval card (approval's readOnly list).
func (t *askUserQuestionTool) ReadOnly() bool { return true }

func (t *askUserQuestionTool) Schema() Schema {
	return Schema{
		Name: ToolAskUserQuestion,
		Description: "Kullanıcıya çoktan seçmeli soru sorar ve cevabını bekler. Yalnız gerçekten kullanıcının tercihi gereken yerde kullan: " +
			"kodu okuyarak ya da araçla bulabileceğin şeyi sorma, düşük riskli kararı kendin ver, izin istemek için kullanma (izinleri onay kartı sorar). " +
			"Önerdiğin seçeneği ilk sıraya koy ve etiketinin sonuna \"(Önerilen)\" ekle. \"Diğer\" seçeneği yazma; arayüz her soruya serbest metin girişini kendisi ekler. " +
			"Sonuç {\"answers\": {\"<soru metni>\": \"<etiket ya da serbest metin>\"}} biçimindedir; çoklu seçimde değer bir listedir. " +
			"Kullanıcı yanıtlamadan kapatırsa answers boş gelir: en iyi kararınla devam et.",
		Parameters: json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "questions": {
      "type": "array",
      "minItems": 1,
      "maxItems": %d,
      "description": "Sorulacak sorular (1-%d).",
      "items": {
        "type": "object",
        "properties": {
          "question": {"type": "string", "minLength": 1, "maxLength": %d, "description": "Sorunun tam metni; soru işaretiyle biter. Cevaplar bu metinle anahtarlanır, sorular birbirinden farklı olmalı."},
          "header": {"type": "string", "minLength": 1, "maxLength": %d, "description": "Kartta çip olarak görünen çok kısa etiket (en çok %d karakter)."},
          "options": {
            "type": "array",
            "minItems": %d,
            "maxItems": %d,
            "items": {
              "type": "object",
              "properties": {
                "label": {"type": "string", "minLength": 1, "maxLength": %d, "description": "Seçeneğin kısa adı (1-5 kelime)."},
                "description": {"type": "string", "maxLength": %d, "description": "Bu seçeneğin ne demek olduğu, sonucu ya da bedeli."}
              },
              "required": ["label", "description"],
              "additionalProperties": false
            }
          },
          "multiSelect": {"type": "boolean", "description": "Birden çok seçenek seçilebilsin mi."}
        },
        "required": ["question", "header", "options", "multiSelect"],
        "additionalProperties": false
      }
    }
  },
  "required": ["questions"],
  "additionalProperties": false
}`, questionMaxQuestions, questionMaxQuestions, questionMaxTextChars, questionMaxHeaderChars, questionMaxHeaderChars,
			questionMinOptions, questionMaxOptions, questionMaxLabelChars, questionMaxDescChars)),
	}
}

// errQuestionDecode is every decoding failure of an AskUserQuestion input. The
// shared decoder's error quotes the input (an unknown field's name, the
// character a syntax error stopped at), and it reaches the tool result, the
// tool_result stream event and logs; the model's text stays out of them.
var errQuestionDecode = errors.New("invalid input: unknown or malformed field")

// ParseQuestions decodes an AskUserQuestion input with exactly the rules the
// tool applies; the error says what is wrong by position and rule only, never
// quoting the input. The gateway uses it to check an answer against the
// questions it answers.
func ParseQuestions(input json.RawMessage) ([]Question, error) {
	var in struct {
		Questions []json.RawMessage `json:"questions"`
	}
	if _, ok := decode(input, &in); !ok {
		return nil, errQuestionDecode
	}
	if len(in.Questions) < 1 || len(in.Questions) > questionMaxQuestions {
		return nil, fmt.Errorf("questions 1-%d soru içermeli (%d verildi)", questionMaxQuestions, len(in.Questions))
	}
	out := make([]Question, 0, len(in.Questions))
	seen := map[string]bool{}
	for i, raw := range in.Questions {
		var q struct {
			Question    *string           `json:"question"`
			Header      *string           `json:"header"`
			Options     []json.RawMessage `json:"options"`
			MultiSelect *bool             `json:"multiSelect"`
		}
		if _, ok := decode(raw, &q); !ok {
			return nil, fmt.Errorf("questions[%d]: %w", i, errQuestionDecode)
		}
		if q.Question == nil || q.Header == nil || q.MultiSelect == nil || q.Options == nil {
			return nil, fmt.Errorf("questions[%d]: question, header, options ve multiSelect zorunlu", i)
		}
		text, header := strings.TrimSpace(*q.Question), strings.TrimSpace(*q.Header)
		switch {
		case text == "":
			return nil, fmt.Errorf("questions[%d].question boş olamaz", i)
		case utf8.RuneCountInString(text) > questionMaxTextChars:
			return nil, fmt.Errorf("questions[%d].question en çok %d karakter olabilir", i, questionMaxTextChars)
		case seen[text]:
			// Answers are keyed by the question's text: two equal questions
			// would share one answer.
			return nil, fmt.Errorf("questions[%d].question başka bir soruyla aynı; cevaplar soru metniyle eşlenir", i)
		case header == "":
			return nil, fmt.Errorf("questions[%d].header boş olamaz", i)
		case utf8.RuneCountInString(header) > questionMaxHeaderChars:
			return nil, fmt.Errorf("questions[%d].header en çok %d karakter olabilir", i, questionMaxHeaderChars)
		case len(q.Options) < questionMinOptions || len(q.Options) > questionMaxOptions:
			return nil, fmt.Errorf("questions[%d].options %d-%d seçenek içermeli (%d verildi)", i, questionMinOptions, questionMaxOptions, len(q.Options))
		}
		seen[text] = true
		question := Question{Question: text, Header: header, MultiSelect: *q.MultiSelect}
		labels := map[string]bool{}
		for j, rawOpt := range q.Options {
			var o struct {
				Label       *string `json:"label"`
				Description *string `json:"description"`
			}
			if _, ok := decode(rawOpt, &o); !ok {
				return nil, fmt.Errorf("questions[%d].options[%d]: %w", i, j, errQuestionDecode)
			}
			if o.Label == nil || o.Description == nil {
				return nil, fmt.Errorf("questions[%d].options[%d]: label ve description zorunlu", i, j)
			}
			label, desc := strings.TrimSpace(*o.Label), strings.TrimSpace(*o.Description)
			switch {
			case label == "":
				return nil, fmt.Errorf("questions[%d].options[%d].label boş olamaz", i, j)
			case utf8.RuneCountInString(label) > questionMaxLabelChars:
				return nil, fmt.Errorf("questions[%d].options[%d].label en çok %d karakter olabilir", i, j, questionMaxLabelChars)
			case utf8.RuneCountInString(desc) > questionMaxDescChars:
				return nil, fmt.Errorf("questions[%d].options[%d].description en çok %d karakter olabilir", i, j, questionMaxDescChars)
			case labels[label]:
				return nil, fmt.Errorf("questions[%d].options[%d].label aynı sorudaki başka bir seçenekle aynı", i, j)
			}
			labels[label] = true
			question.Options = append(question.Options, QuestionOption{Label: label, Description: desc})
		}
		out = append(out, question)
	}
	return out, nil
}

// ValidateQuestionAnswers checks a person's answers against the questions
// they answer and returns them in the shape the model receives: every
// question answered exactly once, by its text; a single-select question by
// one value, a multi-select one by a non-empty list without repeats; each
// value one of the question's labels or free text of at most
// QuestionMaxAnswerChars characters.
//
// The error names the question by its 1-based position and the rule broken,
// never by its text, an option's label, the answer or an unknown key: it
// reaches HTTP responses and logs, where the conversation's content does not
// belong.
func ValidateQuestionAnswers(questions []Question, raw map[string]json.RawMessage) (map[string]any, error) {
	byText := make(map[string]Question, len(questions))
	for _, q := range questions {
		byText[q.Question] = q
	}
	for key := range raw {
		if _, ok := byText[key]; !ok {
			return nil, errors.New("unknown question key")
		}
	}
	out := make(map[string]any, len(questions))
	for i, q := range questions {
		n := i + 1
		value, ok := raw[q.Question]
		if !ok {
			return nil, fmt.Errorf("question %d: no answer", n)
		}
		if !q.MultiSelect {
			var s string
			if err := json.Unmarshal(value, &s); err != nil {
				return nil, fmt.Errorf("question %d: single-select takes one answer", n)
			}
			s, err := answerValue(s)
			if err != nil {
				return nil, fmt.Errorf("question %d: %w", n, err)
			}
			out[q.Question] = s
			continue
		}
		var list []string
		if err := json.Unmarshal(value, &list); err != nil {
			return nil, fmt.Errorf("question %d: multi-select takes a list of answers", n)
		}
		// Every label plus one free text at most.
		if len(list) == 0 || len(list) > len(q.Options)+1 {
			return nil, fmt.Errorf("question %d: multi-select takes 1-%d answers", n, len(q.Options)+1)
		}
		seen := map[string]bool{}
		clean := make([]string, 0, len(list))
		for _, item := range list {
			item, err := answerValue(item)
			if err != nil {
				return nil, fmt.Errorf("question %d: %w", n, err)
			}
			if seen[item] {
				return nil, fmt.Errorf("question %d: repeated answer", n)
			}
			seen[item] = true
			clean = append(clean, item)
		}
		out[q.Question] = clean
	}
	return out, nil
}

func answerValue(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("empty answer")
	}
	if utf8.RuneCountInString(s) > QuestionMaxAnswerChars {
		return "", fmt.Errorf("answer too long (max %d)", QuestionMaxAnswerChars)
	}
	return s, nil
}

// QuestionResult is the tool output for a reply: what the model reads.
func QuestionResult(reply QuestionAnswers) Result {
	if reply.Dismissed {
		out, _ := json.Marshal(map[string]any{"answers": map[string]any{}, "note": questionDismissedNoteTR})
		return Result{Output: string(out)}
	}
	answers := reply.Answers
	if answers == nil {
		answers = map[string]any{}
	}
	out, _ := json.Marshal(map[string]any{"answers": answers})
	return Result{Output: string(out)}
}

func (t *askUserQuestionTool) Execute(ctx context.Context, input json.RawMessage) Result {
	questions, err := ParseQuestions(input)
	if err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if t.asker == nil {
		return Fail(ClassDenied, "bu oturumda soruyu yanıtlayacak kimse yok; en iyi kararınla devam et")
	}
	select {
	case t.turn <- struct{}{}:
		defer func() { <-t.turn }()
	case <-ctx.Done():
		return Fail(ClassDenied, "soru sorulamadı: %v", ctx.Err())
	}
	reply, err := t.asker.AskQuestions(ctx, ToolCallID(ctx), questions)
	if err != nil {
		// The turn ended or the call was dropped: an error, the turn is over.
		return Fail(ClassDenied, "soru yanıtlanmadı: %v", err)
	}
	return QuestionResult(reply)
}
