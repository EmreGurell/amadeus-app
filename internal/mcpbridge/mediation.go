// Package mcpbridge is OA-02 phase 7: the common mediation lifecycle one
// bridge-engine turn prepares once and tears down once, wiring
// internal/mcpmediation's binding plan, a live internal/mcpclient
// connection per binding, and internal/mcpapproval's classifier into one
// atomic unit.
//
// Deliberately NOT called from internal/harness/engine - the engine is below
// this package (it imports internal/harness). internal/httpapi's
// startHarnessBridge (Claude/Codex chat-approval and Room durable turns)
// calls Prepare; the gateway's native main chat calls PrepareNative
// (native.go, H3.6h) and hands its tools to engine.ExternalTools. The public
// /v1/mcp endpoint, the terminal path and the other native paths (rooms,
// sub-agents, /v1/harness/stream, queued tasks) get no mediation yet.
package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpclient"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/redact"
	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// session is the slice of *mcpclient.Session this package needs - an
// interface so Prepare's atomicity/error-path tests can inject a fake
// instead of dialing real subprocesses or servers.
type session interface {
	ListTools(ctx context.Context) ([]*mcp.Tool, error)
	CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error)
	Close() error
}

// dialFunc opens one binding's session - production always uses
// mcpclient.Dial (defaultDial); tests substitute a fake.
type dialFunc func(ctx context.Context, skillID string, connection map[string]any) (session, error)

func defaultDial(ctx context.Context, skillID string, connection map[string]any) (session, error) {
	return mcpclient.Dial(ctx, skillID, connection)
}

// ExternalTool is one live-discovered tool, wire-shaped for
// internal/mcpserver's tools/list response.
type ExternalTool struct {
	Alias       string
	Description string
	InputSchema json.RawMessage
}

// Mediation is one turn's prepared external MCP surface: every assigned
// type=mcp skill dialed, the live tools of those that opened discovered and
// aliased (the others are in Warnings), and a Classifier ready to hand a Gate. Callers must call Close when the
// turn ends.
type Mediation struct {
	Classifier *mcpapproval.Classifier
	Aliases    mcpmediation.AliasPlan
	tools      []ExternalTool
	warnings   []NativeWarning
	sessions   map[string]session // by SkillID
	// connections is what each session was dialed with (vault scope
	// applied), kept to take its address out of call errors.
	connections map[string]map[string]any // by SkillID
	// life ends when Close runs, cutting off every call still in flight so
	// closing a session never waits on one (the SDK's Close does).
	life    context.Context
	endLife context.CancelFunc
	// resources is the turn's connectors for ListMcpResourcesTool and
	// ReadMcpResourceTool (H8.3); nil when the switch is off or the agent has no
	// connector.
	resources *resourceSet
}

// ExternalTools lists every live-discovered tool this Mediation can
// dispatch, wire-shaped for a tools/list response. A method rather than a
// field so a small structural interface (internal/mcpserver's
// ExternalDispatcher) can require it without depending on this package's
// internals for a mock in its own tests.
func (m *Mediation) ExternalTools() []ExternalTool {
	if m.resources == nil {
		return m.tools
	}
	// A copy: the resource tools follow the server's, the Mediation's own list
	// stays what discovery made it.
	return append(append(make([]ExternalTool, 0, len(m.tools)+2), m.tools...), resourceToolDefs()...)
}

// Warnings are the connectors the turn goes on without, in the agent's order
// (WarningText makes the line the person sees).
func (m *Mediation) Warnings() []NativeWarning { return m.warnings }

// PrepareRequest is what Prepare needs to resolve one agent's assigned
// external MCP skills into a live Mediation.
type PrepareRequest struct {
	Agent   agents.Agent
	Skills  *skills.Table
	Workdir string
	// Resources gives the turn ListMcpResourcesTool and ReadMcpResourceTool
	// (H8.3, the gateway's -mcp-resources flag) when the agent has a connector.
	Resources bool
}

