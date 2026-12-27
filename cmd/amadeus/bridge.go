package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/cliexec"
	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
	"amadeus/internal/router"
)

// bridgeSession drives an agent whose CLI owns the loop, with Amadeus's tools
// attached over MCP.
//
// The gateway is NOT involved. The MCP server runs inside this process, which
// is the whole reason the terminal can ask for permission at all: the gate and
// the person answering it are in the same place. Routing through a gateway
// would put the question somewhere this terminal cannot answer, and `claude -p`
// cannot ask on its own (its trust dialog is skipped in non-interactive mode).
//
// Amadeus#20 AC 2: the same task on the bridge engine has to produce the same
// prompts and the same tool set as on the native one.
type bridgeSession struct {
	opts    *chatOptions
	account accounts.Account
	agentID string
	// agent is agentID resolved against deps.Agents, nil if agentID is empty
	// or unresolvable - passed to RunStream so the bridge's CLI turn gets the
	// same identity injection as a gateway-routed one (2026-09-11 fix).
	agent    *agents.Agent
	workDir  string
	args     []string
	gate     *approval.Gate
	exec     *cliexec.Executor
	out      io.Writer
	style    *style
	renderer *renderer

	// checkpoint is the bridge's checkpoint recorder (H2.5b), nil when off.
	checkpoint *checkpoint.Recorder

	// forgetFiles drops a session's read record (engine.Deps.
	// ForgetSessionFiles), called on the CLI's compact event.
	forgetFiles func(sessionID string)

	// cliSessionID is what the CLI calls this conversation. Carried between
	// turns so the bridge REPL is multi-turn through the CLI's own --resume,
	// rather than a series of unrelated one-shots.
	cliSessionID string
}

// newBridgeSession starts the in-process MCP server and prepares the CLI
// invocation. The returned close function shuts the server down.
func newBridgeSession(
	deps *engine.Deps, opts *chatOptions, agentID string, account accounts.Account,
	out io.Writer, st *style,
) (*bridgeSession, func(), error) {
	if brand := strings.ToLower(account.Brand); brand != "claude" {
		// The flag set that disables a CLI's own tools is brand-specific and
		// was measured for claude (mcpserver.ClaudeArgs). Guessing it for
		// another brand would hand the model two parallel tool sets, one of
		// which skips Amadeus's gate entirely.
		return nil, nil, fmt.Errorf(
			"köprü motoru şu an sadece claude markası için var (hesap %s markası %q)", account.ID, account.Brand)
	}

	var resolvedAgent *agents.Agent
	if deps.Agents != nil && agentID != "" {
		if a, ok := deps.Agents.Resolve(agentID); ok {
			resolvedAgent = &a
		}
	}
	req := engine.Request{
		SessionID:   opts.sessionID,
		AgentID:     agentID,
		WorkDir:     opts.workDir,
		PreApproved: opts.preApproved,
	}
	// Claude only (checked above): the person at this terminal answers the
	// model's questions (H2.9b).
	if q, ok := deps.Asker.(tools.Questioner); ok {
		req.Questioner = q
	}
	if resolvedAgent != nil {
		// OA-03 Faz C: the terminal bridge enforces the same declared
		// FilesystemAccess as every gateway-routed bridge session.
		req.FilesystemAccess = resolvedAgent.FilesystemAccess
	}
	bridge, err := deps.BuildBridge(req)
	if err != nil {
		return nil, nil, err
	}

	// The CLI learns which skills the bridge's Skill tool loads from its
	// identity text (H8.2-1b).
	if catalog := deps.BridgeSkillCatalog(req); catalog != "" && resolvedAgent != nil {
		profile := agents.UserProfile{}
		if resolvedAgent.UserProfile != nil {
			profile = *resolvedAgent.UserProfile
		}
		profile.SkillCatalog = catalog
		resolvedAgent.UserProfile = &profile
	}

	server, err := mcpserver.New(bridge.Registry,
		mcpserver.WithGate(bridge.Gate),
		mcpserver.WithSessionID(opts.sessionID))
	if err != nil {
		return nil, nil, err
	}

	// Loopback only, on a kernel-assigned port. Any local process could reach
	// it, which is acceptable because the approval gate - not the port - is
	// what stands between a caller and the filesystem: an unexpected caller
	// produces an unexpected prompt on this terminal.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, fmt.Errorf("köprü sunucusu açılamadı: %w", err)
	}
	token, err := bridgeauth.NewToken()
	if err != nil {
		_ = listener.Close()
		return nil, nil, err
	}
	httpSrv := &http.Server{Handler: bridgeauth.Wrap(server.HTTPHandler(), token, listener.Addr().(*net.TCPAddr).Port)}
	go httpSrv.Serve(listener)

	// The token rides in the 0600 config file's headers, never on argv.
	cfg, err := mcpserver.HTTPConfig("http://"+listener.Addr().String(), map[string]string{"Authorization": "Bearer " + token})
	if err != nil {
		httpSrv.Close()
		return nil, nil, err
	}
	// The file holds the token: it goes into gwtemp's private 0700 directory,
	// the one the Bash sandbox closes, not the shared temp directory.
	cfgDir, err := gwtemp.Dir()
	if err != nil {
		httpSrv.Close()
		return nil, nil, fmt.Errorf("mcp-config dizini açılamadı: %w", err)
	}
	cfgPath := filepath.Join(cfgDir, fmt.Sprintf("amadeus-mcp-%s.json", opts.sessionID))
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		httpSrv.Close()
		return nil, nil, fmt.Errorf("mcp-config yazılamadı: %w", err)
	}

	s := &bridgeSession{
		opts:     opts,
		account:  account,
		agentID:  agentID,
		agent:    resolvedAgent,
		workDir:  bridge.WorkDir,
		args:     mcpserver.ClaudeArgs(cfgPath, bridge.Registry.Names()),
		gate:     bridge.Gate,
		exec:     cliexec.New(opts.configBaseDir),
		out:      out,
		style:    st,
		renderer: newRenderer(out, st),

		checkpoint: bridge.Checkpoint,
	}
	return s, func() {
		httpSrv.Close()
		os.Remove(cfgPath)
		gwtemp.Cleanup()
	}, nil
}

