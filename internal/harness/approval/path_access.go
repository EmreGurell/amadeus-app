package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"amadeus/internal/harness/tools"
)

type PathAccess interface {
	PathAccessTarget(tools.Call) (string, bool, error)
	GrantRoot(string, bool) error
	GrantCallRoot(string, bool, string) error
	CallContext(context.Context, string) (context.Context, func())
}

func WithPathAccess(access PathAccess) Option { return func(g *Gate) { g.pathAccess = access } }

// PathSessions keeps only filesystem signatures between turns. It is owned
// by the engine, lost on restart, and scoped by agent, session and workdir.
type PathSessions struct {
	mu      sync.Mutex
	grants  map[string]map[string]bool
	revoked map[string]bool
}

func WithPathSession(store *PathSessions, key string) Option {
	return func(g *Gate) { g.pathSessions, g.pathSessionKey = store, key }
}
func (s *PathSessions) grant(key, signature string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked[signature] {
		return
	}
	if s.grants == nil {
		s.grants = make(map[string]map[string]bool)
	}
	if s.grants[key] == nil {
		s.grants[key] = make(map[string]bool)
	}
	s.grants[key][signature] = true
}

// ForgetSessionGrant follows the carried-grant revoke policy: all sessions
// lose the exact signature, and a running turn cannot carry it back.
func (s *PathSessions) ForgetSessionGrant(signature string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked == nil {
		s.revoked = make(map[string]bool)
	}
	s.revoked[signature] = true
	for _, grants := range s.grants {
		delete(grants, signature)
	}
}

func (s *PathSessions) allows(key, signature string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grants[key][signature]
}

func (g *Gate) classifyPath(call tools.Call, original Request) Request {
	root, write, err := g.pathAccess.PathAccessTarget(call)
	if err != nil {
		return Request{Tool: "fs_access", Risk: RiskBlocked, Reason: err.Error(), Input: call.Input}
	}
	if root == "" {
		return original
	}
	mode, description, risk := "r", "okuma erişimi", RiskPathRead
	if write {
		mode, description, risk = "rw", "okuma ve yazma erişimi", RiskWrite
	}
	input, _ := json.Marshal(struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
	}{root, mode})
	return Request{Tool: "fs_access", Risk: risk, Summary: root + " klasörüne " + description, Input: input, Signatures: []string{"fsroot:" + mode + ":" + root}}
}

func pathSignature(req Request) (string, bool, error) {
	if len(req.Signatures) != 1 {
		return "", false, errors.New("geçersiz klasör erişimi imzası")
	}
	signature := req.Signatures[0]
	for _, mode := range []string{"r", "rw"} {
		prefix := "fsroot:" + mode + ":"
		if strings.HasPrefix(signature, prefix) && len(signature) > len(prefix) {
			return strings.TrimPrefix(signature, prefix), mode == "rw", nil
		}
	}
	return "", false, errors.New("geçersiz klasör erişimi imzası")
}

// grantPath is the only approval-to-filesystem handoff, including Resume.
func (g *Gate) grantPath(req Request, decision Decision) error {
	if req.Tool != "fs_access" {
		return nil
	}
	if g.pathAccess == nil {
		return errors.New("klasör erişimi bu oturumda yapılandırılmamış")
	}
	root, write, err := pathSignature(req)
	if err != nil {
		return err
	}
	if decision == DecisionOnce {
		return g.pathAccess.GrantCallRoot(root, write, req.ID)
	}
	return g.pathAccess.GrantRoot(root, write)
}
func (g *Gate) allowOutcome(req Request, decision Decision) Outcome {
	if err := g.grantPath(req, decision); err != nil {
		return Outcome{Decision: DecisionDeny, Request: req, Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s", err)}
	}
	return Outcome{Allowed: true, Decision: decision, Request: req}
}

// CallContext is used identically by native execution and MCP dispatch. A
// once grant never enters the Workdir's shared readable/writable roots.
func (g *Gate) CallContext(ctx context.Context, id string) (context.Context, func()) {
	if g.pathAccess == nil {
		return ctx, func() {}
	}
	return g.pathAccess.CallContext(ctx, id)
}
func (g *Gate) hasPermission(signature string) bool {
	if g.hasPermissionAs(signature) {
		return true
	}
	// A shared-layer Memory write is also covered by a grant stored before
	// the layers (Memory:write:MEMORY); no other layer is (H4.1b).
	if legacy := memoryLegacySignature(signature); legacy != "" {
		return g.hasPermissionAs(legacy)
	}
	return false
}

func (g *Gate) hasPermissionAs(signature string) bool {
	if canonical := tools.CanonicalSignature(signature); g.preApproved[canonical] || g.session[canonical] {
		return true
	}
	if g.pathSessions != nil && g.pathSessions.allows(g.pathSessionKey, signature) {
		return true
	}
	return g.allowlist != nil && g.allowlist.Allows(g.agentID, signature)
}