// Prepare builds a Mediation for req. A connector whose server cannot be
// opened (dial, tools/list or connectTimeout) is left out and said in
// Warnings, as on the native chat (PrepareNative): one server that is down
// must not keep the agent from answering at all. The caller shows the
// warnings; its direct CLI config stays stripped (httpapi.mediatedSkillIDs
// goes by the plan, not by what opened), so the tools are absent, never
// unmediated.
//
// Everything else still fails the turn with no partial state, every opened
// session closed: a binding plan issue (missing/duplicate skill, invalid
// transport), a vault scope that cannot be applied, an alias collision, and
// a turn that stopped.
//
// An agent with no assigned type=mcp skills is not an error: Prepare
// returns a Mediation with an empty Classifier/Tools, so a caller can
// treat every turn uniformly rather than special-casing "no mediation
// needed".
func Prepare(ctx context.Context, req PrepareRequest) (*Mediation, error) {
	return prepare(ctx, req, defaultDial)
}

func prepare(ctx context.Context, req PrepareRequest, dial dialFunc) (*Mediation, error) {
	plan := mcpmediation.BuildPlan(req.Agent, req.Skills)
	if len(plan.Issues) != 0 {
		return nil, fmt.Errorf("mcpbridge: %s: binding plan has issues: %+v", req.Agent.ID, plan.Issues)
	}
	if len(plan.Bindings) == 0 {
		// A stopped turn gets no Mediation, empty ones included.
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("mcpbridge: %s: hazırlık durduruldu: %w", req.Agent.ID, err)
		}
		return &Mediation{
			Classifier: &mcpapproval.Classifier{AgentID: req.Agent.ID, Workdir: req.Workdir},
			sessions:   map[string]session{},
		}, nil
	}

	sessions := make(map[string]session, len(plan.Bindings))
	connections := make(map[string]map[string]any, len(plan.Bindings))
	policies := make(map[string]*skills.MCPPolicy, len(plan.Bindings))
	closeAll := func() {
		for _, s := range sessions {
			_ = s.Close()
		}
	}

	// Every scope is applied before any server starts, so a refusal here
	// leaves nothing to close.
	type opening struct {
		skill      skills.Skill
		sess       session
		discovered []*mcp.Tool
		err        error
	}
	openings := make([]opening, len(plan.Bindings))
	for i, b := range plan.Bindings {
		skill, ok := req.Skills.Resolve(b.SkillID)
		if !ok {
			return nil, fmt.Errorf("mcpbridge: %s: skill vanished between planning and dial", b.SkillID)
		}
		connection, err := scopedConnection(skill, req.Agent.Memory.ReadScopes)
		if err != nil {
			return nil, err
		}
		openings[i].skill = skill
		connections[b.SkillID] = connection
	}
	// Dialed at once: a turn waits for the slowest server (connectTimeout),
	// not for the sum of those that are down.
	var wg sync.WaitGroup
	for i, b := range plan.Bindings {
		o, connection := &openings[i], connections[b.SkillID]
		wg.Add(1)
		go func() {
			defer wg.Done()
			o.sess, o.discovered, o.err = connectBinding(ctx, dial, b.SkillID, connection)
		}()
	}
	wg.Wait()
	for i, b := range plan.Bindings {
		if openings[i].err == nil {
			sessions[b.SkillID] = openings[i].sess
		}
	}
	// Before the errors are read: a stopped turn fails every connect still
	// under way, and none of those is a server that is down.
	if err := ctx.Err(); err != nil {
		closeAll()
		return nil, fmt.Errorf("mcpbridge: %s: hazırlık durduruldu: %w", req.Agent.ID, err)
	}

	var warnings []NativeWarning
	var toolKeys []mcpmediation.ToolKey
	var resourceConnectors []*resourceConnector
	liveTools := make(map[mcpmediation.ToolKey]*mcp.Tool)
	for i, b := range plan.Bindings {
		skill, discovered := openings[i].skill, openings[i].discovered
		if req.Resources {
			rc := &resourceConnector{skillID: b.SkillID, upstream: b.UpstreamServerID, name: cleanName(skill)}
			if err := openings[i].err; err != nil {
				rc.reason = openFailure(err)
			} else {
				rc.sess, rc.connection, rc.secrets = openings[i].sess, connections[b.SkillID], connectionSecrets(connections[b.SkillID])
			}
			resourceConnectors = append(resourceConnectors, rc)
		}
		if err := openings[i].err; err != nil {
			delete(connections, b.SkillID)
			warnings = append(warnings, NativeWarning{Connector: cleanName(skill), Reason: openFailure(err)})
			// Already without the address (connectBinding), masked again
			// for the log.
			log.Printf("mcpbridge: %s: bağlayıcı açılamadı, tur onsuz sürüyor: %s", req.Agent.ID, redact.Text(err.Error()))
			continue
		}
		policies[b.SkillID] = skill.MCPPolicy

		skipped := 0
		for _, tool := range discovered {
			// The native chat's name rule (H3.6h fix 4): a name too long or
			// with a control, format or line-break character is not offered,
			// so the audit record, the card and the log never carry one.
			if tool == nil || !validServerToolName(tool.Name) {
				skipped++
				continue
			}
			key := mcpmediation.ToolKey{SkillID: b.SkillID, UpstreamServerID: b.UpstreamServerID, OriginalToolName: tool.Name}
			toolKeys = append(toolKeys, key)
			liveTools[key] = tool
		}
		if skipped > 0 {
			log.Printf("mcpbridge: %s: %d araç geçersiz adı yüzünden sunulmadı", b.SkillID, skipped)
		}
	}

	aliases := mcpmediation.PlanAliases(plan, toolKeys)
	if len(aliases.Issues) != 0 {
		closeAll()
		return nil, fmt.Errorf("mcpbridge: %s: alias plan has issues: %+v", req.Agent.ID, aliases.Issues)
	}

	external := make([]ExternalTool, 0, len(toolKeys))
	for _, key := range toolKeys {
		tool := liveTools[key]
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("mcpbridge: %s: marshal input schema for %s: %w", key.SkillID, key.OriginalToolName, err)
		}
		external = append(external, ExternalTool{
			Alias: aliases.ByKey[key], Description: tool.Description, InputSchema: schema,
		})
	}

	if testHookPrepared != nil {
		testHookPrepared()
	}
	// A turn that stopped after its last binding connected gets no
	// Mediation: every session opened for it is closed here.
	if err := ctx.Err(); err != nil {
		closeAll()
		return nil, fmt.Errorf("mcpbridge: %s: hazırlık durduruldu: %w", req.Agent.ID, err)
	}

	life, endLife := context.WithCancel(context.Background())
	classifier := &mcpapproval.Classifier{AgentID: req.Agent.ID, Workdir: req.Workdir, Aliases: aliases, Policies: policies}
	var resources *resourceSet
	if req.Resources {
		resources = newResourceSet(life, resourceConnectors)
		classifier.ResourceServers = resources.readable()
	}
	return &Mediation{
		Classifier:  classifier,
		Aliases:     aliases,
		tools:       external,
		warnings:    warnings,
		sessions:    sessions,
		connections: connections,
		life:        life,
		endLife:     endLife,
		resources:   resources,
	}, nil
}

