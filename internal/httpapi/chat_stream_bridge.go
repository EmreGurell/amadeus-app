package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"amadeus/internal/agyacp"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/mcpserver"
	"amadeus/internal/router"
)

func WithChatStreamSessions(s *ChatStreamSessions) HandlerOption {
	return func(c *handlerConfig) { c.chatSessions = s }
}

// normalizeChatCLIArgs accepts understood options and server-configured skill
// sources. The chat body must never populate router.StreamRequest.Args.
// Unknown flags fail closed so CLI upgrades cannot introduce another tool host.
func normalizeChatCLIArgs(args []string) ([]string, error) {
	// The router stamps its own claude isolation flags on every agent turn
	// (router.isolationArgs, 3a). They are not a body-supplied option and
	// prepareChatBridge re-applies a stricter version of both anyway, so
	// drop exactly that sequence here instead of widening the allowlist -
	// a caller-written --setting-sources still fails closed below.
	args = router.StripClaudeIsolationArgs(args)
	var out []string
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		switch flag {
		case "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions":
			if inline {
				return nil, fmt.Errorf("chat: invalid flag %s", flag)
			}
			continue
		case "--allowedTools", "--allowed-tools":
			if inline {
				continue
			}
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		case "--plugin-dir", "--mcp-config":
			if !inline {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("chat: missing value for %s", flag)
				}
				i++
				value = args[i]
			}
			out = append(out, flag, value)
		case "--settings":
			if !inline {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("chat: missing value for %s", flag)
				}
				i++
				value = args[i]
			}
			var settings map[string]json.RawMessage
			if err := json.Unmarshal([]byte(value), &settings); err != nil || len(settings) != 1 ||
				strings.TrimSpace(string(settings["fastMode"])) != "true" {
				return nil, fmt.Errorf("chat: only the Claude fastMode setting is allowed in approval chat")
			}
			// Fold the user-selectable fast toggle into the single Amadeus-owned settings document below.
			continue
		case "--permission-mode", "--model", "--effort", "--max-turns", "--max-budget-usd", "--append-system-prompt", "--system-prompt":
			if !inline {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("chat: missing value for %s", flag)
				}
				i++
				value = args[i]
			}
			if flag == "--permission-mode" {
				switch value {
				case "acceptEdits", "bypassPermissions", "auto", "manual", "default", "plan":
					continue
				default:
					return nil, fmt.Errorf("chat: permission mode %q cannot be widened to the Amadeus approval policy", value)
				}
			}
			out = append(out, flag, value)
		default:
			return nil, fmt.Errorf("chat: Claude option %q is incompatible with approval chat; external MCP, plugin, settings, deny and capability sources must be mediated first", flag)
		}
	}
	return out, nil
}

// claudeArgsWantPlan reports whether the (agent-configured) options ask for
// Claude's plan mode; the last --permission-mode wins, as it does in the CLI.
func claudeArgsWantPlan(args []string) bool {
	plan := false
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if flag != "--permission-mode" {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				break
			}
			i++
			value = args[i]
		}
		plan = value == "plan"
	}
	return plan
}

// withoutMCPConfig drops the --mcp-config sources skills add: they start
// external servers whose tools are not bound by the read-only registry. The
// Amadeus bridge's own config is appended afterwards.
func withoutMCPConfig(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		flag, _, inline := strings.Cut(args[i], "=")
		if flag != "--mcp-config" {
			out = append(out, args[i])
			continue
		}
		if !inline {
			i++
		}
	}
	return out
}

// prepareChatBridge keeps the durable helper unchanged. Its HTTP requests are
// routed through a turn-bound proxy because the helper's server has an
// independent background context. The asker also checks cancellation after
// Decide, covering a late approval racing the disconnected MCP request.
func prepareChatBridge(ctx context.Context, deps *HarnessDeps, req engine.Request, brand string, fastMode, planMode bool, planDir string, planText *planTextTracker, sink func(router.StreamEvent)) ([]string, *approval.Gate, func(), error) {
	return prepareChatBridgeFor(ctx, deps, req, brand, fastMode, planMode, planDir, planText, sink, false, nil)
}

