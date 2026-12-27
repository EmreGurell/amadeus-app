// Package vaultsearch is semantic search over the vault's notes.
//
// Notes are embedded only by a model that runs on this machine: an Ollama
// account whose base URL is a loopback address. A note's text never goes to a
// hosted provider, so when the configured embedding account is not local the
// index is not built and search answers with keyword matching alone.
package vaultsearch

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
)

// IsLocalAccount reports whether the account's Ollama endpoint is on this machine.
func IsLocalAccount(account accounts.Account) bool {
	base := strings.TrimSpace(account.BaseURL)
	if base == "" {
		base = modelcatalog.OllamaBaseURL
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	host := parsed.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewLocalClient is the HTTP client note text is sent through. It cannot be led
// off this machine: no proxy (an environment HTTP_PROXY would carry the request
// elsewhere), no redirect (a 307 would replay the body at another address), and
// every connection is checked at dial time to go to a loopback IP, whatever
// name the account's base URL used and whatever that name resolves to.
func NewLocalClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: loopbackOnly}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// loopbackOnly is a net.Dialer Control: it sees the address the connection is
// about to be made to, after name resolution.
func loopbackOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errNotLocal
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return errNotLocal
}

var errNotLocal = errors.New("vault search: the embedding endpoint is not on this machine")
