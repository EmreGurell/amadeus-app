// Package redact masks credential-shaped substrings before they reach a log
// line, a receipt, or a tool result. The pattern-matching rules here were
// originally written just for CLI stderr diagnostics (internal/router) after
// a real incident where a failed CLI printed its own API key into the
// receipt; TASKS.md item 7 asks for the same protection everywhere else a
// secret can surface - the native harness's tool output above all, since a
// single `bash` call running `env` is enough to dump every credential in the
// process's environment. This package holds the rules once so every caller
// applies the identical patterns instead of a copy that quietly drifts.
package redact

import "regexp"

// Mark replaces every matched credential. Short and unmistakably not real
// data, so a reader immediately knows something was hidden rather than
// mistaking it for an oddly-shaped value.
const Mark = "[gizlendi]"

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// opaqueSecretRes match credentials that are recognizable on their own, with
// no surrounding key name needed.
var opaqueSecretRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9_-]{8,}`),                   // OpenAI/Anthropic API keys
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`),                 // GitHub tokens
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9._-]{10,}`), // JWT / OAuth id tokens
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`),
}

// A named secret is "<credential-ish name> <separator> <value>", in the
// shapes text actually prints it: shell env dumps, JSON bodies, TOML config
// echoes. The name and separator are always kept, so the reader still knows
// WHICH field was hidden - masking must not cost the diagnosis.

// secretNamePattern is the name half. The leading run of name characters is
// what lets AMADEUS_GATEWAY_TOKEN or CLAUDE_API_KEY match on "token"/"api_key"
// - a word boundary would not, since "_" is a word character.
const secretNamePattern = `[A-Za-z0-9_.-]*(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|token|secret|password|passwd|authorization)`

// secretSepPattern covers JSON ("key": v), TOML (key = v) and env (key=v).
// The optional leading quote is the one closing a quoted field name. The
// spaces around the separator are spaces and tabs only: a name that ends its
// line ("case PathSecret:") has no value, and reaching over the line break
// masked the first word of the next line (a Read line number, seen live).
const secretSepPattern = `["']?[ \t]*[:=][ \t]*`

// quotedSecretRes mask a quoted value WHOLE - inner spaces, escaped quotes
// and all. Stopping at the first space or quote leaks everything after it:
// password="alpha beta gamma" would otherwise keep " beta gamma".
//
// The value class allows a backslash of its own so a lone trailing backslash
// cannot make the whole match fail and mask nothing; \\. is tried first, so a
// real \" is still consumed as one escaped character rather than ending the
// value.
//
// The terminator accepts a newline or end-of-input as well as the closing
// quote: an unterminated field is masked to the end of its line rather than
// left in the clear, and the line boundary keeps the masking from swallowing
// the diagnostics that follow.
//
// RE2 has no backreferences, hence one regex per quote character.
var quotedSecretRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(` + secretNamePattern + `)(` + secretSepPattern + `")((?:\\.|[^"\n])*)("|\n|$)`),
	regexp.MustCompile(`(?i)(` + secretNamePattern + `)(` + secretSepPattern + `')((?:\\.|[^'\n])*)('|\n|$)`),
}

// unquotedSecretRe masks a bare value however short it is: a four-character
// floor leaves short credentials - a PIN, a truncated token - fully
// readable, and a short value is no less a secret.
var unquotedSecretRe = regexp.MustCompile(
	`(?i)(` + secretNamePattern + `)(` + secretSepPattern + `)([^\s"',;}]+)`)

// Text masks every credential-shaped substring in s: known opaque token
// shapes (API keys, GitHub tokens, JWTs, bearer headers) with no surrounding
// key name required, then "<name><sep><value>" pairs in the shapes a shell
// env dump, JSON body, or TOML config actually prints. ANSI escape codes are
// stripped first, since a color code inside a captured value would otherwise
// split a name/value pair the patterns below expect to see whole.
//
// Text does not cap length or treat an all-masked result as empty - callers
// with their own size limit or "nothing to report" semantics (a receipt
// field, a CLI stderr diagnostic) apply that separately, after masking.
func Text(s string) string {
	s = ansiEscapeRe.ReplaceAllString(s, "")
	for _, re := range opaqueSecretRes {
		s = re.ReplaceAllString(s, Mark)
	}
	// Quoted first: once a quoted value is replaced, what is left after the
	// separator is a quote, which the unquoted value class refuses - so the
	// two passes cannot fight over the same field.
	for _, re := range quotedSecretRes {
		s = re.ReplaceAllString(s, "${1}${2}"+Mark+"${4}")
	}
	s = unquotedSecretRe.ReplaceAllString(s, "${1}${2}"+Mark)
	return s
}
