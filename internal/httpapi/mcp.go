package httpapi

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
)

// bridgeSessions keeps one MCP server per bridge session.
//
// Per session rather than per request, because a session grant has to mean
// something: approving `bash:go test` once must cover the rest of that CLI's
// run, and a gate rebuilt on every JSON-RPC message would forget the answer
// between the question and the next command.
//
// The session id is caller-chosen, so the map is bounded two ways: a session
// idle for longer than idleTTL is dropped, and past max sessions the least
// recently used idle one makes room. A session that is busy - a request in
// flight (a bridge approval parks inside its HTTP request), a turn running
// under its id, or an approval parked on the broker - is never dropped; when
// every slot is busy a new session is refused instead of evicting live work.
// Dropping the entry is the whole release: the gate and registry it holds
// own no goroutine, file or connection.
type bridgeSessions struct {
	mu      sync.Mutex
	by      map[string]*bridgeSession
	now     func() time.Time
	idleTTL time.Duration
	max     int
	// busy reports work under a session id that this map cannot see from its
	// own requests. Nil means none.
	busy func(sessionID string) bool
}

type bridgeSession struct {
	handler http.Handler
	workDir string
	agentID string
	// owner is the paired device that opened the session (deviceOwner), empty
	// for the owner's own clients. Another identity cannot reuse the id.
	owner    string
	lastUsed time.Time
	inFlight int
}

const (
	bridgeSessionIdleTTL = 2 * time.Hour
	maxBridgeSessions    = 256
)

var (
	errBridgeSessionsFull   = errors.New("köprü oturum sınırı dolu ve tüm oturumlar etkin - daha sonra tekrar dene")
	errBridgeSessionForeign = errors.New("bu köprü oturumu başka bir kimliğe ait")
)

func newBridgeSessions() *bridgeSessions {
	return &bridgeSessions{
		by:      make(map[string]*bridgeSession),
		now:     time.Now,
		idleTTL: bridgeSessionIdleTTL,
		max:     maxBridgeSessions,
	}
}

// evictableLocked reports whether s may be dropped right now.
func (b *bridgeSessions) evictableLocked(id string, s *bridgeSession) bool {
	return s.inFlight == 0 && (b.busy == nil || !b.busy(id))
}

func (b *bridgeSessions) expiredLocked(s *bridgeSession, now time.Time) bool {
	return b.idleTTL > 0 && now.Sub(s.lastUsed) >= b.idleTTL
}

// makeRoomLocked drops expired idle sessions and, if the map is still full,
// the least recently used idle one.
func (b *bridgeSessions) makeRoomLocked(now time.Time) error {
	for id, s := range b.by {
		if b.expiredLocked(s, now) && b.evictableLocked(id, s) {
			delete(b.by, id)
		}
	}
	if b.max <= 0 || len(b.by) < b.max {
		return nil
	}
	oldestID := ""
	var oldest *bridgeSession
	for id, s := range b.by {
		if !b.evictableLocked(id, s) {
			continue
		}
		if oldest == nil || s.lastUsed.Before(oldest.lastUsed) {
			oldestID, oldest = id, s
		}
	}
	if oldest == nil {
		return errBridgeSessionsFull
	}
	delete(b.by, oldestID)
	return nil
}

