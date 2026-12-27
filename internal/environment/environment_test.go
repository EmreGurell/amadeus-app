package environment

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/skills"
)

// noProbes stubs every 6c-3 reachability check to a fixed false/error - a
// unit test must never make a real network call or touch a real PATH.
// stubProbes below overrides individual ones per test.
func noProbes(r *Reporter) {
	r.ollamaAvailable = func(context.Context) bool { return false }
	r.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	r.dialReachable = func(context.Context, string) bool { return false }
}

func testPool(t *testing.T, base string) *accounts.Table {
	t.Helper()
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", Command: "claude", Active: true},
		{ID: "claude-2", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", Command: "claude", Active: false},
		{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: "codex", Active: true},
		{ID: "ollama-qwen", Brand: "ollama", Command: "ollama", Model: "qwen3:8b", Local: true, Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatalf("pool.Add: %v", err)
		}
	}
	// claude-1: logged in (oauthAccount present); claude-2: dir exists, no login;
	// codex-1: auth.json with an id_token carrying an email claim.
	mustWrite(t, filepath.Join(base, "claude-1", ".claude.json"), `{"oauthAccount":{"emailAddress":"ada@example.com"},"projects":{}}`)
	mustWrite(t, filepath.Join(base, "claude-2", ".claude.json"), `{"projects":{}}`)
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"codex@example.com"}`))
	mustWrite(t, filepath.Join(base, "codex-1", "auth.json"), `{"tokens":{"id_token":"eyJhbGciOiJub25lIn0.`+claims+`.sig"}}`)
	return pool
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testConfig(url, base string) Config {
	return Config{CenterURL: url, Token: "tok", ID: "ada-macbook", Name: "Ada MacBook", Kind: KindPC, GatewayVersion: "test", AccountsConfigBaseDir: base}
}

func TestCapabilitiesReadLoginStateFromTheCLIsOwnFiles(t *testing.T) {
	base := t.TempDir()
	r, err := New(testConfig("http://unused", base), testPool(t, base), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	r.hostname = func() (string, error) { return "mac", nil }
	r.goos, r.goarch = "darwin", "arm64"

	got := r.Capabilities()
	want := Capabilities{
		Accounts: []AccountCapability{
			{ID: "claude-1", Brand: "claude", Active: true, LoggedIn: true, Email: "ada@example.com"},
			{ID: "claude-2", Brand: "claude", Active: false, LoggedIn: false},
			{ID: "codex-1", Brand: "codex", Active: true, LoggedIn: true, Email: "codex@example.com"},
			{ID: "ollama-qwen", Brand: "ollama", Active: true, Local: true, LoggedIn: true},
		},
		Hostname: "mac", OS: "darwin", Arch: "arm64",
		MCPServers: []MCPServerCapability{},
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("capabilities = %s\nwant          %s", gotJSON, wantJSON)
	}
}

func TestCapabilitiesUnresolvableConfigDirIsNotLoggedIn(t *testing.T) {
	base := t.TempDir()
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "claude-x", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	r, _ := New(testConfig("http://unused", base), pool, nil, nil)
	noProbes(r)
	caps := r.Capabilities()
	if len(caps.Accounts) != 1 || caps.Accounts[0].LoggedIn || caps.Accounts[0].Email != "" {
		t.Fatalf("capabilities = %+v, want claude-x not logged in", caps.Accounts)
	}
}

// Amadeus#27 6c-3: local tool reachability (ollama_available, mcp_servers).

func TestCapabilitiesReportsOllamaAvailability(t *testing.T) {
	base := t.TempDir()
	r, err := New(testConfig("http://unused", base), accounts.New(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	r.ollamaAvailable = func(context.Context) bool { return true }

	if got := r.Capabilities().OllamaAvailable; !got {
		t.Fatalf("OllamaAvailable = %v, want true", got)
	}
}

func TestCapabilitiesOnlyReportsMCPSkillsNotPromptSkills(t *testing.T) {
	base := t.TempDir()
	table := skills.New()
	mustAddSkill(t, table, skills.Skill{ID: "github-mcp", Name: "GitHub MCP", Type: "mcp", Connection: map[string]any{
		"transport": "stdio", "command": "npx",
	}})
	mustAddSkill(t, table, skills.Skill{ID: "some-prompt-skill", Name: "Some Prompt Skill", Type: "prompt"})

	r, err := New(testConfig("http://unused", base), accounts.New(), table, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	r.lookPath = func(string) (string, error) { return "/usr/bin/npx", nil }

	caps := r.Capabilities()
	if len(caps.MCPServers) != 1 || caps.MCPServers[0].SkillID != "github-mcp" || !caps.MCPServers[0].Connected {
		t.Fatalf("MCPServers = %+v, want exactly one connected github-mcp entry", caps.MCPServers)
	}
}

func TestMCPReachableStdioFollowsPATHLookup(t *testing.T) {
	base := t.TempDir()
	r, err := New(testConfig("http://unused", base), accounts.New(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	conn := map[string]any{"transport": "stdio", "command": "npx"}

	r.lookPath = func(file string) (string, error) {
		if file != "npx" {
			t.Fatalf("lookPath called with %q, want npx", file)
		}
		return "/usr/bin/npx", nil
	}
	if !r.mcpReachable(context.Background(), conn) {
		t.Fatal("mcpReachable = false, want true when lookPath succeeds")
	}

	r.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	if r.mcpReachable(context.Background(), conn) {
		t.Fatal("mcpReachable = true, want false when the command is not on PATH")
	}
}

func TestMCPReachableStdioMissingCommandIsFalseWithoutCallingLookPath(t *testing.T) {
	base := t.TempDir()
	r, err := New(testConfig("http://unused", base), accounts.New(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	r.lookPath = func(string) (string, error) {
		t.Fatal("lookPath should not be called when connection.command is empty")
		return "", nil
	}
	if r.mcpReachable(context.Background(), map[string]any{"transport": "stdio"}) {
		t.Fatal("mcpReachable = true, want false for stdio with no command")
	}
}

func TestMCPReachableHTTPDialsTheURLsHostDefaultingPortByScheme(t *testing.T) {
	base := t.TempDir()
	r, err := New(testConfig("http://unused", base), accounts.New(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	var gotHostport string
	r.dialReachable = func(_ context.Context, hostport string) bool {
		gotHostport = hostport
		return true
	}

	if !r.mcpReachable(context.Background(), map[string]any{"transport": "http", "url": "https://mcp.example.com/sse"}) {
		t.Fatal("mcpReachable = false, want true")
	}
	if gotHostport != "mcp.example.com:443" {
		t.Fatalf("dialReachable hostport = %q, want mcp.example.com:443 (scheme-default port)", gotHostport)
	}

	if !r.mcpReachable(context.Background(), map[string]any{"transport": "http", "url": "http://internal-mcp:9000/"}) {
		t.Fatal("mcpReachable = false, want true")
	}
	if gotHostport != "internal-mcp:9000" {
		t.Fatalf("dialReachable hostport = %q, want internal-mcp:9000 (explicit port kept)", gotHostport)
	}
}

func TestMCPReachableUnknownOrMissingTransportIsFalse(t *testing.T) {
	base := t.TempDir()
	r, err := New(testConfig("http://unused", base), accounts.New(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	for name, conn := range map[string]map[string]any{
		"no transport":      {},
		"unknown transport": {"transport": "carrier-pigeon"},
		"http no url":       {"transport": "http"},
	} {
		if r.mcpReachable(context.Background(), conn) {
			t.Fatalf("%s: mcpReachable = true, want false", name)
		}
	}
}

// TestLiveReachable exercises the real (non-injected) default - what
// httpapi's on-demand test-connection endpoint (M3 spec 3c) actually calls -
// against a genuine command and a genuine TCP listener, not mocks, matching
// this repo's "gerçek doğrulama" convention for reachability checks.
func TestLiveReachable(t *testing.T) {
	if !LiveReachable(context.Background(), map[string]any{"transport": "stdio", "command": "sh"}) {
		t.Fatal("LiveReachable = false, want true for a real command (sh) that is always on PATH")
	}
	if LiveReachable(context.Background(), map[string]any{"transport": "stdio", "command": "amadeus-definitely-not-a-real-command-xyz"}) {
		t.Fatal("LiveReachable = true, want false for a command that does not exist")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if !LiveReachable(context.Background(), map[string]any{"transport": "http", "url": "http://" + ln.Addr().String()}) {
		t.Fatal("LiveReachable = false, want true for a real, listening TCP port")
	}

	// Port 1 is reserved and nothing listens there in a test sandbox - a
	// real dial should fail fast (connection refused), not hang.
	if LiveReachable(context.Background(), map[string]any{"transport": "http", "url": "http://127.0.0.1:1"}) {
		t.Fatal("LiveReachable = true, want false for a closed port")
	}
}

func mustAddSkill(t *testing.T, table *skills.Table, s skills.Skill) {
	t.Helper()
	if err := table.Add(s); err != nil {
		t.Fatalf("table.Add(%s): %v", s.ID, err)
	}
}

func TestValidateRejectsBadConfig(t *testing.T) {
	base := t.TempDir()
	ok := testConfig("http://c", base)
	for name, mutate := range map[string]func(*Config){
		"no url":   func(c *Config) { c.CenterURL = " " },
		"bad id":   func(c *Config) { c.ID = "Ada Mac" },
		"no name":  func(c *Config) { c.Name = "" },
		"bad kind": func(c *Config) { c.Kind = "cloud" },
	} {
		c := ok
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

// fakeCentre records what the reporter sends and answers with a scripted
// status per path.
type fakeCentre struct {
	mu       sync.Mutex
	calls    []string
	bodies   []map[string]any
	statuses map[string]int
	auth     []string
}

func (f *fakeCentre) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		f.calls = append(f.calls, req.Method+" "+req.URL.Path)
		f.bodies = append(f.bodies, body)
		f.auth = append(f.auth, req.Header.Get("Authorization"))
		if code, ok := f.statuses[req.Method+" "+req.URL.Path]; ok {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"message":"scripted"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"ada-macbook"}`))
	})
}

