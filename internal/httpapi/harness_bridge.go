package httpapi

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/bridgeauth"
	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpbridge"
	"amadeus/internal/mcpexec"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/mcpserver"
	"amadeus/internal/skills"
)

// canaryListed identifies the legacy Claude-only rollout, and Antigravity's
// agents with an MCP server and Codex's with an address-based one, which are
// always mediated. Explicit
// automation modes opt into mediation separately through mediationRequested.
//
// Deliberately does NOT check MediationAuditPath - prepareMediation needs
// to tell "not canary at all" (silently do nothing) apart from "canary but
// misconfigured" (fail loudly) rather than collapsing both into one
// boolean.
func canaryListed(deps *engine.Deps, agentID, brand string) bool {
	if deps == nil || deps.Agents == nil || deps.Skills == nil {
		return false
	}
	switch strings.ToLower(brand) {
	case "claude":
	case agyacp.Brand:
		// agy is given the bridge alone (cliexec refuses any other server), so
		// an agent's assigned MCP servers have no other way in.
		return assignsMCP(deps, agentID)
	case "codex":
		// An address-based server has no direct way into a Codex turn
		// (skills.codexMCPServerFromSkill renders stdio alone), so an agent with
		// one gets all of its servers through the bridge, with approval cards.
		// Without an audit path no external call can run: such a gateway keeps
		// the direct stdio servers it had.
		return strings.TrimSpace(deps.MediationAuditPath) != "" && !strings.HasPrefix(agentID, "brand:") && assignsHTTPMCP(deps, agentID)
	default:
		return false
	}
	// A search worker's turn never gets here: prepareMediation and the direct
	// server list skip it by the turn's mark (Request.ExploreWorker), not by id.
	if deps.MediationCanaryAgentIDs[agentID] {
		return true
	}
	// "*" graduates the canary to every real agent: an assigned external MCP
	// tool without a mediation path is denied by the Claude CLI ("you haven't
	// granted it yet") and never raises an approval card, which is what happened
	// to the GitHub MCP in a coder chat. brand:* sessions have no assigned tools.
	return deps.MediationCanaryAgentIDs["*"] && !strings.HasPrefix(agentID, "brand:")
}

// assignsMCP reports whether the agent has an MCP server assigned.
func assignsMCP(deps *engine.Deps, agentID string) bool {
	return assignsMCPWhere(deps, agentID, func(skills.Skill) bool { return true })
}

// assignsHTTPMCP reports whether the agent has an address-based one.
func assignsHTTPMCP(deps *engine.Deps, agentID string) bool {
	return assignsMCPWhere(deps, agentID, func(s skills.Skill) bool {
		transport, _ := s.Connection["transport"].(string)
		return transport == "http"
	})
}

func assignsMCPWhere(deps *engine.Deps, agentID string, match func(skills.Skill) bool) bool {
	agent, found := deps.Agents.Resolve(agentID)
	return found && slices.ContainsFunc(agent.SkillIDs, func(id string) bool {
		skill, ok := deps.Skills.Resolve(id)
		return ok && skill.Type == "mcp" && match(skill)
	})
}

// Automation modes must mediate assigned external tools too: direct CLI
// servers would bypass both the mode decision and its approval audit.
func modeMediationRequired(deps *engine.Deps, agentID, brand string) bool {
	if deps == nil || deps.Agents == nil || deps.Skills == nil || strings.HasPrefix(agentID, "brand:") {
		return false
	}
	brand = strings.ToLower(strings.TrimSpace(brand))
	if !accounts.BridgeCLIBrand(brand) {
		return false
	}
	agent, found := deps.Agents.Resolve(agentID)
	return found && agent.EffectiveApprovalMode() != agents.ApprovalModeAsk
}

func mediationRequested(deps *engine.Deps, agentID, brand string) bool {
	return canaryListed(deps, agentID, brand) || modeMediationRequired(deps, agentID, brand)
}

func mediationEligible(deps *engine.Deps, agentID, brand string) bool {
	return mediationRequested(deps, agentID, brand) && strings.TrimSpace(deps.MediationAuditPath) != ""
}