// prepareChatBridgeFor is prepareChatBridge for a turn of a given origin: a
// turn the gateway sent on its own (gateway: chatStreamRequest.gatewayTurn,
// the usage-limit resume or a goal turn) never records the chat's mode, and
// its gate is set and attached through its kept mode (chat_mode_sync.go).
func prepareChatBridgeFor(ctx context.Context, deps *HarnessDeps, req engine.Request, brand string, fastMode, planMode bool, planDir string, planText *planTextTracker, sink func(router.StreamEvent), gateway bool, resumeMode *gatewayTurnMode) ([]string, *approval.Gate, func(), error) {
	if deps == nil || deps.Engine == nil || deps.Broker == nil {
		return nil, nil, nil, fmt.Errorf("chat: %s approval bridge is not configured", brand)
	}
	if !validChatBrand(brand) {
		return nil, nil, nil, fmt.Errorf("chat: %q marka için approval bridge yok", brand)
	}
	var settings string
	var err error
	if brand == "claude" {
		settings, err = chatBridgeSettings(fastMode)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	turnCtx, cancel := context.WithCancel(ctx)
	deps.Engine.InitializePathSessions()
	local := *deps.Engine
	local.Asker = approval.AskerFunc(func(callCtx context.Context, r approval.Request) (approval.Decision, error) {
		linked, unlink := context.WithCancel(callCtx)
		stop := context.AfterFunc(turnCtx, unlink)
		defer stop()
		defer unlink()
		if err := turnCtx.Err(); err != nil {
			return approval.DecisionDeny, err
		}
		// The CLI's call arrives on its own HTTP request: it is asked for
		// this turn here (approval.WithTurn), the turn's stream attaches
		// under the same id below.
		d, err := deps.Broker.Ask(approval.WithTurn(linked, approval.TurnFrom(turnCtx)), r)
		if turnCtx.Err() != nil {
			return approval.DecisionDeny, turnCtx.Err()
		}
		if linked.Err() != nil {
			return approval.DecisionDeny, linked.Err()
		}
		if err == nil {
			sink(router.StreamEvent{Type: string(sessionlog.ApprovalDecided), ApprovalID: r.ID, Decision: string(d)})
		}
		return d, err
	})
	// Withdrawals close the card of a call the CLI dropped while the turn goes
	// on (H2.9b-0); a chat approval is never kept on disk.
	detachTurn := deps.Broker.AttachTurn(req.SessionID, approval.TurnFrom(turnCtx), func(r approval.Request) { sink(approvalEvent(r)) },
		func(r approval.Request) { sink(approvalWithdrawnEvent(r)) })
	// A goal change while this turn runs - its own goal tools' or the
	// person's - reaches its stream and journal (H7.1d-1; the native turn's
	// deps.goals.attach). Only a turn with the goal tools: the main chat's.
	detachGoals := func() {}
	if req.Goals != nil {
		detachGoals = deps.goals.attach(req.SessionID, sink)
	}
	detach := func() { detachGoals(); detachTurn() }
	// The picker's mode travels with every turn; room sub-agents follow it.
	// A mode that could not be recorded ends the turn - running on would leave
	// the user believing the choice reached the room - unless it was a
	// withdrawal whose stale record could be deleted instead. A turn the
	// gateway sent on its own carries no picker: it never writes the choice.
	if !gateway {
		if err := syncSessionApprovalMode(turnCtx, deps, req.SessionID, req.ApprovalMode); err != nil && !withdrawalTookEffect(err) {
			cancel()
			detach()
			return nil, nil, nil, err
		}
	}
	// Only the Claude main chat may ask the person a question (H2.9b): Codex
	// lets go of a long MCP call by itself and polls it with model requests
	// meanwhile (measured), so its tool list stays as it was.
	if brand == "claude" {
		req.Questioner = chatQuestioner(turnCtx, deps.Broker, req.SessionID, sink)
		// The plugin card (H8.2-4) the same way, on a copy of the host: its
		// card ends with this turn.
		if req.PluginRequest != nil {
			host := *req.PluginRequest
			host.Ask = chatPluginAsker(turnCtx, deps, req.SessionID, req.AgentID, sink)
			req.PluginRequest = &host
		}
	} else {
		req.PluginRequest = nil
	}
	var plan *planBridge
	if planMode {
		plan = &planBridge{lock: &mcpserver.PlanLock{}, approve: chatPlanApprover(turnCtx, deps, req.SessionID, sink), text: planText.textBefore}
		if planDir != "" {
			// Without the directory the plan simply cannot be written; the
			// turn still runs, read-only, as before.
			if files, err := mcpserver.NewPlanFiles(planDir); err == nil {
				plan.files = files
				context.AfterFunc(turnCtx, files.Close)
			} else {
				log.Printf("chat: plan dizini hazırlanamadı: %v", err)
			}
		}
	}
	args, gate, closeBridge, err := startHarnessBridgeWithPlan(turnCtx, &local, req, brand, plan)
	if err != nil {
		cancel()
		detach()
		return nil, nil, nil, err
	}
	var closeProxy func()
	switch brand {
	case "claude", agyacp.Brand:
		closeProxy, err = bindChatBridgeContext(turnCtx, args[1])
	case "codex":
		args, closeProxy, err = bindCodexChatBridgeContext(turnCtx, args)
	}
	if err != nil {
		cancel()
		closeBridge()
		detach()
		return nil, nil, nil, err
	}
	var detachGate func()
	if gateway {
		// The chat's choice is read again under its mode lock and the gate
		// set to the narrower before it is attached; nothing has run yet.
		if detachGate, err = resumeMode.attach(turnCtx, deps, req.SessionID, gate); err != nil {
			cancel()
			closeProxy()
			closeBridge()
			detach()
			return nil, nil, nil, err
		}
	} else {
		detachGate = deps.Broker.AttachChatGate(req.SessionID, gate)
	}
	var once sync.Once
	cleanup := func() { once.Do(func() { detachGate(); cancel(); closeProxy(); closeBridge(); detach() }) }
	stop := context.AfterFunc(turnCtx, cleanup)
	final := args
	if brand == "claude" {
		// Strip the durable helper's built-in tool flags (--tools and the deny
		// list; this argv sets its own --tools below); use its registry-derived
		// MCP names and config, without changing shared ClaudeArgs defaults.
		final = []string{"--mcp-config", args[1], "--strict-mcp-config"}
		for i, a := range args {
			if a == "--allowedTools" {
				final = append(final, args[i:]...)
				break
			}
		}
		// Plan mode keeps Claude's own ExitPlanMode tool (the plan card in the
		// app is built from its call); every other built-in stays off. The
		// CLI offers ExitPlanMode to a headless session only when it has a
		// permission prompt tool, and sends the question about the plan there.
		// Newer versions call it "manual" and still take this name; older ones
		// know only this one.
		mode := "default"
		var promptTool []string
		if planMode {
			mode = "plan"
			promptTool = []string{"--permission-prompt-tool", mcpserver.MCPToolName(mcpserver.PlanApprovalToolName)}
		}
		final = append(final, mcpserver.ClaudeBuiltinToolArgs(planMode)...)
		final = append(final, "--permission-mode", mode)
		final = append(final, promptTool...)
		final = append(final, "--setting-sources", "", "--settings", settings, "--disable-slash-commands", "--no-chrome")
	}
	return final, gate, func() { stop(); cleanup() }, nil
}

// chatPlanApprover asks the chat's client about a plan through the broker, on
// the same terms as a tool approval: it ends with the turn, and a decision that
// races the turn's end is a refusal. It never goes through the Gate, whose
// automatic modes would answer for the human.
func chatPlanApprover(turnCtx context.Context, deps *HarnessDeps, sessionID string, sink func(router.StreamEvent)) mcpserver.PlanApprover {
	broker := deps.Broker
	return func(callCtx context.Context, toolUseID string, input json.RawMessage) (mcpserver.PlanDecision, error) {
		linked, unlink := context.WithCancel(callCtx)
		stop := context.AfterFunc(turnCtx, unlink)
		defer stop()
		defer unlink()
		if err := turnCtx.Err(); err != nil {
			return mcpserver.PlanDecision{}, err
		}
		id := approval.NewID()
		reply, err := broker.AskPlan(approval.WithTurn(linked, approval.TurnFrom(turnCtx)), approval.Request{
			ID: id, SessionID: sessionID, Tool: approval.ToolExitPlanMode,
			Input: input, CallID: toolUseID, Summary: "Planı onayla",
		})
		if turnCtx.Err() != nil {
			return mcpserver.PlanDecision{}, turnCtx.Err()
		}
		if linked.Err() != nil {
			return mcpserver.PlanDecision{}, linked.Err()
		}
		if err != nil {
			return mcpserver.PlanDecision{}, err
		}
		decided := router.StreamEvent{Type: string(sessionlog.ApprovalDecided), ApprovalID: id, Decision: string(reply.Decision)}
		out := mcpserver.PlanDecision{Message: reply.Message}
		if reply.Decision == approval.DecisionOnce {
			out.Approved = true
			out.Mode = reply.Mode
			if out.Mode == "" {
				out.Mode = approval.PlanModeDefault
			}
			decided.Mode = out.Mode
			// An approved plan takes the chat out of plan mode for the turns
			// to come too (H5.1f); a rejection leaves it in. Not stored: the
			// next turn starts locked again, the narrow side.
			if err := clearChatPlanMode(context.WithoutCancel(callCtx), deps, sessionID); err != nil {
				log.Printf("chat: onaylanan planın ardından plan modu kaldırılamadı (%s): %v", sessionID, err)
			}
		}
		sink(decided)
		return out, nil
	}
}

func chatBridgeSettings(fastMode bool) (string, error) {
	settings := map[string]any{
		"disableAllHooks": true,
		"enabledPlugins":  map[string]bool{},
	}
	if fastMode {
		settings["fastMode"] = true
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return "", fmt.Errorf("chat: Claude settings could not be encoded: %w", err)
	}
	return string(encoded), nil
}

func bindChatBridgeContext(ctx context.Context, configPath string) (func(), error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var config struct {
		Servers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err = json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	proxyURL, cleanup, err := bindChatBridgeProxy(ctx, config.Servers[mcpserver.ServerName].URL)
	if err != nil {
		return nil, err
	}
	data, err = mcpserver.HTTPConfig(proxyURL, config.Servers[mcpserver.ServerName].Headers)
	if err == nil {
		err = os.WriteFile(configPath, data, 0600)
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

func bindCodexChatBridgeContext(ctx context.Context, args []string) ([]string, func(), error) {
	prefix := "mcp_servers." + mcpserver.ServerName + ".url="
	updated := append([]string(nil), args...)
	for index := 0; index+1 < len(updated); index++ {
		if updated[index] != "-c" || !strings.HasPrefix(updated[index+1], prefix) {
			continue
		}
		value, err := strconv.Unquote(strings.TrimPrefix(updated[index+1], prefix))
		if err != nil {
			return nil, nil, fmt.Errorf("chat: invalid Codex bridge URL")
		}
		proxyURL, cleanup, err := bindChatBridgeProxy(ctx, value)
		if err != nil {
			return nil, nil, err
		}
		updated, found, err := rewriteCodexChatBridgeURL(updated, proxyURL)
		if err != nil || !found {
			cleanup()
			if err == nil {
				err = fmt.Errorf("chat: Codex bridge URL is missing")
			}
			return nil, nil, err
		}
		return updated, cleanup, nil
	}
	return nil, nil, fmt.Errorf("chat: Codex bridge URL is missing")
}

func rewriteCodexChatBridgeURL(args []string, bridgeURL string) ([]string, bool, error) {
	prefix := "mcp_servers." + mcpserver.ServerName + ".url="
	updated := append([]string(nil), args...)
	for index := 0; index+1 < len(updated); index++ {
		if updated[index] != "-c" || !strings.HasPrefix(updated[index+1], prefix) {
			continue
		}
		if _, err := strconv.Unquote(strings.TrimPrefix(updated[index+1], prefix)); err != nil {
			return nil, true, fmt.Errorf("chat: invalid Codex bridge URL")
		}
		updated[index+1] = prefix + strconv.Quote(bridgeURL)
		return updated, true, nil
	}
	return updated, false, nil
}

func bindChatBridgeProxy(ctx context.Context, bridgeURL string) (string, func(), error) {
	target, err := url.Parse(bridgeURL)
	if err != nil || target.Host == "" || target.Scheme != "http" {
		return "", nil, fmt.Errorf("chat: invalid bridge URL")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// The bridge only answers to its own host name (DNS rebinding guard); the
	// proxy's own port is not it. Authorization passes through untouched, so
	// this port is no way around the bridge's token.
	director := proxy.Director
	proxy.Director = func(r *http.Request) { director(r); r.Host = target.Host }
	transport := &http.Transport{}
	proxy.Transport = transport
	var mu sync.Mutex
	var active sync.WaitGroup
	closed := false
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if closed || ctx.Err() != nil {
			mu.Unlock()
			http.Error(w, "chat turn ended", http.StatusGone)
			return
		}
		active.Add(1)
		mu.Unlock()
		defer active.Done()
		// The bridge can answer before the transport has seen the end of the
		// call's body. Without this the server closes that body when the answer
		// starts, the transport takes it for a failed send, drops its connection
		// and the answer is cut off.
		_ = http.NewResponseController(w).EnableFullDuplex()
		linked, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		defer cancel()
		proxy.ServeHTTP(w, r.WithContext(linked))
	})}
	go func() { _ = server.Serve(listener) }()
	forget := func() {}
	if token, ok := bridgeauth.Lookup(target.Host); ok {
		forget = bridgeauth.Register(listener.Addr().String(), token)
	}
	cleanup := func() {
		forget()
		mu.Lock()
		closed = true
		mu.Unlock()
		_ = server.Close()
		active.Wait()
		transport.CloseIdleConnections()
	}
	return "http://" + listener.Addr().String(), cleanup, nil
}