// turn runs one prompt through the CLI.
func (s *bridgeSession) turn(ctx context.Context, prompt string) error {
	// The gate outlives the turn here: an environment file read approved in
	// the last turn asks again (K4).
	s.gate.ForgetTurnReads()
	res, err := s.exec.RunStream(ctx, s.account, prompt, s.args, s.workDir, s.cliSessionID, s.agent,
		func(ev router.StreamEvent) {
			// The CLI's own session id arrives on the done event; keeping it is
			// what makes the next turn a continuation rather than a new
			// conversation.
			if ev.Type == "done" && ev.CLISessionID != "" {
				s.cliSessionID = ev.CLISessionID
			}
			s.renderer.Event(ev)
		})
	s.renderer.Line()

	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprintln(s.out, s.style.err(err.Error()))
		return nil
	}
	if res.ExitCode != 0 && strings.TrimSpace(res.Stderr) != "" {
		fmt.Fprintln(s.out, s.style.err(strings.TrimSpace(res.Stderr)))
	}
	fmt.Fprintln(s.out, s.style.dim(describeBridgeResult(res)))
	return nil
}

func describeBridgeResult(res router.Result) string {
	var b strings.Builder
	b.WriteString("· köprü")
	if res.InputTokens > 0 || res.OutputTokens > 0 {
		fmt.Fprintf(&b, ", %d/%d token", res.InputTokens, res.OutputTokens)
	}
	if res.CostUSD != nil {
		fmt.Fprintf(&b, ", $%.4f", *res.CostUSD)
	}
	return b.String()
}

// reset starts a new CLI conversation. The gate is untouched: /temizle means
// "start over", not "ask me everything again".
func (s *bridgeSession) reset() { s.cliSessionID = "" }

func (s *bridgeSession) grants() []string { return s.gate.SessionGrants() }

func (s *bridgeSession) state() string {
	if s.cliSessionID == "" {
		return "cli     (henüz oturum açılmadı)"
	}
	return "cli     " + s.cliSessionID
}
