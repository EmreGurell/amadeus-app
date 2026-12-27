package openaicompat

import (
	"encoding/json"
	"strings"

	"amadeus/internal/redact"
)

// The account's own API key must not leave this adapter inside provider text.
// A server quotes the key it refused in its error body, and a model that read
// a key out of a tool result can repeat it in its answer, its reasoning or a
// tool argument - all of which reach the event stream, the saved conversation
// and the request log. redact.Text only masks the credential shapes it has
// patterns for, and a key of any length or shape is still this account's
// secret, so the key itself is masked separately: every non-empty key, in
// every byte of provider text that leaves the adapter.

// mask replaces the key wherever it appears in s. For text that arrives whole.
func (p *Provider) mask(s string) string {
	if p.key == "" || s == "" {
		return s
	}
	return strings.ReplaceAll(s, p.key, redact.Mark)
}

// maskArguments is mask for a tool call's arguments. JSON may spell the same
// string in more than one way (\u0061 for a), so valid JSON is searched by
// value; it is rewritten only when a string in it carries the key and comes
// back byte for byte otherwise.
func (p *Provider) maskArguments(args string) string {
	if p.key == "" || args == "" {
		return args
	}
	dec := json.NewDecoder(strings.NewReader(args))
	dec.UseNumber() // a rewrite must not change the numbers
	var v any
	if !json.Valid([]byte(args)) || dec.Decode(&v) != nil {
		return p.mask(args)
	}
	v, changed := p.maskStrings(v)
	if !changed {
		return p.mask(args) // a key made of digits can still be a number
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return p.mask(args)
	}
	return strings.TrimSpace(out.String())
}

// maskStrings masks every string of a decoded JSON value, member names and
// numbers included, and reports whether there was anything to mask.
func (p *Provider) maskStrings(v any) (any, bool) {
	switch v := v.(type) {
	case string:
		return p.mask(v), strings.Contains(v, p.key)
	case json.Number:
		if strings.Contains(v.String(), p.key) {
			return p.mask(v.String()), true
		}
	case []any:
		changed := false
		for i := range v {
			var c bool
			v[i], c = p.maskStrings(v[i])
			changed = changed || c
		}
		return v, changed
	case map[string]any:
		out, changed := make(map[string]any, len(v)), false
		for name, member := range v {
			m, c := p.maskStrings(member)
			out[p.mask(name)] = m
			changed = changed || c || strings.Contains(name, p.key)
		}
		return out, changed
	}
	return v, false
}

// keyMask masks the key in text that arrives in fragments: a key split across
// two chunks would pass a per-fragment replace untouched. Nothing but a
// possible match is delayed - a fragment whose tail cannot begin the key is
// passed on whole, byte for byte - so a stream that never carries the key
// keeps the events it had.
type keyMask struct {
	key string
	// tail is the end of the text so far, as it arrived, that may begin the
	// key: a proper prefix of it.
	tail string
	// out is how much of tail release has already passed on.
	out int
}

func (p *Provider) keyMask() keyMask { return keyMask{key: p.key} }

// write is the part of the text so far that is safe to pass on now.
func (m *keyMask) write(s string) string {
	if m.key == "" {
		return s
	}
	s = m.tail + s
	var b strings.Builder
	// s[from:] is what neither the output nor release has covered yet.
	pos, from := 0, m.out
	for {
		i := strings.Index(s[pos:], m.key)
		if i < 0 {
			break
		}
		i += pos
		b.WriteString(s[from:max(i, from)])
		b.WriteString(redact.Mark)
		pos = i + len(m.key)
		from = pos // past what was released: tail is shorter than the key
	}
	// Hold back the longest suffix that is a prefix of the key. Searched after
	// the last match only, and never in a mark.
	cut := len(s)
	for n := min(len(m.key)-1, len(s)-pos); n > 0; n-- {
		if strings.HasPrefix(m.key, s[len(s)-n:]) {
			cut = len(s) - n
			break
		}
	}
	b.WriteString(s[min(from, cut):cut])
	m.tail, m.out = s[cut:], max(from-cut, 0)
	return b.String()
}

// release passes the held tail on: the stream ended, or other text is about to
// overtake it. The tail stays known, so if this text goes on after all and
// completes the key, the rest of the key is still masked.
func (m *keyMask) release() string {
	s := m.tail[m.out:]
	m.out = len(m.tail)
	return s
}
