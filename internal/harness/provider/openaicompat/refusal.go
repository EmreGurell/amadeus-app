package openaicompat

import (
	"encoding/json"
	"regexp"
	"strings"
)

// refusal is the part of a 400/422 body that says which request field the
// server refused: the error object's param, code and message, and nothing
// else. The rest of the body is deliberately not read - it may be the request
// quoted back, or the user's own text, where a field name means nothing (a
// plain substring search over the whole body costs a second POST on every
// refusal that happens to echo the request).
//
// The shapes read here, from OpenAI's error reference and what the other
// servers send:
//
//   - OpenAI: {"error":{"message":"Unsupported parameter: 'max_tokens' ...",
//     "type":"invalid_request_error","param":"max_tokens",
//     "code":"unsupported_parameter"}}
//   - the same object at the top level, and {"error":"<text>"}
//   - pydantic validation, as FastAPI-based servers (LM Studio, vLLM) send it:
//     {"detail":[{"loc":["body","stream_options"],"msg":"Extra inputs are not
//     permitted"}]}
type refusal struct {
	// params are the fields the body points at by name: error.param, and the
	// field of a detail entry that says it was not accepted.
	params []string
	// texts are the messages, each on its own: where a refusal is stated in
	// prose instead.
	texts []string
}

// errorFields are the fields of an error object that decide, wherever that
// object sits. text takes a field of another shape as empty.
type errorFields struct {
	Message text `json:"message"`
	Param   text `json:"param"`
	// Code is a name, or an HTTP status (read as empty).
	Code text `json:"code"`
}

// parseRefusal reads a body; one that is not a JSON object says nothing about
// a field (a proxy's HTML, a plain sentence) and comes back empty.
func parseRefusal(body []byte) refusal {
	var r refusal
	var env struct {
		errorFields
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &env) != nil {
		return r
	}
	r.add(env.errorFields)
	if len(env.Error) > 0 {
		var inner errorFields
		if json.Unmarshal(env.Error, &inner) == nil {
			r.add(inner)
		} else {
			r.texts = append(r.texts, jsonString(env.Error))
		}
	}
	if len(env.Detail) > 0 {
		var details []struct {
			Loc []json.RawMessage `json:"loc"`
			Msg string            `json:"msg"`
		}
		if json.Unmarshal(env.Detail, &details) == nil {
			for _, d := range details {
				// A detail entry is about a value as often as about the
				// field, and loc is the same for both.
				if name := detailField(d.Loc); name != "" && refusedPhrase.MatchString(d.Msg) {
					r.params = append(r.params, name)
				}
			}
		} else {
			r.texts = append(r.texts, jsonString(env.Detail))
		}
	}
	return r
}

func (r *refusal) add(e errorFields) {
	code := strings.ToLower(string(e.Code))
	// invalid_value, unsupported_value, integer_above_max_value, invalid_type:
	// the field was taken, what is in it was not.
	if strings.Contains(code, "value") || strings.Contains(code, "type") {
		return
	}
	if e.Param != "" {
		r.params = append(r.params, string(e.Param))
	}
	r.texts = append(r.texts, string(e.Message))
}

// detailField is the request's own field a detail entry's path is in: the
// first element below "body". Deeper ones may be anything, a tool's parameter
// that happens to have the same name included.
func detailField(loc []json.RawMessage) string {
	if len(loc) > 0 && jsonString(loc[0]) == "body" {
		loc = loc[1:]
	}
	if len(loc) == 0 {
		return ""
	}
	return jsonString(loc[0])
}

// jsonString is raw's value when it is a JSON string, "" otherwise.
func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// rejects reports whether the body says one of these parameters was refused:
// a param points at it, or a message states it (statesRefusal).
func (r refusal) rejects(names ...string) bool {
	for _, n := range names {
		for _, p := range r.params {
			// "stream_options.include_usage" is about stream_options.
			field, _, _ := strings.Cut(p, ".")
			if strings.EqualFold(p, n) || strings.EqualFold(field, n) {
				return true
			}
		}
		for _, t := range r.texts {
			if statesRefusal(t, n) {
				return true
			}
		}
	}
	return false
}

// refusedPhrase is a refusal of a request field, in the words servers use:
// "Unsupported parameter", "Unrecognized request argument", "unknown field",
// "Extra inputs are not permitted". A bare "invalid" or "unknown" is not one:
// those are about a value, a model, the request as a whole.
var refusedPhrase = regexp.MustCompile(`(?i)` + refusedBefore)

const refusedBefore = `(?:(?:unsupported|unrecogni[sz]ed|unknown|unexpected|forbidden|deprecated)\s+(?:\w+\s+){0,2}?(?:parameter|param|argument|field|property|key|option|input)s?\b` +
	`|\bnot\s+(?:permitted|allowed|supported)\b|(?:\bnot|n't)\s+support\b|\binstead\s+of\b)`

// statesRefusal reports whether a message names the parameter right beside a
// refusal: "Unsupported parameter: 'max_tokens'", "max_tokens is not
// supported". Both in the same message is not enough - it may quote the
// request or the user - so only a short run of text with no brace, comma or
// sentence end may stand between them.
func statesRefusal(message, name string) bool {
	const (
		gap    = `[^{}\[\]\n.,;?!]{0,40}?`
		filler = `['"` + "`" + `)]*\s*[:-]?\s*(?:(?:the|this|parameter|argument|field|option|property|extra|inputs?|is|are|was|has|been|now)\s+){0,5}`
		after  = `(?:unsupported|not\s+(?:permitted|allowed|supported|recogni[sz]ed)|unrecogni[sz]ed|unknown|unexpected|forbidden|deprecated|no\s+longer)\b`
	)
	// The name whole: max_tokens is not max_tokens_to_sample.
	n := `\b` + regexp.QuoteMeta(name) + `\b`
	re := regexp.MustCompile(`(?i)(?:` + refusedBefore + gap + n + `|` + n + filler + after + `)`)
	return re.MatchString(message)
}
