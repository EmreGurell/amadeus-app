package browser

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
)

// guardProxy is the browser's only way to the network. The address check is
// made on the IP each connection really goes to (the dialer's Control hook), so
// a name that resolves inward, a redirect, a script's request and a WebSocket
// are all covered by the same check.
type guardProxy struct {
	ln        net.Listener
	srv       *http.Server
	transport *http.Transport
	off       func(host string) error // the person's rules (Rules); nil: none
	dial      func(ctx context.Context, network, addr string) (net.Conn, error)

	mu      sync.Mutex
	blocked map[string]time.Time // hosts refused lately
	tunnels map[net.Conn]string  // to which host
	offAt   time.Time            // when the person's rules last refused one
	closed  bool
}

const blockedKeep = 2 * time.Minute

// ErrBlocked: the address is one the browser must not reach.
var ErrBlocked = errors.New("engellenen adres (yerel ağ ya da bu bilgisayar)")

func startProxy(blockedIP func(net.IP) bool, off func(host string) error) (*guardProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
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
	p := &guardProxy{ln: ln, blocked: map[string]time.Time{}, tunnels: map[net.Conn]string{}, off: off}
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

func (p *guardProxy) port() int { return p.ln.Addr().(*net.TCPAddr).Port }

func (p *guardProxy) close() {
	_ = p.srv.Close()
	p.transport.CloseIdleConnections()
	p.mu.Lock()
	p.closed = true
	for c := range p.tunnels {
		_ = c.Close()
	}
	p.mu.Unlock()
}

func hostKey(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		addr = h
	}
	return strings.TrimSuffix(strings.ToLower(strings.Trim(addr, "[]")), ".")
}

func (p *guardProxy) noteBlocked(addr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for h, at := range p.blocked {
		if now.Sub(at) > blockedKeep {
			delete(p.blocked, h)
		}
	}
	if len(p.blocked) < 1000 {
		p.blocked[hostKey(addr)] = now
	}
}

// wasBlocked: a connection to host was refused since the given time.
func (p *guardProxy) wasBlocked(host string, since time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.blocked[hostKey(host)]
	return ok && !at.Before(since)
}

// refuses is why the person's rules close host; nil when they do not.
func (p *guardProxy) refuses(host string) error {
	if p.off == nil {
		return nil
	}
	return p.off(hostKey(host))
}

// closedByRule answers a request the person's rules refuse.
func (p *guardProxy) closedByRule(w http.ResponseWriter, host string) bool {
	if p.refuses(host) == nil {
		return false
	}
	p.mu.Lock()
	p.offAt = time.Now()
	p.mu.Unlock()
	http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
	return true
}

func (p *guardProxy) refusedSince(t time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.offAt.IsZero() && !p.offAt.Before(t)
}

// cut closes the connections to hosts the rules close now.
func (p *guardProxy) cut() {
	p.transport.CloseIdleConnections()
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, host := range p.tunnels {
		if p.refuses(host) != nil {
			_ = c.Close()
		}
	}
}

func (p *guardProxy) track(c net.Conn, host string, on bool) bool {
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

func (p *guardProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if p.closedByRule(w, r.URL.Host) {
		return
	}
	out := r.Clone(r.Context())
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

func (p *guardProxy) tunnel(w http.ResponseWriter, r *http.Request) {
	if p.closedByRule(w, r.Host) {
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
	if p.refuses(r.Host) != nil { // closed since it was asked for: cut has not seen it
		return
	}
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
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
