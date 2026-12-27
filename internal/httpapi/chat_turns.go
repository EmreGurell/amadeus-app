package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/turnregistry"
)

// awaitingApproval says how many permissions a turn is blocked on and which
// kinds of tool asked. It never carries a command, path, input or summary:
// this listing is open to paired devices, and the detail stays on the approval
// card itself.
//
// Since and IDs are there for whoever decides that a request has waited long
// enough for someone to be told (PUSH-1): Since is when the oldest request
// still open was raised, IDs the open requests' approval ids - the address
// their cards already carry (approval_request's approval_id) - in the order
// they were raised, at most maxListedApprovalIDs of them; Count stays the
// real number. Both are left out when nothing is waiting.
type awaitingApproval struct {
	Count int        `json:"count"`
	Kinds []string   `json:"kinds"`
	Since *time.Time `json:"since,omitempty"`
	IDs   []string   `json:"ids,omitempty"`
}

// maxListedApprovalIDs bounds awaitingApproval.IDs: a turn blocked on more
// requests than this lists the oldest ones.
const maxListedApprovalIDs = 16

type chatTurnListing struct {
	turnregistry.Info
	AwaitingApproval awaitingApproval `json:"awaiting_approval"`
	// Watchers is how many clients are reading the turn's events right now
	// (turnregistry.Watched). Always written, 0 included: 0 is "nobody", not
	// "unknown".
	Watchers int `json:"watchers"`
}

// Native tool names are PascalCase since H1.2 (Bash, Write); external MCP
// aliases stay snake_case (ext_...). Both are identifier-only labels.
var safeToolKind = regexp.MustCompile(`^[A-Za-z][A-Za-z_]{0,31}$`)

// approvalKind reduces a pending request to a label that is safe to list.
func approvalKind(req approval.Request) string {
	switch {
	case req.Tool == approval.ToolExitPlanMode:
		return "plan"
	case approval.IsQuestion(req):
		return approvalKindQuestion
	case approval.IsPluginInstall(req):
		return approvalKindPluginInstall
	case req.External:
		return "external"
	case safeToolKind.MatchString(req.Tool):
		// A request restored from before H1.2 still says "bash".
		return tools.CanonicalToolName(req.Tool)
	}
	return "other"
}

func listChatTurns(registry *turnregistry.Registry, broker *approval.Broker) []chatTurnListing {
	turns := registry.ListWatched()
	// A turn lists only the requests it raised itself and showed on its own
	// stream (PendingRequest.TurnID: approval.AttachTurn, approval.WithTurn),
	// never every request of its session: another run given the same session
	// id, or a request no stream showed, belongs to no turn here. Pending is
	// oldest first, so each turn's requests keep that order.
	waiting := map[string][]approval.PendingRequest{}
	if broker != nil {
		for _, p := range broker.Pending() {
			if p.TurnID != "" && p.SessionID != "" {
				waiting[p.TurnID] = append(waiting[p.TurnID], p)
			}
		}
	}
	out := make([]chatTurnListing, 0, len(turns))
	for _, turn := range turns {
		info := turn.Info
		item := chatTurnListing{Info: info, AwaitingApproval: awaitingApproval{Kinds: []string{}}, Watchers: turn.Watchers}
		// A finished turn cannot be waiting on anyone.
		if info.State == "running" {
			seen := map[string]bool{}
			for _, p := range waiting[info.TurnID] {
				if p.SessionID != info.SessionID {
					continue
				}
				if item.AwaitingApproval.Count == 0 {
					since := p.Since.UTC()
					item.AwaitingApproval.Since = &since
				}
				item.AwaitingApproval.Count++
				if len(item.AwaitingApproval.IDs) < maxListedApprovalIDs {
					item.AwaitingApproval.IDs = append(item.AwaitingApproval.IDs, p.ID)
				}
				if kind := approvalKind(p.Request); !seen[kind] {
					seen[kind] = true
					item.AwaitingApproval.Kinds = append(item.AwaitingApproval.Kinds, kind)
				}
			}
			sort.Strings(item.AwaitingApproval.Kinds)
		}
		out = append(out, item)
	}
	return out
}

func handleChatTurns(w http.ResponseWriter, req *http.Request, registry *turnregistry.Registry, broker *approval.Broker) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	writeJSON(w, http.StatusOK, listChatTurns(registry, broker))
}
func handleChatTurn(w http.ResponseWriter, req *http.Request, registry *turnregistry.Registry, inputs *chatTurnInputs) {
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/v1/chat/turns/"), "/")
	if len(parts) != 2 {
		writeError(w, http.StatusNotFound, "unknown turn endpoint")
		return
	}
	id, action := parts[0], parts[1]
	switch action {
	case "events":
		if req.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
			return
		}
		var after uint64
		if raw := req.URL.Query().Get("after"); raw != "" {
			var err error
			after, err = strconv.ParseUint(raw, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "after must be an unsigned sequence number")
				return
			}
		}
		if _, ok := w.(http.Flusher); !ok {
			writeError(w, http.StatusInternalServerError, "streaming unsupported by this response writer")
			return
		}
		sub, ok := registry.Subscribe(id)
		if !ok {
			writeError(w, http.StatusNotFound, "unknown or expired turn")
			return
		}
		defer sub.Close()
		w.Header().Set("X-Amadeus-Turn-Id", id)
		streamTurnEvents(w, req, sub, after)
	case "input":
		handleChatTurnInput(w, req, inputs, id)
	case "cancel", "ack":
		if req.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
			return
		}
		if action == "cancel" {
			if !registry.Cancel(id) {
				writeError(w, http.StatusNotFound, "unknown or expired turn")
				return
			}
		} else {
			found, finished := registry.Ack(id)
			if !found {
				writeError(w, http.StatusNotFound, "unknown or expired turn")
				return
			}
			if !finished {
				writeError(w, http.StatusConflict, "turn is still running")
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusNotFound, "unknown turn endpoint")
	}
}

func streamTurnEvents(w http.ResponseWriter, req *http.Request, sub *turnregistry.Subscription, after uint64) {
	started := false
	enc := json.NewEncoder(w)
	for {
		if req.Context().Err() != nil {
			return
		}
		events, finished, err, changed := sub.Read(after)
		if errors.Is(err, turnregistry.ErrCursorExpired) {
			if !started {
				writeError(w, http.StatusGone, err.Error())
			}
			return
		}
		for _, ev := range events {
			if req.Context().Err() != nil {
				return
			}
			if !started {
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(http.StatusOK)
				started = true
			}
			if enc.Encode(ev) != nil {
				return
			}
			if http.NewResponseController(w).Flush() != nil {
				return
			}
			sub.Received(ev.Seq)
			after = ev.Seq
		}
		if len(events) > 0 {
			continue
		}
		if finished {
			if !started && after == 0 && err != nil {
				writeChatStreamError(w, err)
			} else if !started {
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(http.StatusOK)
			}
			return
		}
		select {
		case <-req.Context().Done():
			return
		case <-changed:
		}
	}
}

func harnessBroker(deps *HarnessDeps) *approval.Broker {
	if deps == nil {
		return nil
	}
	return deps.Broker
}
