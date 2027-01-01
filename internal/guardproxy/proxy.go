// Package guardproxy is the checking HTTP proxy a caged program reaches the
// network through: the bots' browser, and the Bash tool's commands when their
// internet is limited to a list of sites.
package guardproxy

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Proxy is a caged program's only way to the network. The address check is
// made on the IP each connection really goes to (the dialer's Control hook), so
// a name that resolves inward, a redirect, a script's request and a WebSocket
// are all covered by the same check.
type Proxy struct {
	ln        net.Listener
	srv       *http.Server
	transport *http.Transport
	off       func(host string) error // the person's rules; nil: none
	onRefuse  func(client, host string)
	dial      func(ctx context.Context, network, addr string) (net.Conn, error)

	mu      sync.Mutex
	blocked map[string]time.Time // hosts refused lately
	tunnels map[io.Closer]string // to which host
	offAt   time.Time            // when the person's rules last refused one
	closed  bool
}

const blockedKeep = 2 * time.Minute

// ErrBlocked: the address is one no caged program may reach.
var ErrBlocked = errors.New("engellenen adres (yerel ağ ya da bu bilgisayar)")

// Config says what a proxy lets through.
type Config struct {
	// BlockedIP: addresses no connection may go to; nil refuses every one.
	BlockedIP func(net.IP) bool
	// Off is why a host is closed; nil: none is.
	Off func(host string) error
	// OnRefuse is told of a host Off closed. client is the user name in the
	// proxy address the program was given ("" when it sent none); it only labels
	// the request and opens nothing.
	OnRefuse func(client, host string)
	// Ports, when given, are the only ports to listen on.
	Ports []int
}

// BrowserPorts are where the bots' browsers' proxies listen. They let through
// what a command limited to a list of sites may not reach, so the commands'
// cage closes these ports.
var BrowserPorts = func() (ports []int) {
	for p := 47620; p < 47650; p++ {
		ports = append(ports, p)
	}
	return ports
}()

func listen(ports []int) (ln net.Listener, err error) {
	if len(ports) == 0 {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	for _, port := range ports {
		if ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
			return ln, nil
		}
	}
	return nil, err
}

// Start listens on this computer only.
func Start(cfg Config) (*Proxy, error) {
	blockedIP := cfg.BlockedIP
	ln, err := listen(cfg.Ports)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return ErrBlocked
		}
		host, _, _ = strings.Cut(host, "%")
		if ip := net.ParseIP(host); ip == nil || blockedIP == nil || blockedIP(ip) {
			return ErrBlocked
		}
		return nil
	}}
	p := &Proxy{ln: ln, blocked: map[string]time.Time{}, tunnels: map[io.Closer]string{}, off: cfg.Off, onRefuse: cfg.OnRefuse}
	p.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := d.DialContext(ctx, network, addr)
		if errors.Is(err, ErrBlocked) {
			p.noteBlocked(addr)
			return nil, ErrBlocked
		}
		return c, err
	}
	p.transport = &http.Transport{DialContext: p.dial, MaxIdleConns: 32, IdleConnTimeout: 30 * time.Second, DisableCompression: true}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

func (p *Proxy) Port() int { return p.ln.Addr().(*net.TCPAddr).Port }

func (p *Proxy) Close() {
	_ = p.srv.Close()
	p.transport.CloseIdleConnections()
	p.mu.Lock()
	p.closed = true
	for c := range p.tunnels {
		_ = c.Close()
	}
	p.mu.Unlock()
}

// HostKey is a host as the rules compare it, taken from a host or host:port.
func HostKey(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		addr = h
	}
	return strings.TrimSuffix(strings.ToLower(strings.Trim(addr, "[]")), ".")
}

func (p *Proxy) noteBlocked(addr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for h, at := range p.blocked {
		if now.Sub(at) > blockedKeep {
			delete(p.blocked, h)
		}
	}
	if len(p.blocked) < 1000 {
		p.blocked[HostKey(addr)] = now
	}
}

