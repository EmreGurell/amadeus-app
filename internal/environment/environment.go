// Package environment makes this gateway a registered "çalışma ortamı" of the
// centre (dashboard-backend, Amadeus#27 6a-1): it registers once at start,
// heartbeats on an interval, and reports what this machine can actually run
// - which accounts have a real login HERE, which are local-only - so the
// centre never shows a tool as available on an environment that lacks it.
//
// Registration is best-effort at RUNTIME: a centre that is down or refusing
// us is logged, never fatal - the gateway still serves its own API. A
// misconfigured -environment-* flag, on the other hand, is a startup error
// like any other flag (main.go log.Fatalf): silently running unregistered
// because of a typo would hide exactly the state the operator is trying to
// set up. Whether an unregistered environment may run turns is the
// centre's decision (6a-5), not enforced here.
package environment

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agyacp"
	"amadeus/internal/envfilter"
	"amadeus/internal/skills"
)

// HeartbeatInterval mirrors the centre's HEARTBEAT_INTERVAL_MS; the centre
// reports an environment offline after three missed beats.
const HeartbeatInterval = 30 * time.Second

// Kind is what the environment is, as the centre models it.
type Kind string

const (
	KindVPS Kind = "vps"
	KindPC  Kind = "pc"
)

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Config is everything the reporter needs. Token is a paired device token or
// the legacy shared token - whichever the centre's guard accepts.
type Config struct {
	CenterURL      string
	Token          string
	ID             string
	Name           string
	Kind           Kind
	GatewayVersion string
	// AccountsConfigBaseDir is the router's -accounts-config-base-dir; login
	// state is read from the same directories the CLIs use.
	AccountsConfigBaseDir string
}

// Validate rejects a config the centre would reject anyway, before the
// first request is made.
func (c Config) Validate() error {
	if strings.TrimSpace(c.CenterURL) == "" {
		return errors.New("environment: centre URL is required")
	}
	if !idPattern.MatchString(c.ID) {
		return fmt.Errorf("environment: id %q must be 1-64 chars of [a-z0-9-] starting with [a-z0-9]", c.ID)
	}
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("environment: name is required")
	}
	if c.Kind != KindVPS && c.Kind != KindPC {
		return fmt.Errorf("environment: kind %q must be vps or pc", c.Kind)
	}
	return nil
}

// AccountCapability is one account as seen from this machine. LoggedIn is
// what the centre needs to know before routing a turn for that account
// here; Email is the same identity the dashboard's Accounts page derives
// (backend accounts.service.ts), read from the CLI's own files.
type AccountCapability struct {
	ID       string `json:"id"`
	Brand    string `json:"brand"`
	Active   bool   `json:"active"`
	Local    bool   `json:"local"`
	LoggedIn bool   `json:"logged_in"`
	Email    string `json:"email,omitempty"`
}

// MCPServerCapability is one type=mcp skill assigned to this environment -
// spec's "bulunmayan araçlar sunucuda varmış gibi gösterilmez" needs to know
// not just WHICH servers are configured but whether this specific machine
// can actually reach them.
type MCPServerCapability struct {
	SkillID   string `json:"skill_id"`
	Connected bool   `json:"connected"`
}

// Capabilities is the JSON object the centre stores verbatim.
type Capabilities struct {
	Accounts []AccountCapability `json:"accounts"`
	Hostname string              `json:"hostname,omitempty"`
	OS       string              `json:"os"`
	Arch     string              `json:"arch"`
	// OllamaAvailable and MCPServers are Amadeus#27 6c-3: local tool
	// reachability, distinct from Accounts (which is login state, not
	// runtime reachability - a local ollama account is always "logged in"
	// per Capabilities' doc comment, even with the daemon down).
	OllamaAvailable bool                  `json:"ollama_available"`
	MCPServers      []MCPServerCapability `json:"mcp_servers"`
}

// ollamaProbeTimeout / mcpProbeTimeout bound each reachability check so a
// hung daemon or an unreachable host never delays a heartbeat by more than
// a fraction of HeartbeatInterval.
const (
	ollamaProbeTimeout = 2 * time.Second
	mcpProbeTimeout    = 2 * time.Second
)

