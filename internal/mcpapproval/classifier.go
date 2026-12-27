// Package mcpapproval is OA-02 phase 6: the Gate classifier for external
// MCP tool calls. It turns internal/mcpmediation's alias plan and a
// skill's mcp_policy (internal/skills, OA-02 phase 3) into
// approval.Request values, and wraps an approved call with the
// begin/decision/end audit trail design doc 5.3 asks for.
//
// This package owns the ONLY place mcp_policy effect/approval rules are
// interpreted as an actual approval decision - internal/mcpmediation stays
// policy-free by design, and internal/skills only carries the data.
package mcpapproval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/skills"
)

// unknownPromptRule is the fail-safe default for a tool with no matching
// policy at all (no mcp_policy on the skill, or no rule for this server) -
// design doc 5.1: "Null/eski kayıt her tool için unknown → prompt demektir".
var unknownPromptRule = skills.MCPToolRule{Effect: "unknown", Approval: "prompt"}

// Classifier implements approval.ExternalClassifier for one turn's already
// resolved external MCP bindings. It is built fresh per turn (mirroring
// how internal/harness/engine's buildGate already constructs a fresh Gate
// per turn) with that turn's agent/workdir identity closed over - those
// values belong in every signature this produces, and there is no other
// place in the Gate.Evaluate/WouldAsk call path to supply them without
// threading new parameters through every existing caller.
//
// Classifier does no discovery/network itself: Aliases is handed to it
// already built (OA-02 phase 7's job), and Policies is a snapshot of each
// bound skill's mcp_policy at the moment the turn started.
type Classifier struct {
	AgentID string
	Workdir string
	Aliases mcpmediation.AliasPlan
	// Policies maps SkillID -> that skill's resolved mcp_policy. A skill
	// with no entry (or a nil value) is treated exactly like an explicit
	// nil policy - unknownPromptRule for every one of its tools.
	Policies map[string]*skills.MCPPolicy
	// ResourceServers is set when the turn has the resource tools (H8.3):
	// SkillID -> the connector's upstream server id, for every assigned
	// connector. Nil: the tools are not on and their names are not answered
	// for.
	ResourceServers map[string]string
}

// ClassifyExternal implements approval.ExternalClassifier.
func (c *Classifier) ClassifyExternal(call tools.Call) (approval.Request, bool) {
	key, ok := c.Aliases.ByAlias[call.Name]
	if !ok {
		return c.classifyResource(call)
	}

	rule, policyRevision := c.resolveRule(key)
	req := approval.Request{Tool: call.Name, Input: call.Input}

	switch rule.Approval {
	case "deny":
		req.Risk = approval.RiskBlocked
		req.Reason = fmt.Sprintf("mcp_policy: %s.%s approval=deny", key.UpstreamServerID, key.OriginalToolName)
		return req, true

	case "auto":
		// Recheck the read-only invariant at execution too: a legacy/YAML
		// policy must not turn write+auto into a free external call.
		if rule.Effect == "read" {
			req.Risk = approval.RiskNone
			return req, true
		}
		fallthrough

	default: // "prompt", and any value this package has never seen (fail closed to asking)
		req.Risk = riskFor(rule.Effect)
		// Deliberately just the tool identity, never call.Input: design doc
		// 4.3/5.3 - sensitive arguments must not sit in Summary, which the
		// Gate's audit JSONL persists in plain text. The full raw call is
		// still available to a human deciding via Request.Input (json:"-",
		// same as every native Request), exactly like the native path.
		req.Summary = fmt.Sprintf("%s.%s", key.UpstreamServerID, key.OriginalToolName)
		req.Signatures = []string{c.signature(key, policyRevision, call)}
		return req, true
	}
}

// riskFor maps a policy effect onto the Risk enum FormatPrompt already
// knows how to word. write keeps RiskWrite's "Yazma işlemi" phrasing and
// execute keeps RiskExec's "Komut çalıştırılacak" phrasing - both
// accurate descriptions of what an external tool with that effect does.
// Everything else (read+prompt, unknown) gets RiskExternal, since neither
// existing phrasing fits.
func riskFor(effect string) approval.Risk {
	switch effect {
	case "write":
		return approval.RiskWrite
	case "execute":
		return approval.RiskExec
	default:
		return approval.RiskExternal
	}
}