// mediatedSkillIDs reports which of agentID's assigned type=mcp skills
// internal/mcpbridge.Prepare would bind, WITHOUT dialing anything
// (internal/mcpmediation.BuildPlan is pure) - OA-02 phase 8 needs this
// before the real Prepare call, to strip those skills' old direct
// --mcp-config CLI sources (router.Request.SkipMCPSkillIDs) ahead of
// building the CLI's argv at all.
//
// Returns nil (strip nothing) when not mediation-eligible, the agent can't be
// resolved, or the plan itself has issues (a stale/duplicate skill
// reference) - prepareMediation will fail the whole turn closed on that
// same condition moments later, so no CLI ever spawns either way; there is
// no scenario where returning nil here lets an unmediated call through
// that prepareMediation would otherwise have blocked.
func mediatedSkillIDs(deps *engine.Deps, agentID, brand string) map[string]bool {
	if !mediationEligible(deps, agentID, brand) {
		return nil
	}
	agent, ok := deps.Agents.Resolve(agentID)
	if !ok {
		return nil
	}
	plan := mcpmediation.BuildPlan(agent, deps.Skills)
	if len(plan.Issues) != 0 {
		return nil
	}
	ids := make(map[string]bool, len(plan.Bindings))
	for _, b := range plan.Bindings {
		ids[b.SkillID] = true
	}
	return ids
}

// prepareMediation runs internal/mcpbridge.Prepare for req's agent, but
// when a legacy canary or an explicit automation mode requires the shared
// external approval path. Ask mode keeps the legacy canary rollout.
//
// Returns (nil, nil, nil) when mediation should not run for this call -
// not an error.
func prepareMediation(ctx context.Context, deps *engine.Deps, req engine.Request, brand string) (*mcpbridge.Mediation, mcpapproval.AuditRecorder, error) {
	// Plan mode runs on the native read-only registry alone: an external
	// server's tools cannot be told apart into reads and writes here.
	// A search worker has no assigned external tools to mediate (H6.3a): its
	// registry is Read, Grep, Glob, CodeGraph and ReturnResult. The turn's mark says
	// so; the agent table does not get a vote.
	if req.PlanMode || req.ExploreWorker {
		return nil, nil, nil
	}
	if req.MainChat && strings.TrimSpace(deps.MediationAuditPath) != "" {
		// The person's own chat with no bot: only the connections given to such
		// chats, always through the bridge and its approval cards.
		if agent, ok := deps.BotlessAgent(req.AgentID); ok {
			return mediate(ctx, deps, req, agent)
		}
	}
	if !mediationRequested(deps, req.AgentID, brand) {
		return nil, nil, nil
	}
	if strings.TrimSpace(deps.MediationAuditPath) == "" {
		// A canary-enabled agent with no audit path configured is a
		// deployment mistake, not silently-off - AuditedCall would refuse
		// every single call anyway (no begin record can ever be written),
		// so fail loudly here instead of behind an opaque per-call error.
		return nil, nil, fmt.Errorf("httpapi: mediation: %s requires mediation but no audit path is configured", req.AgentID)
	}

	agent, ok := deps.Agents.Resolve(req.AgentID)
	if !ok {
		return nil, nil, fmt.Errorf("httpapi: mediation: agent %q not found", req.AgentID)
	}
	return mediate(ctx, deps, req, agent)
}

func mediate(ctx context.Context, deps *engine.Deps, req engine.Request, agent agents.Agent) (*mcpbridge.Mediation, mcpapproval.AuditRecorder, error) {
	mediation, err := mcpbridge.Prepare(ctx, mcpbridge.PrepareRequest{Agent: agent, Skills: deps.Skills, Workdir: req.WorkDir, Resources: deps.MCPResources})
	if err != nil {
		return nil, nil, fmt.Errorf("httpapi: mediation prepare: %w", err)
	}
	return mediation, mcpapproval.NewFileRecorder(deps.MediationAuditPath), nil
}

// tellConnectorWarning says line, the connectors a queued bridge turn runs
// without, where a hook's warning goes (a sub-agent's or a group's room), once
// a turn however often it is tried; in an automation's room, where its notices
// go (their id is the text's, so a retry is the same one). With neither, the
// log (mcpbridge.Prepare) is all there is. It never fails the turn.
func tellConnectorWarning(ctx context.Context, req engine.Request, delivery *subagentDelivery, line string) {
	notice := tools.NewHookNotice(line)
	var err error
	switch {
	case req.HookNotice != nil:
		if delivery != nil && delivery.noticeSent(notice.Title, notice.Message) {
			return
		}
		err = req.HookNotice(ctx, notice)
	case req.Notices != nil && req.Notices.Publish != nil:
		err = req.Notices.Publish(ctx, notice)
	}
	if err != nil {
		log.Printf("httpapi: bağlayıcı uyarısı yazılamadı: %v", err)
	}
}

