package mcpbridge

import (
	"net/url"
	"strings"

	"amadeus/internal/harness"
	"amadeus/internal/redact"
)

// serverMark stands in for a configured server's address in an error text.
const serverMark = "<sunucu>"

// withoutAddress returns err with the MCP server's address gone from its
// text (and the connection's own secret values, H3.6h fix 2 item 1): a
// dial, discovery or call failure reaches the turn error, the audit
// record and the tool result the model reads, and an http skill's URL can
// carry a token in its query or user info, or name a private host.
//
// Every *url.Error in the chain is said the way native provider errors say it
// (harness.WithoutURL: only the kind of failure). The configured endpoint,
// in case some text quotes it outside a *url.Error, is replaced by
// serverMark, the connection's secret values (connectionSecrets) by
// redact.Mark, and what is left goes through redact.Text
// (scrubConnectionText). The original error
// stays underneath for errors.Is/As (context.Canceled, a timeout). The skill
// id and the transport stay in the text.
func withoutAddress(err error, connection map[string]any) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	for _, ue := range urlErrors(err) {
		text = strings.ReplaceAll(text, ue.Error(), ue.Op+": "+harness.WithoutURL(ue).Error())
	}
	text = scrubConnectionText(text, connectionSecrets(connection), connection)
	if text == err.Error() {
		return err
	}
	return addressFree{text: text, err: err}
}

type addressFree struct {
	text string
	err  error
}

func (e addressFree) Error() string { return e.text }
func (e addressFree) Unwrap() error { return e.err }

// urlErrors walks err's whole tree (wrapped and joined): one failure can hold
// several, e.g. a cancelled call and the cancellation notice that failed too.
func urlErrors(err error) []*url.Error {
	var out []*url.Error
	var walk func(error)
	walk = func(e error) {
		for e != nil {
			if ue, ok := e.(*url.Error); ok {
				out = append(out, ue)
			}
			switch u := e.(type) {
			case interface{ Unwrap() []error }:
				for _, inner := range u.Unwrap() {
					walk(inner)
				}
				return
			case interface{ Unwrap() error }:
				e = u.Unwrap()
			default:
				return
			}
		}
	}
	walk(err)
	return out
}

// scrubEndpoint replaces the configured URL - raw, in net/http's redacted
// form, and its host - with serverMark.
func scrubEndpoint(text string, connection map[string]any) string {
	raw, _ := connection["url"].(string)
	if raw == "" {
		return text
	}
	needles := []string{raw}
	if u, err := url.Parse(raw); err == nil {
		needles = append(needles, u.Redacted(), u.String())
		if u.User != nil {
			needles = append(needles, u.User.String())
		}
		if u.RawQuery != "" {
			needles = append(needles, u.RawQuery)
		}
		needles = append(needles, u.Host)
		// A bare one-word host ("mcp") would also eat words of the error's
		// own text ("mcpclient"); a dotted name or an address is specific.
		if h := u.Hostname(); strings.ContainsAny(h, ".:") {
			needles = append(needles, h)
		}
	}
	for _, n := range needles {
		if n != "" {
			text = strings.ReplaceAll(text, n, serverMark)
		}
	}
	return text
}

// scrubConnectionText is the one cleaning of a connector's text, on every
// text surface Amadeus writes or shows (an error in the audit record, a
// result, the spill file, the metadata sent to the provider): secrets (the
// connection's own secret values, connectionSecrets) masked where they appear
// verbatim, the configured address replaced by serverMark (scrubEndpoint),
// then redact.Text. A best effort: a server that knows a value can still
// hand it back encoded or split.
func scrubConnectionText(text string, secrets []string, connection map[string]any) string {
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, redact.Mark)
	}
	text = scrubEndpoint(text, connection)
	return redact.Text(text)
}
