package redact

import (
	"strings"
	"testing"
)

func TestTextMasksCredentials(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		secret string
	}{
		{"anthropic key", "auth failed for sk-ant-api03-AAAABBBBCCCCDDDD", "sk-ant-api03-AAAABBBBCCCCDDDD"},
		{"github token", "remote: ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345 rejected", "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJl expired", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.c2lnbmF0dXJl"},
		{"bearer header", "Authorization: Bearer abcdef0123456789xyz", "abcdef0123456789xyz"},
		{"env dump", `CLAUDE_API_KEY=hunter2hunter2 not accepted`, "hunter2hunter2"},
		{"json body", `{"access_token":"ya29.aVeryLongValue","expires_in":3600}`, "ya29.aVeryLongValue"},
		// The concrete scenario TASKS.md item 7 names: a bash tool running
		// `env` dumps the gateway's own bearer secrets.
		{"gateway bearer env dump", "AMADEUS_GATEWAY_TOKEN=abcDEF1234567890xyz", "abcDEF1234567890xyz"},
		{"tasks bearer env dump", "AMADEUS_TASKS_TOKEN=zyxWVU0987654321abc", "zyxWVU0987654321abc"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Text(c.in)
			if strings.Contains(got, c.secret) {
				t.Fatalf("Text(%q) = %q, still contains the credential", c.in, got)
			}
			if !strings.Contains(got, Mark) {
				t.Fatalf("Text(%q) = %q, want it to show something was hidden", c.in, got)
			}
		})
	}
}

// Found in review (originally against the CLI stderr path this was written
// for): the value pattern stopped at the first space or quote, so everything
// after it stayed in the clear, and anything shorter than four characters
// was never masked at all. Values below are obvious placeholders, never real
// credentials.
func TestTextMasksWholeQuotedAndShortValues(t *testing.T) {
	cases := []struct {
		name  string
		in    string
		leaks []string // substrings that must not survive
		keeps []string // diagnosis that must survive
	}{
		{
			name:  "spaces inside a quoted value",
			in:    `config error: password="alpha beta gamma" rejected`,
			leaks: []string{"alpha", "beta", "gamma"},
			keeps: []string{"config error", "password=", "rejected"},
		},
		{
			name:  "escaped quote inside a JSON value",
			in:    `{"api_key":"aa\"bb cc","model":"opus"}`,
			leaks: []string{"aa", "bb", "cc"},
			keeps: []string{`"model":"opus"`},
		},
		{
			name:  "single-quoted TOML value",
			in:    `auth_token = 'one two three'`,
			leaks: []string{"one", "two", "three"},
			keeps: []string{"auth_token"},
		},
		{
			name:  "short unquoted value",
			in:    `token=abc rejected`,
			leaks: []string{"abc"},
			keeps: []string{"token=", "rejected"},
		},
		{
			name:  "single character value",
			in:    `secret: x`,
			leaks: []string{": x"},
			keeps: []string{"secret"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Text(c.in)
			for _, leak := range c.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("Text(%q) = %q, still leaks %q", c.in, got, leak)
				}
			}
			for _, keep := range c.keeps {
				if !strings.Contains(got, keep) {
					t.Errorf("Text(%q) = %q, lost the diagnosis %q", c.in, got, keep)
				}
			}
			if !strings.Contains(got, Mark) {
				t.Errorf("Text(%q) = %q, want it to show something was hidden", c.in, got)
			}
		})
	}
}

// Masking is applied once and stays applied - a second pass (receipt.Write
// and the CLI stderr path both mask independently, so double-masking can
// happen on one string) must not start eating the mark itself or the text
// around it.
func TestTextIsStable(t *testing.T) {
	in := `password="alpha beta" and token=xy`
	once := Text(in)
	if twice := Text(once); twice != once {
		t.Fatalf("Text not stable:\n first: %q\nsecond: %q", once, twice)
	}
}

// Masking must not eat the diagnosis: plain text with no credential shape in
// it has to survive untouched.
func TestTextKeepsPlainText(t *testing.T) {
	in := "Error: CODEX_HOME points to /srv/nope, but that path does not exist"
	if got := Text(in); got != in {
		t.Fatalf("Text(%q) = %q, want it unchanged", in, got)
	}
}