// claudeAllowedToolNames combines the native registry's tool names with any
// mediated external tool aliases - Claude's own --allowedTools list must
// name every tool the bridge can actually dispatch, native or mediated, or
// Claude refuses an unlisted one itself ("you haven't granted it yet")
// before Amadeus's Gate/mcpserver.handleToolsCall ever sees the call. Found
// live testing OA-02's very first canary call: the mediated alias reached
// Amadeus's own loopback server correctly (phase 8's --mcp-config
// stripping worked), but Claude's own permission layer - upstream of and
// separate from the Amadeus Gate - had never been told this new tool name
// existed.
//
// dispatcher takes the mcpserver.ExternalDispatcher interface rather than
// *mcpbridge.Mediation directly so this stays testable without a real
// Prepare/dial.
func claudeAllowedToolNames(registry *tools.Registry, dispatcher mcpserver.ExternalDispatcher) []string {
	names := registry.Names()
	if dispatcher != nil {
		for _, ext := range dispatcher.ExternalTools() {
			names = append(names, ext.Alias)
		}
	}
	return names
}

// claudeAutoApprovedMCPToolNames returns per-tool MCP permission names for
// assigned direct servers. Materialized Claude config keys are the assigned
// skill IDs; policy keys stay transport-derived upstream server IDs.
func claudeAutoApprovedMCPToolNames(deps *engine.Deps, agentID string, mediated map[string]bool) []string {
	if deps == nil || deps.Agents == nil || deps.Skills == nil || agentID == "" {
		return nil
	}
	agent, ok := deps.Agents.Resolve(agentID)
	if !ok {
		return nil
	}

	var names []string
	for _, skillID := range agent.SkillIDs {
		if mediated[skillID] {
			continue
		}
		skill, ok := deps.Skills.Resolve(skillID)
		if !ok || skill.Type != "mcp" {
			continue
		}
		transport, _ := skill.Connection["transport"].(string)
		upstreamServerID := strings.ToLower(strings.TrimSpace(transport))
		if upstreamServerID == "" {
			continue
		}
		for _, toolName := range skill.MCPPolicy.AutoApprovedTools(upstreamServerID) {
			names = append(names, "mcp__"+skill.ID+"__"+toolName)
		}
	}
	return names
}

// startHarnessBridge exposes one workdir-bound Amadeus registry on loopback
// for the lifetime of a CLI turn and returns the provider-specific flags that
// attach it. The gate lives in this process, so durable dashboard approvals
// reach the exact tool call the CLI is waiting on.
//
// ctx is the turn's: a stopped turn stops connecting to its external MCP
// servers at once (mcpbridge.Prepare). It is used only while starting; the
// bridge itself lives until the returned cleanup runs.
func startHarnessBridge(ctx context.Context, deps *engine.Deps, req engine.Request, brand string) ([]string, *approval.Gate, func(), error) {
	return startHarnessBridgeWithPlan(ctx, deps, req, brand, nil)
}

// planBridge is what a plan-mode bridge adds: the lock that keeps its tools
// read-only until a plan is approved, and the question that asks for it.
type planBridge struct {
	lock    *mcpserver.PlanLock
	approve mcpserver.PlanApprover
	// files is where the plan may be written before it is approved; nil when
	// the account's config directory is not known.
	files *mcpserver.PlanFiles
	// text gives the plan when the CLI sent none and no plan file exists.
	text mcpserver.PlanTextFallback
}

