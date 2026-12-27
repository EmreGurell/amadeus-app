package memoryreview

import (
	"strings"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// Shape is the conversation text a review sends: masked first (a secret is
// never cut in half and left readable), then the tail that starts at the
// n-th last person message, then each message cut to MaxMessageRunes, then
// the whole kept to MaxInputRunes with the newest messages. Empty messages go.
// The result may hold no person message at all (the caller treats that as
// no source).
func Shape(msgs []Message, n int) []Message {
	clean := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != RoleUser && m.Role != RoleAssistant {
			continue
		}
		text := strings.TrimSpace(redact.Text(m.Text))
		if text == "" {
			continue
		}
		clean = append(clean, Message{Role: m.Role, Text: text})
	}
	if n < 1 {
		n = 1
	}
	start, seen := 0, 0
	for i := len(clean) - 1; i >= 0; i-- {
		if clean[i].Role == RoleUser {
			seen++
			if seen == n {
				start = i
				break
			}
		}
	}
	tail := clean[start:]
	for i := range tail {
		tail[i].Text = cutRunes(tail[i].Text, MaxMessageRunes)
	}
	total, keep := 0, len(tail)
	for i := len(tail) - 1; i >= 0; i-- {
		size := utf8.RuneCountInString(tail[i].Text)
		if total+size > MaxInputRunes {
			break
		}
		total += size
		keep = i
	}
	return append([]Message(nil), tail[keep:]...)
}

// cutRunes is s cut to at most max runes.
func cutRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}

// HasPerson reports whether msgs holds a person message.
func HasPerson(msgs []Message) bool {
	for _, m := range msgs {
		if m.Role == RoleUser {
			return true
		}
	}
	return false
}

// evidenceHaystack is the person's messages, white space made single, one
// string per message: what an evidence quote is looked for in. Never the
// bot's text.
func evidenceHaystack(msgs []Message) []string {
	var out []string
	for _, m := range msgs {
		if m.Role == RoleUser {
			out = append(out, strings.Join(strings.Fields(m.Text), " "))
		}
	}
	return out
}