func TestRegisterAndHeartbeatWire(t *testing.T) {
	base := t.TempDir()
	centre := &fakeCentre{statuses: map[string]int{}}
	srv := httptest.NewServer(centre.handler())
	defer srv.Close()
	r, err := New(testConfig(srv.URL+"/", base), testPool(t, base), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	noProbes(r)
	if err := r.Register(context.Background()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := r.Heartbeat(context.Background()); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if len(centre.calls) != 2 || centre.calls[0] != "PUT /environments/ada-macbook" || centre.calls[1] != "POST /environments/ada-macbook/heartbeat" {
		t.Fatalf("calls = %v", centre.calls)
	}
	if centre.auth[0] != "Bearer tok" {
		t.Fatalf("auth = %q", centre.auth[0])
	}
	reg := centre.bodies[0]
	if reg["name"] != "Ada MacBook" || reg["kind"] != "pc" || reg["gateway_version"] != "test" {
		t.Fatalf("register body = %v", reg)
	}
	caps, _ := reg["capabilities"].(map[string]any)
	if accs, _ := caps["accounts"].([]any); len(accs) != 4 {
		t.Fatalf("register capabilities.accounts = %v", caps["accounts"])
	}
	if hb, _ := centre.bodies[1]["capabilities"].(map[string]any); hb == nil {
		t.Fatalf("heartbeat body = %v", centre.bodies[1])
	}
}

func TestCentreErrorsSurfaceStatusAndBody(t *testing.T) {
	base := t.TempDir()
	centre := &fakeCentre{statuses: map[string]int{"PUT /environments/ada-macbook": http.StatusForbidden}}
	srv := httptest.NewServer(centre.handler())
	defer srv.Close()
	r, _ := New(testConfig(srv.URL, base), testPool(t, base), nil, nil)
	noProbes(r)
	err := r.Register(context.Background())
	var status *StatusError
	if err == nil || !errorsAs(err, &status) || status.Code != http.StatusForbidden || status.Body == "" {
		t.Fatalf("err = %v, want StatusError 403 with body", err)
	}
}

func errorsAs(err error, target **StatusError) bool {
	s, ok := err.(*StatusError)
	if ok {
		*target = s
	}
	return ok
}

func TestAntigravityLoginIsAskedAndRemembered(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "antigravity-1", Brand: "antigravity", Command: "agy", Active: true}); err != nil {
		t.Fatal(err)
	}
	r, _ := New(testConfig("http://unused", t.TempDir()), pool, nil, nil)
	noProbes(r)
	now, asked := time.Unix(1000, 0), 0
	signedIn, known := true, true
	r.now = func() time.Time { return now }
	r.cliSignedIn = func(context.Context, string) (bool, bool) { asked++; return signedIn, known }
	check := func(want bool, wantAsked int) {
		t.Helper()
		if got := r.Capabilities().Accounts[0].LoggedIn; got != want || asked != wantAsked {
			t.Fatalf("logged in = %v after %d questions, want %v after %d", got, asked, want, wantAsked)
		}
	}
	check(true, 1)
	signedIn = false
	check(true, 1) // remembered
	now = now.Add(signInMaxAge)
	known = false
	check(true, 2) // no answer keeps the last one
	now = now.Add(signInMaxAge)
	known = true
	check(false, 3)
}