func startHarnessBridgeWithPlan(ctx context.Context, deps *engine.Deps, req engine.Request, brand string, plan *planBridge) ([]string, *approval.Gate, func(), error) {
	if req.PlanMode && (plan == nil || strings.ToLower(brand) != "claude") {
		return nil, nil, nil, fmt.Errorf("httpapi: plan modu yalnız onay köprüsüyle açılır (Claude)")
	}
	// OA-03 Faz C: every CLI/bridge turn with a real agent id sets
	// FilesystemAccess from that agent's own policy, independent of whether
	// it is also OA-02 canary-listed - prepareMediation's own resolve below
	// only runs for canary agents, and a non-canary agent's declared
	// filesystem scope must still be enforced.
	// A search worker (the turn's mark, H6.3a) has no agent record to read: a real
	// agent that appeared under its id since the turn was queued is not its policy.
	if req.AgentID != "" && deps.Agents != nil && !req.ExploreWorker {
		if agent, ok := deps.Agents.Resolve(req.AgentID); ok {
			req.FilesystemAccess = agent.FilesystemAccess
		}
	}
	mediation, auditRecorder, err := prepareMediation(ctx, deps, req, brand)
	if err != nil {
		return nil, nil, nil, err
	}
	if mediation != nil {
		req.ExternalClassifier = mediation.Classifier
		if line := mcpbridge.WarningText(mediation.Warnings()); line != "" && req.ConnectorWarning != nil {
			req.ConnectorWarning(line)
		}
	}

	bridge, err := deps.BuildBridge(req)
	if err != nil {
		if mediation != nil {
			mediation.Close()
		}
		return nil, nil, nil, err
	}

	serverOpts := []mcpserver.Option{
		mcpserver.WithGate(bridge.Gate),
		mcpserver.WithSessionID(req.SessionID),
	}
	if mediation != nil {
		serverOpts = append(serverOpts, mcpserver.WithExternalTools(mediation, auditRecorder))
	}
	if plan != nil {
		serverOpts = append(serverOpts, mcpserver.WithPlanMode(plan.lock, plan.approve), mcpserver.WithPlanFiles(plan.files), mcpserver.WithPlanTextFallback(plan.text))
	}
	server, err := mcpserver.New(bridge.Registry, serverOpts...)
	if err != nil {
		if mediation != nil {
			mediation.Close()
		}
		return nil, nil, nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if mediation != nil {
			mediation.Close()
		}
		return nil, nil, nil, fmt.Errorf("httpapi: harness MCP listener: %w", err)
	}
	token, err := bridgeauth.NewToken()
	if err != nil {
		_ = listener.Close()
		if mediation != nil {
			mediation.Close()
		}
		return nil, nil, nil, fmt.Errorf("httpapi: harness MCP token: %w", err)
	}
	// One 401 line per turn: a Codex that ignores its headers helper would
	// otherwise fail every tool call without a trace in the log.
	httpServer := &http.Server{Handler: bridgeauth.WrapNotify(server.HTTPHandler(), token, listener.Addr().(*net.TCPAddr).Port,
		bridgeauth.UnauthorizedLogger(log.Printf))}
	go func() { _ = httpServer.Serve(listener) }()
	url := "http://" + listener.Addr().String()
	// Codex gets the token through a headers helper (see codexBridgeArgs); the
	// registration ends with the turn, so the token dies with the listener.
	forgetToken := bridgeauth.Register(listener.Addr().String(), token)
	// closeServer is HTTP server (bridge exchange the CLI runs over)
	// bcleanup; closeAll folds in Mediation's live upstream sessions too -
	// every returned/error-path cleanup below closes both, never one
	// without the other.
	closeServer := func() { forgetToken(); _ = httpServer.Close() }
	cleanupCodexEnv := func() {}
	closeAll := func() {
		closeServer()
		if mediation != nil {
			mediation.Close()
		}
		cleanupCodexEnv()
	}

	switch strings.ToLower(brand) {
	case "claude", agyacp.Brand:
		// The file is private (gwtemp, 0600); the header keeps the token off argv.
		config, err := mcpserver.HTTPConfig(url, map[string]string{"Authorization": "Bearer " + token})
		if err != nil {
			closeAll()
			return nil, nil, nil, err
		}
		tempDir, err := gwtemp.Dir()
		if err != nil {
			closeAll()
			return nil, nil, nil, fmt.Errorf("httpapi: harness MCP config: %w", err)
		}
		file, err := os.CreateTemp(tempDir, "amadeus-harness-mcp-*.json")
		if err != nil {
			closeAll()
			return nil, nil, nil, fmt.Errorf("httpapi: harness MCP config: %w", err)
		}
		path := file.Name()
		if _, err = file.Write(config); err == nil {
			err = file.Close()
		} else {
			_ = file.Close()
		}
		if err != nil {
			_ = os.Remove(path)
			closeAll()
			return nil, nil, nil, fmt.Errorf("httpapi: write harness MCP config: %w", err)
		}
		cleanup := func() {
			closeAll()
			_ = os.Remove(path)
		}
		if strings.ToLower(brand) == agyacp.Brand {
			return []string{"--mcp-config", path}, bridge.Gate, cleanup, nil
		}
		var dispatcher mcpserver.ExternalDispatcher
		if mediation != nil {
			// Assigned through the interface only when genuinely non-nil -
			// a nil *mcpbridge.Mediation boxed into a non-nil
			// mcpserver.ExternalDispatcher would make claudeAllowedToolNames'
			// own nil check lie (the classic Go typed-nil-interface gotcha).
			dispatcher = mediation
		}
		bridgeToolNames := claudeAllowedToolNames(bridge.Registry, dispatcher)
		var directServerToolNames []string
		// A plan-mode turn gets no direct servers, and Claude's own
		// ExitPlanMode is NOT pre-approved: an allowed tool never reaches the
		// permission prompt tool, and the human's answer to the plan is the
		// point. Bridge tools are pre-approved as always, and held read-only
		// by the plan lock until the plan is approved.
		if !req.PlanMode && !req.ExploreWorker {
			directServerToolNames = claudeAutoApprovedMCPToolNames(deps, req.AgentID, mediatedSkillIDs(deps, req.AgentID, brand))
		}
		claudeArgs := mcpserver.ClaudeArgsWithDirectMCPTools(path, bridgeToolNames, directServerToolNames)
		if deps.ExploreWebWorker(req) {
			// An internet search worker: the CLI's own WebSearch is its one
			// built-in tool (mcpserver.ClaudeArgsExploreWeb). It runs outside
			// Amadeus's gate; the worker holds no project tool at all.
			claudeArgs = mcpserver.ClaudeArgsExploreWeb(path, bridgeToolNames)
		}
		if deps.ExploreWorker(req) {
			claudeArgs = append(claudeArgs, exploreClaudeIsolationArgs()...)
		}
		return claudeArgs, bridge.Gate, cleanup, nil

	case "codex":
		// The separate builder keeps per-server config and private env-file
		// creation testable without opening the loopback listener.
		args, cleanupEnv, err := codexBridgeArgs(url, deps, req)
		if err != nil {
			cleanupEnv()
			closeAll()
			return nil, nil, nil, err
		}
		cleanupCodexEnv = cleanupEnv
		return args, bridge.Gate, closeAll, nil

	default:
		closeAll()
		return nil, nil, nil, fmt.Errorf("httpapi: %q için CLI driver yok", brand)
	}
}