// resolveRule applies the priority order design doc 5.1 specifies: an
// explicit per-tool rule, else the server's own default, else the global
// unknown/prompt fail-safe (no policy at all, or no entry for this
// upstream server). Returns the policy revision alongside so the caller
// can fold it into the signature - "" when there is no policy to attribute
// a revision to.
func (c *Classifier) resolveRule(key mcpmediation.ToolKey) (skills.MCPToolRule, string) {
	policy := c.Policies[key.SkillID]
	if policy == nil {
		return unknownPromptRule, ""
	}
	server, ok := policy.Servers[key.UpstreamServerID]
	if !ok {
		return unknownPromptRule, policy.Revision
	}
	if rule, ok := server.Tools[key.OriginalToolName]; ok {
		return rule, policy.Revision
	}
	return server.Default, policy.Revision
}

// signature is the exact_call grant this call needs (design doc 5.3 - the
// only scope this phase implements; a broader repo/project scope needs its
// own policy field and extractor contract, deliberately not built here).
// Its own "mcp_exact:" prefix keeps it out of the native signature
// namespace entirely - a native `tool:*`/bash/file grant can never satisfy
// an external call, and vice versa, exactly as design doc 5.3 requires.
//
// Bound to agent + workdir + skill (standing in for "binding/credential
// scope revision" - skills.Skill has no separate connection-revision field
// yet) + policy revision + original tool + a canonical hash of the
// arguments. Any of those changing means a different signature, so a
// stale grant can never carry over silently.
func (c *Classifier) signature(key mcpmediation.ToolKey, policyRevision string, call tools.Call) string {
	identity := strings.Join([]string{
		c.AgentID, c.Workdir, key.SkillID, policyRevision, key.OriginalToolName, CanonicalArgsHash(call.Input),
	}, "\x1f") // unit separator: none of these fields legitimately contain it
	sum := sha256.Sum256([]byte(identity))
	return "mcp_exact:" + hex.EncodeToString(sum[:16])
}

// CanonicalArgs is the one lossless canonical form of a call's arguments:
// the bytes the approval signature hashes AND the bytes forwarded to the
// server, so what the user approved is what runs (H3.6h fix 2). Keys are
// sorted (encoding/json.Marshal sorts map keys); numbers are kept as the
// literal the model wrote (json.Number), never rounded through float64 -
// 9007199254740993 stays 9007199254740993, and 1.0, 1 and 1e0 stay three
// different values. An empty input is the empty object. A duplicate key
// (which value would the server read?), trailing data or malformed JSON is
// an error.
func CanonicalArgs(input json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(input)) == 0 {
		return json.RawMessage("{}"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	v, err := decodeExact(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("mcpapproval: argümanlardan sonra fazladan veri var")
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// maxArgsDepth bounds decodeExact's recursion (encoding/json's own limit is
// 10000; arguments nested deeper than this are not a real call).
const maxArgsDepth = 512

// decodeExact decodes one JSON value token by token, refusing a duplicate
// object key (json.Unmarshal silently keeps the last one, a server may read
// the first).
func decodeExact(dec *json.Decoder, depth int) (any, error) {
	if depth > maxArgsDepth {
		return nil, errors.New("mcpapproval: argümanlar çok derin")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil // string, json.Number, bool, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, errors.New("mcpapproval: geçersiz nesne anahtarı")
			}
			if _, dup := obj[key]; dup {
				return nil, fmt.Errorf("mcpapproval: %q anahtarı iki kez geçiyor", key)
			}
			val, err := decodeExact(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = val
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return obj, nil
	case '[':
		arr := []any{}
		for dec.More() {
			val, err := decodeExact(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return arr, nil
	}
	return nil, errors.New("mcpapproval: beklenmeyen ayraç")
}

// CanonicalArgsHash hashes CanonicalArgs(input): key-order-independent and
// as exact as the arguments forwarded, so two different numbers never share
// it. Input CanonicalArgs refuses (malformed JSON, a duplicate key, which a
// well-behaved model never sends but this must not panic or silently
// collide on) hashes the raw bytes instead, under a distinct prefix.
//
// Exported so AuditedCall's callers (the bridge's mcpserver and the native
// adapter) compute the identical hash Classifier already put in the
// signature - the begin/end audit trail and the Gate's own decision audit
// must correlate on the same value, not two independently derived ones.
func CanonicalArgsHash(input json.RawMessage) string {
	if canon, err := CanonicalArgs(input); err == nil {
		sum := sha256.Sum256(canon)
		return hex.EncodeToString(sum[:16])
	}
	sum := sha256.Sum256(input)
	return "raw:" + hex.EncodeToString(sum[:16])
}