// scopedConnection is the connection a binding is dialed with: for a
// vault-scoped skill, the agent's read scopes applied by the very helper the
// direct paths use (skills.WithVaultAllowedDirs - router's per-agent
// --mcp-config and the Codex profile), so the mediated server sees the same
// OBSIDIAN_ALLOWED_DIRS a direct one would. Other skills are unchanged.
//
// A vault-scoped skill whose env is not a map cannot carry the scope (the
// helper would drop the env, values and all), so its server is not started:
// the turn fails closed rather than running it unscoped or half-configured.
func scopedConnection(skill skills.Skill, scopes []string) (map[string]any, error) {
	if !skills.IsVaultScoped(skill) {
		return skill.Connection, nil
	}
	switch skill.Connection["env"].(type) {
	case nil, map[string]any, map[string]string:
	default:
		return nil, fmt.Errorf("mcpbridge: %s: vault kapsamı uygulanamadı (connection.env bir eşleme değil); sunucu başlatılmadı", skill.ID)
	}
	return skills.WithVaultAllowedDirs(skill, scopes).Connection, nil
}

// DispatchRequest is what a caller (internal/mcpserver) already has in
// hand right after its Gate approved a call - Mediation resolves the rest
// (skill/server/tool identity, policy revision) itself from the same
// Aliases/Policies state Classifier used to produce the approval signature
// in the first place, so that resolution logic exists in exactly one
// place.
type DispatchRequest struct {
	Alias      string
	SessionID  string
	ApprovalID string
	// ArgsHash should be mcpapproval.CanonicalArgsHash(raw arguments) - the
	// same value Classifier folded into the approval signature, so the
	// audit trail and the approval decision correlate on one hash.
	ArgsHash  string
	Decision  approval.Decision
	Arguments any
}