// ollamaBaseURL is where a local Ollama listens - the same fixed constant
// internal/harness/provider/ollama.DefaultBaseURL uses and the renderer's
// own AccountsPage.tsx probes (localhost:11434/api/tags), kept as a local
// literal rather than an import to avoid a new dependency on internal/
// harness from this leaf package.
const ollamaBaseURL = "http://localhost:11434"

// Reporter registers and heartbeats. Construct with New; run Run in a
// goroutine.
type Reporter struct {
	cfg    Config
	pool   *accounts.Table
	skills *skills.Table
	client *http.Client
	logf   func(string, ...any)
	now    func() time.Time
	// osHostname/goos/goarch/ollamaAvailable/lookPath/dialReachable are
	// injectable for tests - none of them may make a real network call or
	// touch a real PATH in a unit test.
	hostname        func() (string, error)
	goos            string
	goarch          string
	ollamaAvailable func(ctx context.Context) bool
	lookPath        func(file string) (string, error)
	dialReachable   func(ctx context.Context, hostport string) bool
	cliSignedIn     func(ctx context.Context, command string) (signedIn, known bool)

	signInMu sync.Mutex
	signIns  map[string]signIn // by command
}

// signIn is one program's last known sign-in state.
type signIn struct {
	ok bool
	at time.Time
}

// signInMaxAge bounds how long the answer of a CLI that has to be asked is
// reused: the report is rebuilt on every heartbeat.
const signInMaxAge = 5 * time.Minute

// antigravitySignedIn asks agy itself: its login is in the system keychain,
// for the whole machine. An answer that did not come keeps the last one.
func (r *Reporter) antigravitySignedIn(ctx context.Context, command string) bool {
	r.signInMu.Lock()
	defer r.signInMu.Unlock()
	last, seen := r.signIns[command]
	if seen && r.now().Sub(last.at) < signInMaxAge {
		return last.ok
	}
	if ok, known := r.cliSignedIn(ctx, command); known {
		last.ok = ok
	}
	last.at = r.now()
	if r.signIns == nil {
		r.signIns = map[string]signIn{}
	}
	r.signIns[command] = last
	return last.ok
}

// agySignedIn runs `agy login --status`; what it prints (the account's
// address) is thrown away. known is false when it could not be asked.
func agySignedIn(ctx context.Context, command string) (signedIn, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// The scrubbed environment: a key in the gateway's own is not the account's login.
	cmd := envfilter.CommandContext(ctx, command, "login", "--status")
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && (ctx.Err() != nil || !errors.As(err, &exit)) {
		return false, errors.Is(err, exec.ErrNotFound)
	}
	return err == nil, true
}

