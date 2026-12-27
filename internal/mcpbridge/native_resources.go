package mcpbridge

import (
	"context"
	"encoding/json"
	"log"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/redact"
)

// addResourceTools gives the native chat ListMcpResourcesTool and
// ReadMcpResourceTool (H8.3) over every connector the chat has assigned, open
// or not. They come after the server tools, in a fixed order; a name a native
// tool already has leaves its tool out, said in a warning.
func (n *Native) addResourceTools(req NativeRequest, nb []*nativeBinding, life context.Context) {
	connectors := make([]*resourceConnector, 0, len(nb))
	for _, item := range nb {
		c := &resourceConnector{skillID: item.binding.SkillID, upstream: item.binding.UpstreamServerID, name: item.connector, reason: item.reason}
		if item.opened {
			c.sess, c.connection, c.secrets = item.sess, item.connection, item.secrets
		}
		connectors = append(connectors, c)
	}
	n.mediation.resources = newResourceSet(life, connectors)
	n.mediation.Classifier.ResourceServers = n.mediation.resources.readable()
	for _, def := range resourceToolDefs() {
		if req.Reserved != nil && req.Reserved(def.Alias) {
			n.warn("", reasonNameTaken, 1)
			continue
		}
		n.tools = append(n.tools, &nativeResourceTool{native: n, schema: tools.Schema{Name: def.Alias, Description: def.Description, Parameters: def.InputSchema}})
	}
}

// nativeResourceTool is one of the two resource tools as the native loop sees
// it: not read-only (plan mode refuses it, and the caller leaves it out there)
// and not parallel-safe, like every external tool.
type nativeResourceTool struct {
	native *Native
	schema tools.Schema
}

func (t *nativeResourceTool) Name() string         { return t.schema.Name }
func (t *nativeResourceTool) Schema() tools.Schema { return t.schema }

func (t *nativeResourceTool) Execute(ctx context.Context, input json.RawMessage) tools.Result {
	// The same two walls as an external tool's (nativeTool.Execute): only a
	// call the gate let through, and classified as an external one, runs; the
	// policy is asked again here.
	decided, ok := tools.CallApprovalFrom(ctx)
	if !ok {
		return tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "dış araç onay kapısından geçmeden çalıştırılamaz")
	}
	if !decided.External {
		return tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "dış araç bağlayıcı politikasıyla sınıflandırılmadan çalıştırılamaz")
	}
	m := t.native.mediation
	if own, ok := m.Classifier.ClassifyExternal(tools.Call{Name: t.schema.Name, Input: input}); !ok || own.Risk == approval.RiskBlocked {
		return tools.Fail(tools.ClassBlocked, "bağlayıcı politikası (mcp_policy) bu aracı reddediyor; çağrı dış sunucuya iletilmedi")
	}
	args, err := mcpapproval.CanonicalArgs(input)
	if err != nil {
		return tools.Fail(tools.ClassInvalidInput, "argümanlar geçerli JSON değil: %v", err)
	}
	if args[0] != '{' {
		return tools.Fail(tools.ClassInvalidInput, "argümanlar bir JSON nesnesi olmalı")
	}
	if t.schema.Name == mcpmediation.ListResourcesTool {
		return m.resources.list(ctx, args)
	}

	c, uri, sess, fail := m.resources.resolveRead(args)
	if fail != nil {
		return *fail
	}
	var revision string
	if p := m.Classifier.Policies[c.skillID]; p != nil {
		revision = p.Revision
	}
	meta := readMeta(t.native.sessionID, m.Classifier.AgentID, t.schema.Name, c, revision, decided.ID, mcpapproval.CanonicalArgsHash(input), approval.Decision(decided.Decision))
	res, err := mcpapproval.AuditedCall(ctx, t.native.recorder, meta, uri, resourceUpstream{sess: sess, set: m.resources, connection: c.connection, skillID: c.skillID})
	if err != nil {
		log.Printf("mcpbridge: native kaynak okuma iletilmedi: %s", redact.Text(err.Error()))
		return tools.FailWithCode(tools.CodeUpstreamMCPUnreachable, tools.ClassBlocked, "denetim kaydı yazılamadı; çağrı dış sunucuya iletilmedi")
	}
	// The same presentation as a tool result of this connector: cleaned,
	// bounded (30 000 characters, the whole in a spill file), fenced as data.
	shim := &nativeTool{native: t.native, alias: t.schema.Name, connector: c.name,
		key: mcpmediation.ToolKey{SkillID: c.skillID, UpstreamServerID: c.upstream, OriginalToolName: mcpmediation.ResourceReadName}}
	return shim.finish(ctx, res)
}