// Dispatch resolves req.Alias to its live session and forwards the call
// through mcpapproval.AuditedCall. ok is false when alias is not one of
// this Mediation's tools - the caller falls back to its native registry in
// that case, exactly like Gate.classify falls back to the native Classify.
func (m *Mediation) Dispatch(ctx context.Context, rec mcpapproval.AuditRecorder, req DispatchRequest) (result tools.Result, ok bool, err error) {
	if m.resources != nil && (req.Alias == mcpmediation.ListResourcesTool || req.Alias == mcpmediation.ReadResourceTool) {
		res, err := m.dispatchResource(ctx, rec, req)
		return res, true, err
	}
	key, found := m.Aliases.ByAlias[req.Alias]
	if !found {
		return tools.Result{}, false, nil
	}
	sess, found := m.sessions[key.SkillID]
	if !found {
		// Prepare is atomic - every binding in Aliases has a session, or
		// Prepare itself failed and returned no Mediation at all. Reaching
		// this means a caller kept a Mediation past a Close it shouldn't
		// have, a programming fault, not a call the model could trigger.
		return tools.Result{}, true, fmt.Errorf("mcpbridge: %s: no live session (mediation already closed?)", key.SkillID)
	}
	var policyRevision string
	if p := m.Classifier.Policies[key.SkillID]; p != nil {
		policyRevision = p.Revision
	}
	meta := mcpapproval.CallMeta{
		SessionID: req.SessionID, AgentID: m.Classifier.AgentID, Alias: req.Alias, Key: key,
		PolicyRevision: policyRevision, ApprovalID: req.ApprovalID, ArgsHash: req.ArgsHash, Decision: req.Decision,
	}
	upstream := boundedUpstream{sess: sess, connection: m.connections[key.SkillID], skillID: key.SkillID, life: m.life}
	res, err := mcpapproval.AuditedCall(ctx, rec, meta, req.Arguments, upstream)
	return res, true, err
}

// Close tears down every live session this Mediation opened. Calls still in
// flight are cut off first, so no Close waits on one. Safe to call on a
// Mediation with no bindings (no-op).
func (m *Mediation) Close() {
	if m.endLife != nil {
		m.endLife()
	}
	for _, s := range m.sessions {
		_ = s.Close()
	}
}

// dispatchResource answers the two resource tools (H8.3). A listing is
// discovery and writes no audit record; a read goes through AuditedCall like
// any external call, so no begin record, no call.
func (m *Mediation) dispatchResource(ctx context.Context, rec mcpapproval.AuditRecorder, req DispatchRequest) (tools.Result, error) {
	if req.Alias == mcpmediation.ListResourcesTool {
		return m.resources.list(ctx, req.Arguments), nil
	}
	c, uri, sess, fail := m.resources.resolveRead(req.Arguments)
	if fail != nil {
		return *fail, nil
	}
	var revision string
	if p := m.Classifier.Policies[c.skillID]; p != nil {
		revision = p.Revision
	}
	meta := readMeta(req.SessionID, m.Classifier.AgentID, req.Alias, c, revision, req.ApprovalID, req.ArgsHash, req.Decision)
	res, err := mcpapproval.AuditedCall(ctx, rec, meta, uri, resourceUpstream{sess: sess, set: m.resources, connection: c.connection, skillID: c.skillID})
	if err != nil {
		return res, err
	}
	return m.presentRead(ctx, req.Alias, c, res), nil
}

// presentRead gives a read the native chat's presentation (nativeTool.finish):
// the connector's address and secrets masked, the text bounded (head and tail;
// the bridge has no spill file) and fenced off as data. A document is where
// text written to steer the model is most likely, and unlike a server tool's
// result this one is the gateway's own tool's. With an image the text goes in
// front of it as a block: a rich result travels by its blocks alone
// (mcpserver.toolResult).
func (m *Mediation) presentRead(ctx context.Context, alias string, c *resourceConnector, res tools.Result) tools.Result {
	shim := &nativeTool{
		native: &Native{mediation: m, secrets: map[string][]string{c.skillID: c.secrets}}, alias: alias, connector: c.name,
		key: mcpmediation.ToolKey{SkillID: c.skillID, UpstreamServerID: c.upstream, OriginalToolName: mcpmediation.ResourceReadName},
	}
	out := shim.finish(ctx, res)
	if len(out.Content) > 0 {
		text, _ := json.Marshal(map[string]string{"type": "text", "text": out.Output})
		out.Content = append([]json.RawMessage{text}, out.Content...)
	}
	return out
}