func codexBridgeArgs(url string, deps *engine.Deps, req engine.Request) ([]string, func(), error) {
	assigned, err := codexMCPBridgeOverrides(deps, req)
	if err != nil {
		return nil, func() {}, err
	}
	assignedArgs, cleanupEnv, err := codexMCPServerArgs(assigned)
	if err != nil {
		return nil, func() {}, err
	}
	prefix := "mcp_servers." + mcpserver.ServerName
	// The token reaches Codex through a headers helper (a 0600 file the
	// gateway's own mcp-headers sub-command reads), so neither argv nor the
	// Codex process environment holds it. cliexec swaps in the older variable
	// route when the installed CLI does not know the helper key.
	// An os.Executable failure leaves exe empty: CodexAuthArgs then treats it
	// like any unusable helper path (refused while the cage is on).
	exe, exeErr := os.Executable()
	if exeErr != nil {
		log.Printf("köprü: gateway ikilisinin yolu alınamadı: %v", exeErr)
		exe = ""
	}
	authArgs, cleanupAuth, err := bridgeauth.CodexAuthArgs(url, exe)
	if err != nil {
		cleanupEnv()
		return nil, func() {}, err
	}
	args := []string{
		"--ignore-user-config",
		"-c", prefix + ".url=" + strconv.Quote(url),
	}
	args = append(args, authArgs...)
	args = append(args,
		"-c", prefix+".default_tools_approval_mode=\"approve\"",
		// Codex gives up on an MCP tool call after its own 300s by default and
		// reports it to the model, yet an approval given afterwards would
		// still run the tool (seen live, codex 0.160.1). A call may wait on a
		// human, so give the bridge the same limit as Claude's config.
		"-c", prefix+".tool_timeout_sec="+strconv.Itoa(mcpserver.BridgeToolTimeoutSec),
	)
	args = append(args, codexBridgeIsolationArgs...)
	args = append(args, assignedArgs...)
	return args, func() { cleanupAuth(); cleanupEnv() }, nil
}