// WasBlocked: a connection to host was refused since the given time.
func (p *Proxy) WasBlocked(host string, since time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.blocked[HostKey(host)]
	return ok && !at.Before(since)
}

// Refuses is why the person's rules close host; nil when they do not.
func (p *Proxy) Refuses(host string) error {
	if p.off == nil {
		return nil
	}
	return p.off(HostKey(host))
}

// closedByRule answers a request the person's rules refuse.
func (p *Proxy) closedByRule(w http.ResponseWriter, r *http.Request, host string) bool {
	if p.Refuses(host) == nil {
		return false
	}
	p.mu.Lock()
	p.offAt = time.Now()
	p.mu.Unlock()
	if p.onRefuse != nil {
		p.onRefuse(clientName(r), HostKey(host))
	}
	http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
	return true
}

// clientName is the user name of the request's Proxy-Authorization.
func clientName(r *http.Request) string {
	// The header has the form of Authorization, which net/http can read.
	name, _, _ := (&http.Request{Header: http.Header{"Authorization": r.Header.Values("Proxy-Authorization")}}).BasicAuth()
	return name
}

func (p *Proxy) RefusedSince(t time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.offAt.IsZero() && !p.offAt.Before(t)
}

// Cut closes the connections to hosts the rules close now.
func (p *Proxy) Cut() {
	p.transport.CloseIdleConnections()
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, host := range p.tunnels {
		if p.Refuses(host) != nil {
			_ = c.Close()
		}
	}
}

func (p *Proxy) track(c io.Closer, host string, on bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !on {
		delete(p.tunnels, c)
		return true
	}
	if p.closed {
		return false
	}
	p.tunnels[c] = host
	return true
}

// request is a plain HTTP request under way; Close ends it.
type request struct{ cancel context.CancelFunc }

func (r *request) Close() error { r.cancel(); return nil }

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if p.closedByRule(w, r, r.URL.Host) {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	running := &request{cancel}
	if !p.track(running, r.URL.Host, true) {
		return
	}
	defer p.track(running, r.URL.Host, false)
	if p.Refuses(r.URL.Host) != nil { // closed since it was asked for: Cut has not seen it
		return
	}
	out := r.Clone(ctx)
	out.RequestURI = ""
	upgrade := out.Header.Get("Upgrade")
	dropHopHeaders(out.Header)
	if upgrade != "" { // ws:// comes as CONNECT; nothing else may upgrade here
		http.Error(w, "upgrade not supported", http.StatusNotImplemented)
		return
	}
	res, err := p.transport.RoundTrip(out)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, ErrBlocked) {
			code = http.StatusForbidden
		}
		http.Error(w, http.StatusText(code), code)
		return
	}
	defer res.Body.Close()
	dropHopHeaders(res.Header)
	for k, v := range res.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(res.StatusCode)
	flushCopy(w, res.Body)
}

func flushCopy(w http.ResponseWriter, r io.Reader) {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}

func dropHopHeaders(h http.Header) {
	for _, line := range h.Values("Connection") {
		for name := range strings.SplitSeq(line, ",") {
			h.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(name)
	}
}

func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	if p.closedByRule(w, r, r.Host) {
		return
	}
	up, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, ErrBlocked) {
			code = http.StatusForbidden
		}
		http.Error(w, http.StatusText(code), code)
		return
	}
	defer up.Close()
	down, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	if !p.track(up, r.Host, true) || !p.track(down, r.Host, true) {
		p.track(up, r.Host, false)
		return
	}
	defer p.track(up, r.Host, false)
	defer p.track(down, r.Host, false)
	if p.Refuses(r.Host) != nil { // closed since it was asked for: cut has not seen it
		return
	}
	// In the version it was asked in: the nc of macOS, which carries ssh through
	// here, takes no HTTP/1.1.
	if _, err := io.WriteString(down, r.Proto+" 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(up, buf.Reader)
		if t, ok := up.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
	}()
	_, _ = io.Copy(down, up)
}
