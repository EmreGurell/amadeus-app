package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxRedirects matches net/http's own default limit.
const maxRedirects = 10

// errCrossOriginRedirect stops a redirect to another scheme, host or port:
// the request body is the JSON-RPC call with the model's arguments, and the
// configured server is the only one the skill was set up to talk to.
var errCrossOriginRedirect = errors.New("mcpclient: başka bir kökene yönlendirme izlenmez")

// dialHTTP connects to connection's url over the streamable HTTP
// transport. bearer_token_env, despite its name, holds an already-resolved
// real bearer token by the time it reaches the gateway (skill-secrets.ts
// resolves the $SECRET: placeholder before push) - not an env var name and
// not a placeholder, so it is used directly as the Authorization value.
//
// The token goes only to the configured server's origin (scheme + host +
// port), and a redirect is followed only inside that origin.
func dialHTTP(ctx context.Context, skillID string, connection map[string]any) (*Session, error) {
	return dialHTTPVia(ctx, skillID, connection, nil)
}

// dialHTTPVia is dialHTTP over base; nil is http.DefaultTransport.
func dialHTTPVia(ctx context.Context, skillID string, connection map[string]any, base http.RoundTripper) (*Session, error) {
	raw, _ := connection["url"].(string)
	if raw == "" {
		return nil, fmt.Errorf("mcpclient: %s: connection.url is required for http", skillID)
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		// url.Parse's own error quotes the whole URL; it is not repeated.
		return nil, fmt.Errorf("mcpclient: %s: connection.url is not a valid http(s) URL", skillID)
	}
	origin, ok := originOf(endpoint)
	if !ok {
		return nil, fmt.Errorf("mcpclient: %s: connection.url is not a valid http(s) URL", skillID)
	}
	token, _ := connection["bearer_token_env"].(string)

	t := &mcp.StreamableClientTransport{Endpoint: raw, HTTPClient: &http.Client{
		Transport: &bearerTransport{token: token, origin: origin, base: base},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if target, ok := originOf(req.URL); !ok || target != origin {
				return errCrossOriginRedirect
			}
			if len(via) >= maxRedirects {
				return fmt.Errorf("mcpclient: %d yönlendirmeden sonra durdu", maxRedirects)
			}
			return nil
		},
	}}

	return connectSession(ctx, skillID, t, nil)
}

// originOf is scheme://host:port with the scheme and host lower-cased and the
// port read as a number and written out again, the scheme's default filled
// in: https://h, https://H:443 and https://h:0443 are one origin. A port that
// is not a number in 1-65535 gives no origin (ok false), so it never matches -
// not even another invalid one. An IPv6 host keeps its brackets.
func originOf(u *url.URL) (string, bool) {
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		default:
			return "", false
		}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	return scheme + "://" + net.JoinHostPort(host, strconv.FormatUint(n, 10)), true
}
