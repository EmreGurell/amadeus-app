package httpapi

import (
	"net/http"
	"slices"
	"time"

	"amadeus/internal/harness/tools"
)

type allowlistEntryView struct {
	// AgentID is empty for a pre-OA-06 entry that applies to every agent.
	AgentID   string    `json:"agent_id"`
	Signature string    `json:"signature"`
	Summary   string    `json:"summary,omitempty"`
	GrantedAt time.Time `json:"granted_at"`
}

// handleHarnessAllowlist lists and revokes the standing "always allow"
// permissions the approval gate persists (harness/allowlist.json).
//
//	GET    ?agent_id=X                -> X's own entries plus the global ones
//	DELETE ?agent_id=X&signature=S    -> revokes X's entry; an empty agent_id
//	                                     revokes the global (pre-OA-06) entry
//
// Revoking never touches another agent's entry: the key is the exact
// (agent_id, signature) pair, the same one the gate matches on. Session grants
// are keyed by signature only, so every session loses that signature and asks
// again - the conservative direction.
func handleHarnessAllowlist(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, chatSessions *ChatStreamSessions) {
	if deps == nil || deps.Engine == nil || deps.Engine.Allowlist == nil {
		writeError(w, http.StatusServiceUnavailable, "kalıcı izin listesi yapılandırılmamış")
		return
	}
	allowlist := deps.Engine.Allowlist
	query := req.URL.Query()

	switch req.Method {
	case http.MethodGet:
		agentID := query.Get("agent_id")
		if agentID == "" {
			writeError(w, http.StatusBadRequest, "agent_id is required")
			return
		}
		entries := []allowlistEntryView{}
		for _, entry := range allowlist.List() {
			if entry.AgentID != agentID && entry.AgentID != "" {
				continue
			}
			entries = append(entries, allowlistEntryView{
				AgentID: entry.AgentID, Signature: entry.Signature, Summary: entry.Summary, GrantedAt: entry.GrantedAt,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})

	case http.MethodDelete:
		if !query.Has("agent_id") {
			writeError(w, http.StatusBadRequest, "agent_id is required (empty revokes a global entry)")
			return
		}
		agentID, signature := query.Get("agent_id"), query.Get("signature")
		if signature == "" {
			writeError(w, http.StatusBadRequest, "signature is required")
			return
		}
		found := false
		for _, entry := range allowlist.List() {
			if entry.AgentID == agentID && entry.Signature == signature {
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusNotFound, "bu izin kayıtlı değil")
			return
		}
		if err := allowlist.Revoke(agentID, signature); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		// "Always" also left a copy in the session grants of whoever used it;
		// revoking only the file would leave that session unprompted.
		// Session grants are stored under the current tool name even when the
		// file entry is spelled the pre-H1.2 way, so forget both spellings.
		for _, spelling := range grantSpellings(signature) {
			deps.forgetSessionGrant(spelling)
			if chatSessions != nil {
				chatSessions.forgetGrant(spelling)
			}
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET and DELETE are supported")
	}
}

// grantSpellings returns signature plus its current and legacy tool-name
// spellings, without duplicates.
func grantSpellings(signature string) []string {
	out := []string{signature}
	for _, alt := range []string{tools.CanonicalSignature(signature), tools.LegacySignature(signature)} {
		if alt != "" && !slices.Contains(out, alt) {
			out = append(out, alt)
		}
	}
	return out
}
