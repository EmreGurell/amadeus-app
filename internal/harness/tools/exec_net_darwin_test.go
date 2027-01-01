//go:build darwin

package tools

// H5.2c against the real sandbox-exec: with the list on, the proxy is the only
// way out of a command.

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/guardproxy"
	"amadeus/internal/harness/sandbox"
)

func newNetEnv(t *testing.T, sites ...string) (*sbxEnv, *httptest.Server) {
	t.Helper()
	e := newSbxEnv(t, "root")
	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	sandbox.SetNetwork(sandbox.NetworkSetting{Network: sandbox.NetworkSites, Sites: sites})
	old := commandBlockedIP
	commandBlockedIP = func(net.IP) bool { return false } // the test's server is on this computer
	t.Cleanup(func() { commandBlockedIP = old; sandbox.SetNetwork(sandbox.NetworkSetting{}) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "geldi") }))
	t.Cleanup(srv.Close)
	return e, srv
}

func TestCommandReachesOnlyTheListedSites(t *testing.T) {
	e, srv := newNetEnv(t, "127.0.0.1")
	// --noproxy '' sends even a local address through the proxy.
	viaProxy := "curl -sS --max-time 10 --noproxy '' " + srv.URL
	if out := e.mustRun(t, viaProxy); !strings.Contains(out, "geldi") || strings.Contains(out, "[sandbox:") {
		t.Fatalf("a listed site: %q", out)
	}
	sandbox.SetNetwork(sandbox.NetworkSetting{Network: sandbox.NetworkSites})
	if out := e.run(t, viaProxy).Output; strings.Contains(out, "geldi") || !strings.Contains(out, "not on the list: 127.0.0.1") {
		t.Fatalf("taken off the list: %q", out)
	}
	res := e.run(t, "curl -sS --max-time 10 https://listede-yok.example/")
	if !res.IsError || !strings.Contains(res.Output, "not on the list: listede-yok.example") || !strings.Contains(res.Output, "unsandboxed: true") {
		t.Fatalf("not listed: %+v", res)
	}
	if out := e.run(t, `eval "$GIT_SSH_COMMAND -o BatchMode=yes git@listede-yok.example"`).Output; !strings.Contains(out, "asked for over ssh is not on it") {
		t.Fatalf("not listed, over ssh: %q", out)
	}
	// The next command does not carry the refusal of the last one.
	if out := e.mustRun(t, "echo tamam"); strings.Contains(out, "[sandbox:") {
		t.Fatalf("%q", out)
	}
	if out := e.run(t, "curl -sS --max-time 5 --noproxy '*' https://github.com").Output; !strings.Contains(out, "without the proxy") {
		t.Fatalf("a listed site around the proxy: %q", out)
	}
}

func TestCommandHasNoWayAroundTheProxy(t *testing.T) {
	e, _ := newNetEnv(t)
	direct := "curl -s -o /dev/null --max-time 5 --noproxy '*' http://1.1.1.1/"
	sandbox.SetNetwork(sandbox.NetworkSetting{Network: sandbox.NetworkOpen})
	if e.run(t, direct).IsError {
		t.Skip("no internet here: nothing to show")
	}
	sandbox.SetNetwork(sandbox.NetworkSetting{Network: sandbox.NetworkSites})
	for _, cmd := range []string{
		direct,
		"/usr/bin/nc -z -w 3 1.1.1.1 443",
		"dig +time=2 +tries=1 @1.1.1.1 example.com",
		"ping -c 1 -t 3 1.1.1.1",
		// Names asked of the system leave this computer too.
		`python3 -c "import socket; socket.getaddrinfo('example.com', 443)"`,
		"(dns-sd -Q example.com A & p=$!; sleep 2; kill $p) 2>&1 | grep -q Add",
	} {
		if res := e.run(t, cmd); !res.IsError {
			t.Errorf("%s got out: %s", cmd, res.Output)
		}
	}
}

func TestLimitedCommandKeepsThisComputer(t *testing.T) {
	e, srv := newNetEnv(t)
	if out := e.mustRun(t, "curl -sS --max-time 10 "+srv.URL); !strings.Contains(out, "geldi") {
		t.Fatalf("a server on this computer: %q", out)
	}
	out := e.mustRun(t, `echo merhaba > index.html
python3 -m http.server 48917 --bind 127.0.0.1 >/dev/null 2>&1 & server=$!
for i in 1 2 3 4 5 6 7 8 9 10; do sleep 0.3; curl -s --max-time 2 http://127.0.0.1:48917/index.html && break; done
kill $server`)
	if !strings.Contains(out, "merhaba") {
		t.Fatalf("a server of its own: %q", out)
	}
	// The browser's proxy follows other rules, so its ports are closed.
	port := 0
	for _, p := range guardproxy.BrowserPorts {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			defer func() { _ = ln.Close() }()
			port = p
			break
		}
	}
	if port == 0 {
		t.Skip("every browser port is taken")
	}
	if res := e.run(t, fmt.Sprintf("/usr/bin/nc -z -w 3 127.0.0.1 %d", port)); !res.IsError {
		t.Fatal("a command reached the browser's port")
	}
}

func TestRefusedSiteOfAJobIsInItsReportAndOnTheCard(t *testing.T) {
	e, _ := newNetEnv(t)
	jobs := NewJobManager()
	e.wd.ConfigureJobs(JobScope{Manager: jobs, Session: "sbx"})
	log := &cardLog{}
	e.wd.ConfigureUnsandbox(log.host(true, true))
	cmd := "curl -sS --max-time 10 https://listede-yok.example/ > sonuc.txt; test -s sonuc.txt; touch " + filepath.Join(e.home, "x")
	if res := e.run(t, cmd, "run_in_background", true); res.IsError {
		t.Fatalf("start: %+v", res)
	}
	var hosts []string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var ok bool
		if _, ok, hosts = e.wd.cageFailures().lookup(cmd, e.wd.Root()); ok {
			break
		}
	}
	if len(hosts) != 1 || hosts[0] != "listede-yok.example" {
		t.Fatalf("hosts %v", hosts)
	}
	_ = e.run(t, cmd, "unsandboxed", true)
	if len(log.summaries) != 1 || !strings.Contains(log.summaries[0], "Listende olmayan site: listede-yok.example") {
		t.Fatalf("card: %v", log.summaries)
	}
}

func TestProxyVariablesReplaceTheOldOnes(t *testing.T) {
	env := proxyEnv([]string{"PATH=/bin", "https_proxy=http://eski:1", "JAVA_TOOL_OPTIONS=-Xmx1g"}, "ID", 5000)
	all := "\n" + strings.Join(env, "\n") + "\n"
	for _, want := range []string{"\nPATH=/bin\n", "\nhttps_proxy=http://ID:x@127.0.0.1:5000\n", "\nJAVA_TOOL_OPTIONS=-Xmx1g -Dhttp.proxyHost=127.0.0.1 "} {
		if strings.Count(all, want) != 1 {
			t.Errorf("%q in %s", want, all)
		}
	}
	if strings.Contains(all, "eski") {
		t.Errorf("the old proxy is still there: %s", all)
	}
}
