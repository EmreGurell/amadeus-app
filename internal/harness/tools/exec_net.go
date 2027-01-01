package tools

// The internet of a caged command when the person limited it to a list of sites
// (H5.2c). The cage leaves one way out, the gateway's proxy, which answers for
// the sites of the list only (sandbox.SiteAllowed) and never for an address of
// the local network. Programs are pointed at it by the usual variables; one that
// ignores them reaches nothing.

import (
	"crypto/rand"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"

	"amadeus/internal/guardproxy"
	"amadeus/internal/harness/sandbox"
)

// commandProxy is the one proxy of all commands. It keeps its port while the
// gateway lives, so what a command left running (a build daemon) keeps its way
// out.
var commandProxy struct {
	mu sync.Mutex
	p  *guardproxy.Proxy
}

// commandNets are the running commands by the name they give the proxy.
var commandNets sync.Map // string -> *commandNet

// commandBlockedIP is BlockedIP; tests reach their own servers through it.
var commandBlockedIP = func(ip net.IP) bool { return BlockedIP(ip) }

func commandProxyPort() (int, error) {
	commandProxy.mu.Lock()
	defer commandProxy.mu.Unlock()
	if commandProxy.p == nil {
		p, err := guardproxy.Start(guardproxy.Config{
			BlockedIP: func(ip net.IP) bool { return commandBlockedIP(ip) },
			Off: func(host string) error {
				if sandbox.SiteAllowed(host) {
					return nil
				}
				return guardproxy.ErrBlocked
			},
			OnRefuse: func(client, host string) {
				if n, ok := commandNets.Load(client); ok {
					n.(*commandNet).refuse(host)
				}
			},
		})
		if err != nil {
			return 0, err
		}
		commandProxy.p = p
	}
	return commandProxy.p.Port(), nil
}

// CutCommandSites ends the commands' open connections to sites that left the
// list.
func CutCommandSites() {
	commandProxy.mu.Lock()
	p := commandProxy.p
	commandProxy.mu.Unlock()
	if p != nil {
		p.Cut()
	}
}

const (
	maxRefusedHosts = 5
	maxShownHost    = 100
)

// commandNet is one command under the list: the sites it was refused.
type commandNet struct {
	id string

	mu    sync.Mutex
	hosts []string
	told  int
}

func newCommandNet() *commandNet { return &commandNet{id: rand.Text()} }

func (n *commandNet) refuse(host string) {
	if len(host) > maxShownHost {
		host = host[:maxShownHost]
	}
	host = escapeForDisplay(strings.ToValidUTF8(host, "?"))
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.hosts) < maxRefusedHosts && !slices.Contains(n.hosts, host) {
		n.hosts = append(n.hosts, host)
	}
}

func (n *commandNet) refused() []string {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.hosts)
}

// noRouteMarkers are what programs that do not use the proxy say.
var noRouteMarkers = []string{
	"Could not resolve host", "nodename nor servname", "no such host", "ENOTFOUND", "Name or service not known",
	"Temporary failure in name resolution", "UnknownHostException",
}

// note is the line for the model: sites refused since the last note, or, for a
// command that failed without asking the proxy, what may be behind it.
func (n *commandNet) note(output string, failed bool) string {
	if n == nil {
		return ""
	}
	n.mu.Lock()
	fresh := slices.Clone(n.hosts[n.told:])
	n.told = len(n.hosts)
	n.mu.Unlock()
	const what = "\n[sandbox: the user limits the internet of commands to a list of sites. "
	switch {
	case len(fresh) > 0:
		s := what + "Refused, not on the list: " + strings.Join(fresh, ", ") + ". Do not try another way to reach it. " +
			"If it is needed, tell the user which site to add (Ayarlar > Güvenlik)"
		if failed {
			s += ", or ask ONCE with the same command and unsandboxed: true; the user is asked on a card and may decline"
		}
		return s + ".]"
	case failed && strings.Contains(output, `Proxy error: "HTTP/1.0 403`): // ssh, through nc: it gives no name
		return what + "The site this command asked for over ssh is not on it. Do not try another way to reach it; tell the user which site to add (Ayarlar > Güvenlik).]"
	case failed && slices.ContainsFunc(noRouteMarkers, func(m string) bool { return strings.Contains(output, m) }):
		return what + "This command seems to have tried to connect without the proxy named in HTTPS_PROXY, which reaches nothing here. " +
			"Use the program's proxy setting; do not look for another way out.]"
	}
	return ""
}

// limit closes policy's network but the proxy and gives the command its
// environment. done forgets the command.
func (n *commandNet) limit(policy *sandbox.Policy, env []string) (withProxy []string, done func(), err error) {
	port, err := commandProxyPort()
	if err != nil {
		return nil, nil, fmt.Errorf("komutların internet denetimi başlatılamadı: %w", err)
	}
	policy.DenyNetwork, policy.LocalNetwork = true, true
	policy.ClosedPorts = guardproxy.BrowserPorts
	commandNets.Store(n.id, n)
	return proxyEnv(env, n.id, port), func() { commandNets.Delete(n.id) }, nil
}

// proxyEnv replaces the proxy variables in env.
func proxyEnv(env []string, id string, port int) []string {
	at := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	proxy, local := "http://"+id+":x@"+at, "localhost,127.0.0.1,::1"
	set := map[string]string{
		"HTTP_PROXY": proxy, "HTTPS_PROXY": proxy, "ALL_PROXY": proxy, "NO_PROXY": local,
		"http_proxy": proxy, "https_proxy": proxy, "all_proxy": proxy, "no_proxy": local,
		"NODE_USE_ENV_PROXY": "1",
		// git over ssh: the name is looked up by the proxy.
		"GIT_SSH_COMMAND": "ssh -o ProxyCommand='/usr/bin/nc -X connect -x " + at + " %h %p'",
	}
	// Java reads no variable of these; it says on stderr that it took this one.
	java := "-Dhttp.proxyHost=127.0.0.1 -Dhttps.proxyHost=127.0.0.1 -Dhttp.proxyPort=" + strconv.Itoa(port) + " -Dhttps.proxyPort=" + strconv.Itoa(port)
	out := make([]string, 0, len(env)+len(set)+1)
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if _, ours := set[name]; ours {
			continue
		}
		if name == "JAVA_TOOL_OPTIONS" {
			java = strings.TrimSpace(value + " " + java)
			continue
		}
		out = append(out, kv)
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		out = append(out, name+"="+set[name])
	}
	return append(out, "JAVA_TOOL_OPTIONS="+java)
}
