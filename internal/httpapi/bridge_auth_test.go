package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/bridgeauth"
	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/engine"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

func bridgePost(t *testing.T, url, auth string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func startAuthBridge(t *testing.T, brand string) ([]string, func()) {
	t.Helper()
	deps := &engine.Deps{Agents: testAgentsTable(t), Skills: skills.New()}
	args, _, cleanup, err := startHarnessBridge(context.Background(), deps, engine.Request{SessionID: "auth-" + brand, AgentID: "hera", WorkDir: t.TempDir()}, brand)
	if err != nil {
		t.Fatal(err)
	}
	return args, cleanup
}

func TestClaudeBridgeDemandsTheTokenFromItsPrivateConfig(t *testing.T) {
	args, cleanup := startAuthBridge(t, "claude")
	defer cleanup()
	other, cleanupOther := startAuthBridge(t, "claude")
	defer cleanupOther()

	read := func(a []string) (url, auth, path string) {
		path = a[1]
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Servers map[string]struct {
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		s := cfg.Servers["amadeus"]
		return s.URL, s.Headers["Authorization"], path
	}
	url, auth, path := read(args)
	_, otherAuth, _ := read(other)
	token := strings.TrimPrefix(auth, "Bearer ")
	if len(token) < 43 {
		t.Fatalf("token too short: %d", len(token))
	}
	if strings.Contains(strings.Join(args, "\x00"), token) {
		t.Fatal("token on argv")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", info.Mode().Perm())
	}
	dir, _ := gwtemp.Dir()
	if filepath.Dir(path) != dir {
		t.Fatalf("config in %s, want %s", filepath.Dir(path), dir)
	}
	if got := bridgePost(t, url, ""); got != 401 {
		t.Errorf("no token: %d", got)
	}
	if got := bridgePost(t, url, "Bearer wrong"); got != 401 {
		t.Errorf("wrong token: %d", got)
	}
	if got := bridgePost(t, url, otherAuth); got != 401 {
		t.Errorf("another session's token: %d", got)
	}
	if got := bridgePost(t, url, auth); got != 200 {
		t.Errorf("right token: %d", got)
	}
}

func TestCodexBridgeTokenReachesCodexOnlyThroughTheHeadersHelper(t *testing.T) {
	args, cleanup := startAuthBridge(t, "codex")
	if env := bridgeauth.AppendEnv(nil, args); len(env) != 0 {
		t.Fatalf("the Codex process environment must carry no token: %v", env)
	}
	if os.Getenv(bridgeauth.EnvName) != "" {
		t.Fatal("token in the gateway's own environment")
	}
	var url, helper string
	for i, a := range args {
		if a != "-c" {
			continue
		}
		if strings.HasPrefix(args[i+1], "mcp_servers.amadeus.url=") {
			url = strings.Trim(strings.TrimPrefix(args[i+1], "mcp_servers.amadeus.url="), `"`)
		}
		if v, ok := strings.CutPrefix(args[i+1], "mcp_servers.amadeus."+bridgeauth.HelperKey+"="); ok {
			helper = strings.Trim(v, `"`)
		}
		if strings.Contains(args[i+1], bridgeauth.CodexConfigKey) {
			t.Fatalf("argv still names the environment route: %q", args[i+1])
		}
	}
	fields := strings.Fields(helper)
	if url == "" || len(fields) != 3 || fields[1] != bridgeauth.HeadersCommand {
		t.Fatalf("argv misses the url or the headers helper: %q", args)
	}
	var out bytes.Buffer
	if err := bridgeauth.RunHeaders(fields[2:], &out); err != nil {
		t.Fatal(err)
	}
	var headers map[string]string
	if err := json.Unmarshal(out.Bytes(), &headers); err != nil {
		t.Fatal(err)
	}
	auth := headers["Authorization"]
	if strings.Contains(strings.Join(args, "\x00"), strings.TrimPrefix(auth, "Bearer ")) {
		t.Fatal("token on argv")
	}
	if got := bridgePost(t, url, ""); got != 401 {
		t.Errorf("no token: %d", got)
	}
	if got := bridgePost(t, url, auth); got != 200 {
		t.Errorf("right token: %d", got)
	}
	cleanup()
	if _, err := os.Stat(fields[2]); !os.IsNotExist(err) {
		t.Fatalf("token file outlived the turn: %v", err)
	}
}

// The desktop chat reaches the bridge through a per-turn proxy; the proxy must
// keep the config's header and speak to the bridge under the bridge's own host.
func TestChatBridgeProxyKeepsTheAuthorizationHeader(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	args, _, closeBridge, err := prepareChatBridge(context.Background(), f.deps, engine.Request{SessionID: "chat-auth", WorkDir: f.workDir},
		"claude", false, false, "", newPlanTextTracker(), func(router.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	defer closeBridge()
	data, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Servers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg.Servers["amadeus"]
	if got := bridgePost(t, s.URL, ""); got != 401 {
		t.Errorf("no token through the proxy: %d", got)
	}
	if got := bridgePost(t, s.URL, s.Headers["Authorization"]); got != 200 {
		t.Errorf("right token through the proxy: %d", got)
	}
	if strings.Contains(strings.Join(args, "\x00"), strings.TrimPrefix(s.Headers["Authorization"], "Bearer ")) {
		t.Fatal("token on argv")
	}
}

// Claude reads the token from its private config file; nothing may put it in
// the CLI's (or its children's) environment.
func TestClaudeBridgeTokenIsNeverInTheProcessEnvironment(t *testing.T) {
	args, cleanup := startAuthBridge(t, "claude")
	defer cleanup()
	env := bridgeauth.AppendEnv([]string{"A=1", bridgeauth.EnvName + "=forged"}, args)
	if strings.Join(env, "|") != "A=1" {
		t.Fatalf("env = %v", env)
	}
}
