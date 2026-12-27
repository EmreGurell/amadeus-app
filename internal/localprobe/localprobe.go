// Package localprobe sends the requests Amadeus makes of its own accord to a
// server that may be a local model server (an Ollama server's /api/version
// and /api/show, K1 and K5): requests the user configured nothing for, so
// they must not leave this machine and its private network.
//
// This is for DETECTION only: asking a server that is not known to be Ollama
// (an OpenAI compatible account's /api/version and the /api/show behind it).
// A native Ollama account's host the user named themselves, so what is asked
// of it uses ConfiguredClient.
//
// Two guards, both needed: a name check before anything is sent
// (IsLocalHost: loopback, private, CGNAT, "localhost", ".local"), and, the one that
// holds, a check of the address the connection is actually made to (Client):
// a ".local" name or any other may resolve to a public address, and a local
// server may redirect elsewhere. A probe never follows a redirect, connects
// only to a loopback, private (RFC 1918, IPv6 unique local, CGNAT) or
// link-local address, goes through no proxy and carries no credentials from the URL
// (URL).
package localprobe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ErrNotLocal is a connection a probe refused: its address is not on this
// machine or a private network.
var ErrNotLocal = errors.New("localprobe: adres yerel ya da özel ağda değil")

// dialTimeout bounds one connection attempt; the request's own context
// bounds the whole probe.
const dialTimeout = 3 * time.Second

// IsLocalAddr reports whether a probe may connect to a: a loopback, private
// (RFC 1918, IPv6 unique local fc00::/7), CGNAT (100.64.0.0/10) or link-local unicast (169.254/16,
// fe80::/10) address. An IPv4-mapped IPv6 address is judged as the IPv4
// address it carries (::ffff:8.8.8.8 is public).
func IsLocalAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && (a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || cgnat.Contains(a))
}

// cgnat is the shared address space (RFC 6598, 100.64.0.0/10) that Tailscale
// and similar overlay networks hand out: a machine on the user's own network.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// IsLocalHost is the name check made before anything is sent: host (a URL's
// Hostname, no brackets) is "localhost", a ".local" name (a trailing dot
// either way), or a literal loopback or private address. Names are not
// resolved here (Client checks the address connected to); any other name
// counts as public.
func IsLocalHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	if host == "localhost" || (strings.HasSuffix(host, ".local") && len(host) > len(".local")) {
		return true
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || cgnat.Contains(a)
}

// URL is the probe URL for path on the server at base: base's scheme, host
// and path (a prefix such as "/ollama" is kept) with path after it; never its
// userinfo, query or fragment, so no credential written into a configured
// URL goes out with a probe. An error for anything but an http or https URL
// with a host.
func URL(base, path string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return "", fmt.Errorf("localprobe: adres okunamadı")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("localprobe: yalnız http ya da https adresi yoklanır")
	}
	out := url.URL{Scheme: u.Scheme, Host: u.Host, Path: strings.TrimRight(u.Path, "/") + path}
	return out.String(), nil
}

// Client is the client a probe goes out with, built on base (nil:
// http.DefaultClient) without changing it: it never follows a redirect (the
// 3xx is the answer, which no probe takes as a success), and, when base's
// transport is an *http.Transport (http.DefaultTransport when it has none), a
// copy of it that goes through no proxy, keeps no idle connection and
// connects only to an address IsLocalAddr allows, checked after the name is
// resolved and again on the socket itself. Any other RoundTripper cannot be
// guarded, so the client refuses to send (ErrNotLocal); only a test can let
// one through (allowUnknownTransport).
func Client(base *http.Client) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	rt := c.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	if tr, ok := rt.(*http.Transport); ok {
		guarded := tr.Clone()
		guarded.Proxy = nil
		guarded.DisableKeepAlives = true
		guarded.DialContext = dialLocal
		guarded.DialTLSContext = nil
		guarded.Dial = nil    //nolint:staticcheck // cleared so DialContext is the only dialer
		guarded.DialTLS = nil //nolint:staticcheck // likewise
		rt = guarded
	} else if !allowUnknownTransport {
		// The address guard cannot be put on a transport that is not ours
		// to rebuild, so nothing is sent through it.
		rt = refusingTransport{}
	}
	c.Transport = rt
	return &c
}

// allowUnknownTransport lets a test's own RoundTripper through Client. Only
// tests set it; no production path does.
var allowUnknownTransport bool

// refusingTransport sends nothing: a probe whose transport cannot be guarded
// is not made, so the answer is "not Ollama" / unreadable.
type refusingTransport struct{}

func (refusingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("localprobe: %w", ErrNotLocal)
}

// ConfiguredClient is the client for a server the user named as the one to
// talk to (a native Ollama account's own host): the base's transport is kept
// as it is (its dialer, proxy and certificates, so the host is reached however
// the chat requests reach it, a public address included), but, as with
// Client, a redirect is never followed: the 3xx is the answer, so nothing the
// account carries goes to another host. nil base is http.DefaultClient's
// behavior. The base is not changed.
//
// Only for a server the user configured. Asking a server not known to be
// Ollama (detection) is Client's, which keeps to local addresses.
func ConfiguredClient(base *http.Client) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// lookup resolves a name; a variable so tests resolve without a network.
var lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// dialLocal connects to addr only when every address its host resolves to is
// local: a name that also resolves to a public address is refused whole.
func dialLocal(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		addrs, err = lookup(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("localprobe: %w", ErrNotLocal)
	}
	for _, a := range addrs {
		if !IsLocalAddr(a) {
			return nil, fmt.Errorf("localprobe: %w", ErrNotLocal)
		}
	}
	var last error
	for _, a := range addrs {
		conn, err := rawDial(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// rawDial opens the socket, the last step; a variable so a test can refuse
// to open one for a public address.
var rawDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout, Control: control}
	return d.DialContext(ctx, network, addr)
}

// control is the socket's last check before it connects: the address it is
// about to connect to must be local, whatever name led to it.
func control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("localprobe: %w", ErrNotLocal)
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !IsLocalAddr(a) {
		return fmt.Errorf("localprobe: %w", ErrNotLocal)
	}
	return nil
}
