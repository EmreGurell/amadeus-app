package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// ReportFindings (H8.6): the model hands over what a review found as a list,
// which the clients draw as numbered cards under the answer. Like TodoWrite it
// keeps nothing: the list IS the call's input, which the stream, the journal
// and the saved chat hold already. So the whole of it must fit where a call's
// input is kept (FindingsMaxBytes), and it is masked and made plain text there
// (ShownInput) as a notice is.
//
// Registered only in the gateway's main chat (engine.Request.Findings).

// ReportFindings limits.
const (
	FindingsMaxItems       = 20
	FindingTitleMaxChars   = 160
	FindingDetailMaxChars  = 600
	FindingFileMaxChars    = 300
	findingsInputMaxBytes  = 64 << 10
	findingSeverityDefault = "medium"
	// FindingsMaxBytes bounds the shown input: the journal cuts a larger one
	// (chatjournal.MaxToolInputBytes), and half a list is no list.
	FindingsMaxBytes = 8 << 10
)

type finding struct {
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
}

type reportFindingsTool struct{}

// NewReportFindings builds the ReportFindings tool.
func NewReportFindings() Tool { return &reportFindingsTool{} }

func (t *reportFindingsTool) Name() string { return ToolReportFindings }

// ReadOnly implements ReadOnlyTool.
func (t *reportFindingsTool) ReadOnly() bool { return true }

func (t *reportFindingsTool) Schema() Schema {
	return Schema{
		Name: ToolReportFindings,
		Description: "Show the user the concrete problems a review, audit or investigation found, as a numbered list with severity, file and line. " +
			"Use it once, at the end of such work, when there is at least one finding you have checked; most serious first. " +
			"The list appears under your answer, so do not repeat it there: write only a short conclusion. The user may refer to a finding by its number. " +
			"Not for ordinary answers, plans, suggestions or progress. Plain text, in the user's language.",
		Parameters: json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "findings": {
      "type": "array",
      "minItems": 1,
      "maxItems": %d,
      "items": {
        "type": "object",
        "properties": {
          "severity": {"type": "string", "enum": ["high", "medium", "low"]},
          "title": {"type": "string", "minLength": 1, "maxLength": %d, "description": "The problem in one sentence."},
          "detail": {"type": "string", "maxLength": %d, "description": "When it happens, what it causes and how to fix it, briefly."},
          "file": {"type": "string", "maxLength": %d, "description": "Path relative to the working directory."},
          "line": {"type": "integer", "minimum": 1}
        },
        "required": ["severity", "title"],
        "additionalProperties": false
      }
    }
  },
  "required": ["findings"],
  "additionalProperties": false
}`, FindingsMaxItems, FindingTitleMaxChars, FindingDetailMaxChars, FindingFileMaxChars)),
	}
}

func (t *reportFindingsTool) Execute(_ context.Context, input json.RawMessage) Result {
	if len(input) > findingsInputMaxBytes {
		return Fail(ClassInvalidInput, "girdi en çok %d bayt olabilir (%d verildi)", findingsInputMaxBytes, len(input))
	}
	var in struct {
		Findings []finding `json:"findings"`
	}
	if err := strictDecode(input, &in); err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if len(in.Findings) == 0 {
		return Fail(ClassInvalidInput, "findings boş olamaz; bulgu yoksa yanıtında yaz")
	}
	if len(in.Findings) > FindingsMaxItems {
		return Fail(ClassInvalidInput, "en çok %d bulgu verilebilir (%d verildi); en önemlilerini seç", FindingsMaxItems, len(in.Findings))
	}
	for i, f := range in.Findings {
		switch f.Severity {
		case "high", "medium", "low":
		default:
			return Fail(ClassInvalidInput, "findings[%d].severity high, medium ya da low olmalı", i)
		}
		if f.Line < 0 {
			return Fail(ClassInvalidInput, "findings[%d].line 1 ya da büyük olmalı", i)
		}
		for _, field := range []struct {
			name, text string
			max        int
		}{{"title", f.Title, FindingTitleMaxChars}, {"detail", f.Detail, FindingDetailMaxChars}, {"file", f.File, FindingFileMaxChars}} {
			if n := utf8.RuneCountInString(noticeLine(noticeClean(field.text))); n > field.max {
				return Fail(ClassInvalidInput, "findings[%d].%s en çok %d karakter olabilir (%d verildi)", i, field.name, field.max, n)
			}
		}
		if NoticeShownText(f.Title, FindingTitleMaxChars) == "" {
			return Fail(ClassInvalidInput, "findings[%d].title boş olamaz", i)
		}
	}
	if n := len(shownFindings(in.Findings)); n > FindingsMaxBytes {
		return Fail(ClassInvalidInput, "liste toplam %d bayt; en çok %d olabilir. Açıklamaları kısalt ya da en önemlilerini seç", n, FindingsMaxBytes)
	}
	return Ok(fmt.Sprintf("%d bulgu gösterildi", len(in.Findings)))
}

// ShownInput implements ShownInputTool: the findings as the person sees them,
// masked, one line each field; {} for arguments that are not a list of them.
func (t *reportFindingsTool) ShownInput(input json.RawMessage) json.RawMessage {
	var in struct {
		Findings []finding `json:"findings"`
	}
	if len(input) > findingsInputMaxBytes || json.Unmarshal(input, &in) != nil || len(in.Findings) == 0 {
		return json.RawMessage(`{}`)
	}
	return shownFindings(in.Findings[:min(len(in.Findings), FindingsMaxItems)])
}

func shownFindings(list []finding) json.RawMessage {
	shown := make([]finding, len(list))
	for i, f := range list {
		shown[i] = finding{Severity: f.Severity, Line: max(f.Line, 0),
			Title:  NoticeShownText(f.Title, FindingTitleMaxChars),
			Detail: NoticeShownText(f.Detail, FindingDetailMaxChars),
			File:   NoticeShownText(f.File, FindingFileMaxChars)}
		switch f.Severity {
		case "high", "medium", "low":
		default:
			shown[i].Severity = findingSeverityDefault
		}
	}
	// Escaped as the journal writes it, so the bound holds there too.
	data, err := json.Marshal(map[string][]finding{"findings": shown})
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}