// New builds a Reporter. skillsTable may be nil (a gateway running without
// centre sync has no assigned MCP skills to report on). logf receives every
// non-fatal problem.
func New(cfg Config, pool *accounts.Table, skillsTable *skills.Table, logf func(string, ...any)) (*Reporter, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if pool == nil {
		return nil, errors.New("environment: accounts table is required")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	client := &http.Client{Timeout: 15 * time.Second}
	return &Reporter{
		cfg:             cfg,
		pool:            pool,
		skills:          skillsTable,
		client:          client,
		logf:            logf,
		now:             time.Now,
		hostname:        os.Hostname,
		goos:            runtimeGOOS,
		goarch:          runtimeGOARCH,
		ollamaAvailable: probeOllama,
		lookPath:        exec.LookPath,
		cliSignedIn:     agySignedIn,
		dialReachable:   dialReachable,
	}, nil
}

// probeOllama is the real (network-touching) default for
// Reporter.ollamaAvailable - a short GET against the same endpoint the
// renderer already probes (AccountsPage.tsx useOllamaModels), so "available"
// means the exact thing the Accounts page already means by it.
func probeOllama(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, ollamaProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ollamaBaseURL+"/api/tags", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// dialReachable is the real (network-touching) default for
// Reporter.dialReachable - a bare TCP dial, never an actual MCP
// handshake: this reports "this host:port accepts a connection", not
// "this MCP server's protocol works". Deliberately shallow: a real
// mcpclient.Dial on every 30s heartbeat would send live traffic to
// whatever paid/rate-limited external service backs an http-transport
// skill (e.g. GitHub MCP), forever, whether or not anyone is using it -
// see docs/specs/HANDOFF.md's 6c-3 note for the full tradeoff.
func dialReachable(ctx context.Context, hostport string) bool {
	ctx, cancel := context.WithTimeout(ctx, mcpProbeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", hostport)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Capabilities computes the current report from the account pool, the
// CLIs' own login files, and (6c-3) a reachability probe of local
// tools/assigned MCP skills. Cheap enough to recompute on every heartbeat
// (each probe is timeout-bounded, run concurrently), so a login or a
// daemon coming up while the gateway runs is visible within one interval.
func (r *Reporter) Capabilities() Capabilities {
	ctx := context.Background()
	caps := Capabilities{OS: r.goos, Arch: r.goarch}
	if h, err := r.hostname(); err == nil {
		caps.Hostname = h
	}
	for _, a := range r.pool.List() {
		ac := AccountCapability{ID: a.ID, Brand: a.Brand, Active: a.Active, Local: a.Local}
		if a.Local {
			// A local model has no login; it is "logged in" wherever its
			// runtime exists, which is exactly what Local means.
			ac.LoggedIn = true
		} else if a.Brand == agyacp.Brand {
			ac.LoggedIn = r.antigravitySignedIn(ctx, a.Command)
		} else {
			ac.LoggedIn, ac.Email = loginState(r.cfg.AccountsConfigBaseDir, a)
		}
		caps.Accounts = append(caps.Accounts, ac)
	}
	if caps.Accounts == nil {
		caps.Accounts = []AccountCapability{}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		caps.OllamaAvailable = r.ollamaAvailable(ctx)
	}()

	mcpSkills := r.assignedMCPSkills()
	caps.MCPServers = make([]MCPServerCapability, len(mcpSkills))
	for i, sk := range mcpSkills {
		i, sk := i, sk
		wg.Add(1)
		go func() {
			defer wg.Done()
			caps.MCPServers[i] = MCPServerCapability{SkillID: sk.ID, Connected: r.mcpReachable(ctx, sk.Connection)}
		}()
	}
	wg.Wait()

	return caps
}

// assignedMCPSkills is every type=mcp skill this gateway currently knows
// about (internal/centersync keeps r.skills current - see
// centersync.go:89's CHANGE_COLLECTIONS entry for "skills"). A nil table
// (no centre sync configured) reports none, not an error.
func (r *Reporter) assignedMCPSkills() []skills.Skill {
	if r.skills == nil {
		return nil
	}
	var out []skills.Skill
	for _, sk := range r.skills.List() {
		if sk.Type == "mcp" {
			out = append(out, sk)
		}
	}
	return out
}

// mcpReachable checks ONE skill's connection against this Reporter's
// (possibly test-injected) lookPath/dialReachable - a thin wrapper around
// Reachable, kept so the heartbeat path's existing tests stay untouched.
func (r *Reporter) mcpReachable(ctx context.Context, connection map[string]any) bool {
	return Reachable(ctx, connection, r.lookPath, r.dialReachable)
}

// Reachable checks ONE skill's connection - see dialReachable's doc comment
// for why this is a shallow reachability probe (PATH lookup / bare TCP
// dial) rather than a real internal/mcpclient.Dial handshake. Exported (and
// parameterised on lookPath/dialReachable rather than a *Reporter) so a
// caller with no Reporter - httpapi's on-demand "test this connection"
// endpoint (M3 spec 3c), which has no accounts pool/skills table to build
// one - can run the exact same check LiveReachable uses for the periodic
// heartbeat, not a second, potentially-diverging implementation.
func Reachable(ctx context.Context, connection map[string]any, lookPath func(string) (string, error), dialReachable func(context.Context, string) bool) bool {
	switch fmt.Sprint(connection["transport"]) {
	case "stdio":
		command, _ := connection["command"].(string)
		if command == "" {
			return false
		}
		_, err := lookPath(command)
		return err == nil
	case "http":
		rawURL, _ := connection["url"].(string)
		if rawURL == "" {
			return false
		}
		u, err := url.Parse(rawURL)
		if err != nil || u.Hostname() == "" {
			return false
		}
		port := u.Port()
		if port == "" {
			if u.Scheme == "https" {
				port = "443"
			} else {
				port = "80"
			}
		}
		return dialReachable(ctx, net.JoinHostPort(u.Hostname(), port))
	default:
		return false
	}
}

// LiveReachable is Reachable with the real (network/filesystem-touching)
// lookPath/dialReachable - what httpapi's on-demand test-connection
// endpoint actually calls; the injectable Reachable above exists so a test
// can stay hermetic the way Reporter's own tests already do.
func LiveReachable(ctx context.Context, connection map[string]any) bool {
	return Reachable(ctx, connection, exec.LookPath, dialReachable)
}

// loginState reads the CLI's own credential marker in the account's config
// dir - the same files the dashboard's Accounts page reads for the email
// (backend accounts.service.ts, verified live 2026-09-01):
//
//   - claude: .claude.json root oauthAccount.emailAddress
//
//   - codex: auth.json tokens.id_token JWT "email" claim
//
// An unresolvable config dir, a missing file or a file without the marker
// all read as "not logged in here". Nothing is written.
func loginState(baseDir string, a accounts.Account) (bool, string) {
	dir, err := accounts.ResolveConfigDir(baseDir, a)
	if err != nil {
		return false, ""
	}
	switch a.Brand {
	case "claude":
		raw, err := os.ReadFile(filepath.Join(dir.Path, ".claude.json"))
		if err != nil {
			return false, ""
		}
		var doc struct {
			OAuthAccount *struct {
				EmailAddress string `json:"emailAddress"`
			} `json:"oauthAccount"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.OAuthAccount == nil {
			return false, ""
		}
		return true, doc.OAuthAccount.EmailAddress
	case "codex":
		raw, err := os.ReadFile(filepath.Join(dir.Path, "auth.json"))
		if err != nil {
			return false, ""
		}
		var doc struct {
			Tokens *struct {
				IDToken string `json:"id_token"`
			} `json:"tokens"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.Tokens == nil || doc.Tokens.IDToken == "" {
			return false, ""
		}
		return true, jwtEmail(doc.Tokens.IDToken)
	default:
		return false, ""
	}
}

// jwtEmail returns the "email" claim of an unverified JWT, or "". The token
// is codex's own file on this machine; nothing is trusted from it beyond a
// display value.
func jwtEmail(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Email
}

// Register performs one PUT /environments/{id}. Returns the centre's error
// verbatim on a non-2xx so the log says WHY (403 "another device", 401).
func (r *Reporter) Register(ctx context.Context) error {
	body := map[string]any{
		"name":            r.cfg.Name,
		"kind":            string(r.cfg.Kind),
		"gateway_version": r.cfg.GatewayVersion,
		"capabilities":    r.Capabilities(),
	}
	return r.call(ctx, http.MethodPut, "/environments/"+r.cfg.ID, body)
}

// Heartbeat performs one POST /environments/{id}/heartbeat with fresh
// capabilities.
func (r *Reporter) Heartbeat(ctx context.Context) error {
	body := map[string]any{"capabilities": r.Capabilities()}
	return r.call(ctx, http.MethodPost, "/environments/"+r.cfg.ID+"/heartbeat", body)
}

// Run registers, then heartbeats every HeartbeatInterval until ctx ends. A
// failed heartbeat is logged and retried next tick; a 404 (the centre lost
// or removed the record) re-registers on the next tick rather than beating
// into the void.
func (r *Reporter) Run(ctx context.Context) {
	registered := false
	if err := r.Register(ctx); err != nil {
		r.logf("environment: merkeze kayıt başarısız (%s): %v", r.cfg.CenterURL, err)
	} else {
		registered = true
		r.logf("environment: %s merkeze kayıtlı (%s, %s)", r.cfg.ID, r.cfg.Kind, r.cfg.CenterURL)
	}
	ticker := time.NewTicker(HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !registered {
			if err := r.Register(ctx); err != nil {
				r.logf("environment: merkeze kayıt başarısız: %v", err)
				continue
			}
			registered = true
			r.logf("environment: %s merkeze kayıtlı", r.cfg.ID)
			continue
		}
		if err := r.Heartbeat(ctx); err != nil {
			r.logf("environment: heartbeat başarısız: %v", err)
			var status *StatusError
			if errors.As(err, &status) && status.Code == http.StatusNotFound {
				registered = false
			}
		}
	}
}

// StatusError is a non-2xx reply from the centre.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("centre replied %d: %s", e.Code, e.Body)
}

func (r *Reporter) call(ctx context.Context, method, path string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("environment: encode %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(r.cfg.CenterURL, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("environment: build %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if r.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("environment: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(snippet))}
	}
	return nil
}