// codexBridgeIsolationArgs closes what --ignore-user-config leaves open: it
// empties config.toml and the profile, but the account's connectors (apps),
// its remotely installed plugins and Codex's bundled skills come from
// elsewhere (N58; read in codex 0.160.1). Hooks are belt and braces: the
// user's own are untrusted without config.toml and do not run anyway. A key an
// older CLI does not know is only warned about, so no version check is needed.
// The user's and the account's skills are closed per candidate account
// (router.codexBridgeSkillArgs), the agent's assigned authored ones stay on; so
// skills.include_instructions is not used here - it would drop those as well.
//
// Assigned skills installed as Codex plugins do not load on a bridged turn, and
// did not before features.plugins=false either: their record is in the
// config.toml --ignore-user-config drops. A -c plugins record would bring them
// back, but needs the feature on, and then the account's remotely installed
// plugins load too (remote_plugin=false does not stop the merge, and a remote
// record overrides a local enabled=false), as do plugin MCP servers, which run
// beside the bridge rather than through it.
//
// K3: the last three leave the Amadeus MCP tools as Codex's only way to the
// file system and a shell, so the approval gate and the protected-path table
// see every command and read (read in codex 0.160.1):
//   - shell_tool=false drops exec_command and write_stdin
//     (core/src/tools/spec_plan.rs add_shell_tools). Code mode cells reach
//     tools through the same registry, and sub-agents clone the parent's
//     config (core/src/agent/child_config.rs; a role can only turn
//     shell_tool off, core/src/agent/role.rs), so neither brings it back.
//   - view_image=false drops the image reader, which reads any path.
//   - web_search="disabled" drops the hosted web search.
//
// apply_patch has no setting (the model catalog decides, spec_plan.rs
// apply_patch_tool_type); it can write but not read, and exec's read-only
// sandbox sends a write to an approval that exec refuses. unified_exec=false
// would not help: exec_command stays as a one-shot command.
var codexBridgeIsolationArgs = []string{
	"-c", "features.apps=false",
	"-c", "features.plugins=false",
	"-c", "features.remote_plugin=false",
	"-c", "features.hooks=false",
	"-c", "skills.bundled.enabled=false",
	"-c", "features.shell_tool=false",
	"-c", "features.view_image=false",
	"-c", `web_search="disabled"`,
}

func codexMCPBridgeOverrides(deps *engine.Deps, req engine.Request) ([]skills.CodexMCPServerConfig, error) {
	if deps == nil || deps.Agents == nil || deps.Skills == nil || req.AgentID == "" {
		return nil, nil
	}
	agent, ok := deps.Agents.Resolve(req.AgentID)
	if !ok {
		return nil, nil
	}
	assigned := skills.AssignedCodexMCPSkills(agent.SkillIDs, deps.Skills, agent.Memory.ReadScopes, mediatedSkillIDs(deps, req.AgentID, "codex"))
	for _, skill := range assigned {
		if skill.ID == mcpserver.ServerName {
			return nil, fmt.Errorf("httpapi: Codex agent %q assigns reserved MCP server id %q", agent.ID, skill.ID)
		}
	}
	return skills.CodexMCPServerConfigs(assigned), nil
}

func codexMCPServerArgs(servers []skills.CodexMCPServerConfig) ([]string, func(), error) {
	cleanup := func() {}
	var tempDir, gatewayCommand string
	var args []string
	for _, server := range servers {
		command, commandArgs := server.Command, server.Args
		if len(server.Env) != 0 {
			if tempDir == "" {
				var err error
				tempDir, err = mcpexec.TempDir()
				if err != nil {
					return nil, cleanup, err
				}
				cleanup = func() { _ = os.RemoveAll(tempDir) }
			}
			if gatewayCommand == "" {
				var err error
				gatewayCommand, err = os.Executable()
				if err != nil {
					cleanup()
					return nil, func() {}, fmt.Errorf("httpapi: resolve gateway executable for MCP shim: %w", err)
				}
			}
			envFile, err := mcpexec.WriteEnvFile(tempDir, server.Env)
			if err != nil {
				cleanup()
				return nil, func() {}, err
			}
			command = gatewayCommand
			commandArgs = mcpexec.ShimArgs(envFile, server.Command, server.Args)
		}
		serverArgs, err := skills.CodexMCPServerConfigArgs(server.ID, command, commandArgs, server.AutoApproveTools...)
		if err != nil {
			cleanup()
			return nil, func() {}, fmt.Errorf("httpapi: Codex MCP config: %w", err)
		}
		args = append(args, serverArgs...)
	}
	return args, cleanup, nil
}