// acquire returns the session's server, building it on first use, and marks
// it in flight until release is called.
//
// A session that comes back with a different workdir is refused rather than
// rebuilt: the permissions already granted were granted against one root, and
// silently moving that root would run an approved call somewhere the user
// never approved. The same holds for its agent id and its owner.
func (b *bridgeSessions) acquire(deps *engine.Deps, sessionID, workDir, agentID, owner string) (*bridgeSession, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	if existing, ok := b.by[sessionID]; ok {
		if b.expiredLocked(existing, now) && b.evictableLocked(sessionID, existing) {
			// Expired: forget it, grants included, and build a fresh one.
			// The user sees the next command ask for approval again, so the
			// reset leaves a trace here rather than happening silently.
			delete(b.by, sessionID)
			log.Printf("httpapi: köprü oturumu %q %s boşta kaldı; oturum izinleri sıfırlanarak yeniden kuruluyor",
				shortBridgeSessionID(sessionID), now.Sub(existing.lastUsed).Round(time.Minute))
		} else {
			if existing.owner != owner {
				return nil, nil, errBridgeSessionForeign
			}
			if existing.workDir != workDir {
				return nil, nil, fmt.Errorf(
					"oturum %s zaten %s kökünde açık - aynı oturum başka bir kökte sürdürülemez",
					sessionID, existing.workDir)
			}
			if existing.agentID != agentID {
				return nil, nil, fmt.Errorf(
					"oturum %s zaten %q ajan kimliğiyle açık - aynı oturum başka bir kimlikle sürdürülemez",
					sessionID, existing.agentID)
			}
			return existing, b.markInFlightLocked(existing, now), nil
		}
	}

	if err := b.makeRoomLocked(now); err != nil {
		return nil, nil, err
	}

	// agentID is optional (Amadeus#21 R3): a bridge caller that never sends
	// it simply does not get room tools - engine.BuildBridge already degrades
	// that way, the same as an unconfigured memory store. When it is sent,
	// OA-03 Faz C also needs that agent's own FilesystemAccess policy applied
	// to this raw MCP session, the same as every other bridge entry point.
	// Checkpoints (H2.5b): this Build serves the session for as long as it
	// lives (up to idleTTL idle), and a raw MCP client never says where one
	// of its turns ends, so every Write/Edit of the session lands in ONE
	// record, marked ScopeSession: undoing it undoes the whole session's
	// file changes, not one turn's. The record belongs to the session's
	// opener (owner), like the session itself.
	//
	// Who comes this way: `amadeus mcp-serve` (cmd/amadeus/mcpserve.go, the
	// stdio relay for a CLI that only speaks stdio) and any MCP client
	// pointed at the gateway's /v1/mcp by hand (`claude --mcp-config` with
	// the gateway URL). The gateway's own chat stream bridge
	// (startHarnessBridge, one loopback server per CLI turn) and `amadeus
	// chat`'s bridge (cmd/amadeus/bridge.go, its own loopback server) do NOT
	// come here and keep one record per turn.
	// Memory (H4.1b): the shared layer alone. The agent id here is the
	// client's own claim and the session has no project; an agent's or a
	// project's layer is not this endpoint's to write.
	// Environment file reads (K4 fix 2): for the same reason the gate never
	// learns where a turn ends, so an approved .env read is not remembered
	// (TurnBoundaryUnknown): each read asks, rather than one turn's approval
	// holding for the session's life.
	req := engine.Request{SessionID: sessionID, AgentID: agentID, WorkDir: workDir,
		CheckpointScope: checkpoint.ScopeSession, CheckpointOwner: &owner, MemorySharedOnly: true,
		TurnBoundaryUnknown: true}
	if agentID != "" && deps.Agents != nil {
		if agent, ok := deps.Agents.Resolve(agentID); ok {
			req.FilesystemAccess = agent.FilesystemAccess
		}
	}
	bridge, err := deps.BuildBridge(req)
	if err != nil {
		return nil, nil, err
	}
	server, err := mcpserver.New(bridge.Registry,
		mcpserver.WithGate(bridge.Gate),
		mcpserver.WithSessionID(sessionID))
	if err != nil {
		return nil, nil, err
	}

	sess := &bridgeSession{handler: server.HTTPHandler(), workDir: bridge.WorkDir, agentID: agentID, owner: owner}
	b.by[sessionID] = sess
	return sess, b.markInFlightLocked(sess, now), nil
}

// shortBridgeSessionID keeps a log line traceable without writing the full
// caller-chosen id: the id is what addresses the session's grants.
func shortBridgeSessionID(id string) string {
	const keep = 8
	if r := []rune(id); len(r) > keep {
		return string(r[:keep]) + "…"
	}
	return id
}

func (b *bridgeSessions) markInFlightLocked(s *bridgeSession, now time.Time) func() {
	s.inFlight++
	s.lastUsed = now
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			s.inFlight--
			// Idle time counts from the end of the last request, so a long
			// approval wait does not expire the session the moment it ends.
			s.lastUsed = b.now()
		})
	}
}

func (b *bridgeSessions) len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.by)
}

// handleMCP serves the bridge engine's tool endpoint (Amadeus#20).
//
// This is the other half of "tek araç seti, iki motor": a CLI that owns its
// own loop - Claude on a Pro subscription, whose API path is closed to
// tool-use - reaches Amadeus's tools through here. Same registry, same
// approval gate, same allowlist as the native engine, which is what makes one
// decision cover both engines instead of two permission models drifting apart.
//
// session and workdir arrive as query parameters. That is the same trust level
// POST /v1/harness/stream already operates at (it takes its workdir from the
// caller too), and the transport carries nowhere else to put them.
func handleMCP(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if deps == nil || deps.Engine == nil || deps.Bridges == nil {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}

	sessionID := req.URL.Query().Get("session")
	if sessionID == "" {
		// Required rather than generated: without it every message would be a
		// new session, so no session grant could ever apply to the next call.
		writeError(w, http.StatusBadRequest, "session sorgu parametresi zorunlu")
		return
	}

	workDir := req.URL.Query().Get("workdir")
	if workDir == "" {
		writeError(w, http.StatusBadRequest, "workdir sorgu parametresi zorunlu")
		return
	}
	workDir, err := validateWorkdir(workDir, allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Canonicalized before it is compared against the session's stored root,
	// using the same primitive the tools themselves are confined by. Comparing
	// the raw strings broke every session on its second message on macOS,
	// where /var is a symlink to /private/var: the stored root came back
	// resolved and the incoming one did not, so an unchanged workdir looked
	// like a move (caught by TestMCPHandshakeAndToolListing).
	wd, err := tools.NewWorkdir(workDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Optional: a CLI-driven agent (Claude Code, Codex) that wants Amadeus#21
	// room tools sends its own agent_id; older callers that never send one
	// keep working exactly as before, just without InviteAgent/SendMessage.
	agentID := req.URL.Query().Get("agent_id")

	// The session belongs to whoever opened it. Device identity comes from
	// the server proxy (deviceOwner); without this a paired device could
	// pick another client's session id and inherit its grants.
	owner, err := deviceOwner(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	sess, release, err := deps.Bridges.acquire(deps.Engine, sessionID, wd.Root(), agentID, owner)
	if err != nil {
		switch {
		case errors.Is(err, errBridgeSessionForeign):
			writeError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, errBridgeSessionsFull):
			writeError(w, http.StatusServiceUnavailable, err.Error())
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	defer release()
	sess.handler.ServeHTTP(w, req)
}
