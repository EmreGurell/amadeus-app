package mcpapproval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/redact"
)

// SurfaceResource marks the audit records of a resource read (H8.3), so one
// is told apart from a call of a real server tool that is also named
// resources/read.
const SurfaceResource = "resource"

// MaxResourceURIBytes is the longest uri a resource read may carry.
const MaxResourceURIBytes = 2048

// maxShownURIRunes bounds the uri on a card.
const maxShownURIRunes = 200

// ValidResourceURI is the rule a resource uri meets to be passed to a server
// at all: 1 to MaxResourceURIBytes bytes of valid UTF-8, no control, format,
// line or paragraph separator character, no space but an ASCII one. The
// gateway does not open the uri itself (file:// and http:// included); it only
// hands it to the server, so this is about what the audit record, the card and
// the log can carry.
func ValidResourceURI(uri string) error {
	switch {
	case uri == "":
		return errors.New("uri boş")
	case len(uri) > MaxResourceURIBytes:
		return fmt.Errorf("uri %d bayttan uzun", MaxResourceURIBytes)
	case !utf8.ValidString(uri):
		return errors.New("uri geçerli UTF-8 değil")
	}
	for _, r := range uri {
		if r == ' ' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.IsSpace(r) {
			return errors.New("uri denetim, görünmez ya da satır sonu karakteri taşıyor")
		}
	}
	return nil
}

// ParseResourceRead reads ReadMcpResourceTool's arguments: exactly a server
// (the connector's skill id) and a valid uri.
func ParseResourceRead(input json.RawMessage) (server, uri string, err error) {
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	var in struct {
		Server string `json:"server"`
		URI    string `json:"uri"`
	}
	if err := dec.Decode(&in); err != nil {
		return "", "", errors.New("argümanlar {\"server\": string, \"uri\": string} olmalı")
	}
	if _, extra := dec.Token(); extra == nil {
		return "", "", errors.New("argümanlardan sonra fazladan veri var")
	}
	if strings.TrimSpace(in.Server) == "" {
		return "", "", errors.New("server zorunlu")
	}
	if err := ValidResourceURI(in.URI); err != nil {
		return "", "", err
	}
	return in.Server, in.URI, nil
}

// ShownResourceURI is the uri as a card and the audit summary say it: masked,
// folded onto one line and cut. Display only; the uri itself is never changed.
func ShownResourceURI(uri string) string {
	text := strings.Join(strings.Fields(redact.Text(uri)), " ")
	if r := []rune(text); len(r) > maxShownURIRunes {
		return string(r[:maxShownURIRunes]) + "…"
	}
	return text
}

// classifyResource answers for the two resource tools; ok is false for any
// other call, and for these two when the resource tools are not on
// (ResourceServers nil).
func (c *Classifier) classifyResource(call tools.Call) (approval.Request, bool) {
	if c.ResourceServers == nil {
		return approval.Request{}, false
	}
	req := approval.Request{Tool: call.Name, Input: call.Input}
	switch call.Name {
	case mcpmediation.ListResourcesTool:
		// Discovery, as listing tools is: nothing to ask.
		return req, true
	case mcpmediation.ReadResourceTool:
	default:
		return approval.Request{}, false
	}
	server, uri, err := ParseResourceRead(call.Input)
	upstream, known := c.ResourceServers[server]
	if err != nil || !known {
		// The call can never reach a server: the tool answers with the
		// reason, there is nothing to decide.
		return req, true
	}
	key := mcpmediation.ToolKey{SkillID: server, UpstreamServerID: upstream, OriginalToolName: mcpmediation.ResourceReadName}
	rule, revision := c.resolveRule(key)
	switch rule.Approval {
	case "deny":
		req.Risk = approval.RiskBlocked
		req.Reason = fmt.Sprintf("mcp_policy: %s.%s approval=deny", upstream, mcpmediation.ResourceReadName)
		return req, true
	case "auto":
		if rule.Effect == "read" {
			req.Risk = approval.RiskNone
			return req, true
		}
	}
	req.Risk = riskFor(rule.Effect)
	req.Summary = fmt.Sprintf("%s.%s %s", upstream, mcpmediation.ResourceReadName, ShownResourceURI(uri))
	req.Signatures = []string{c.resourceSignature(key, revision)}
	return req, true
}

// resourceSignature is the grant "always allow" writes for a connector's
// resource reads: the connector and resources/read, not the uri (the card
// shows which uri was asked). Its own prefix keeps it out of every other
// namespace, the exact-call one of a real tool named resources/read included.
func (c *Classifier) resourceSignature(key mcpmediation.ToolKey, policyRevision string) string {
	identity := strings.Join([]string{
		c.AgentID, c.Workdir, key.SkillID, policyRevision, key.OriginalToolName,
	}, "\x1f")
	sum := sha256.Sum256([]byte(identity))
	return "mcp_resource:" + hex.EncodeToString(sum[:16])
}
