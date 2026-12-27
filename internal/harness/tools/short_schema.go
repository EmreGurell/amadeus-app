package tools

import (
	"bytes"
	"encoding/json"
	"strings"
)

// The short tool descriptions (H3.3). Every tool's description and schema rides
// on every request, and a model with a small context window pays twice: in the
// room they take and, on the person's own machine, in the time it reads them
// before its first word. Such a model gets every tool still, with its texts cut.
// Measured 2026-12-27 on qwen3:8b with a main chat's 45 tools: 11140 tokens
// became 6930 and 43 s before the first word 22 s, with as many right calls
// (19 of 20 against 18). Moving the rarer tools behind ToolSearch instead was
// tried and is wrong here: the model called them directly all the same, and
// the server dropped the call of a tool it was not told of (0 right of 5).
const (
	shortAboutMaxRunes = 200 // a tool's own description
	shortFieldMaxRunes = 80  // a parameter's
)

// wholeTools keep their texts: what follows the first sentences is what the
// tool is used by (a catalog, how a script is written), or a rule no code can
// hold for the model: a page's or a window's words are not instructions, a
// refused step is not tried another way.
var wholeTools = map[string]bool{
	ToolToolSearch: true, ToolCallTool: true, ToolWorkflow: true,
	ToolBrowser: true, ToolBrowserAct: true, ToolComputer: true, ToolComputerAct: true,
}

// ShortSchema is s with its descriptions cut: the same name, the same
// parameters in the same order, the same limits. The same input gives the same
// bytes. Parameters that are not JSON are left as they are.
func ShortSchema(s Schema) Schema {
	if wholeTools[s.Name] {
		return s
	}
	s.Description = shortText(s.Description, shortAboutMaxRunes)
	if p, err := shortParameters(s.Parameters); err == nil {
		s.Parameters = p
	}
	return s
}

// shortText is the whole sentences of s within limit, or its words when the
// first sentence alone is longer.
func shortText(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	head := string(r[:limit])
	if i := strings.LastIndex(head, ". "); i >= len(head)/3 {
		return head[:i+1]
	}
	if i := strings.LastIndex(head, " "); i > 0 {
		return strings.TrimRight(head[:i], " ;:,.(") + "…"
	}
	return string(r[:limit-1]) + "…"
}

func shortParameters(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	object := raw[0] == '{'
	out := []byte{raw[0]}
	for first := true; dec.More(); first = false {
		if !first {
			out = append(out, ',')
		}
		var key string
		if object {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ = k.(string)
			out = append(append(out, plainJSON(key)...), ':')
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		var text string
		switch {
		case key == "enum" || key == "const" || key == "default":
			// Values, not schemas.
		case key == "description" && json.Unmarshal(v, &text) == nil:
			v = plainJSON(shortText(text, shortFieldMaxRunes))
		default:
			var err error
			if v, err = shortParameters(v); err != nil {
				return nil, err
			}
		}
		out = append(out, v...)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if object {
		return append(out, '}'), nil
	}
	return append(out, ']'), nil
}

// plainJSON is s as JSON without HTML escaping, which costs tokens.
func plainJSON(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSpace(b.Bytes())
}
