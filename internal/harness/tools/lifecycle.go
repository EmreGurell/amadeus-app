package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/roomstate"
	"amadeus/internal/harness/sessionlog"
)

// The sub-agent lifecycle tools (H6.1b+c): ListAgents, InterruptAgent,
// CloseAgent and ResumeAgent. They are the inviting side's, registered next to
// InviteAgent and WaitAgent and refused to a session invited into someone
// else's sub-agent room (one level only).

const (
	// maxListedAgents bounds one ListAgents answer.
	maxListedAgents = 50
	// maxResumeMessage bounds the optional ResumeAgent message, in characters.
	maxResumeMessage = 4000
	// resumeTaskRunes bounds the task restated in a resume message.
	resumeTaskRunes = 2000
	// maxResumeReplays bounds the remembered answers of finished ResumeAgent calls.
	maxResumeReplays = 256
	// ResumeDefaultMessage is what a resumed agent is told when the caller gave no message.
	ResumeDefaultMessage = "Continue from where you stopped."
)

// Agent states ListAgents (and InterruptAgent) report.
const (
	AgentRunning          = "running"
	AgentQueued           = "queued"
	AgentAwaitingApproval = "awaiting_approval"
	AgentIdle             = "idle"
	AgentInterrupted      = "interrupted"
	AgentFailed           = "failed"
	AgentClosed           = "closed"
)

// AgentControl is the gateway side of InterruptAgent and CloseAgent: the part
// that knows about running turns, the queue and approval cards.
type AgentControl interface {
	// StopSession stops what runs in the session (also a turn parked on a
	// permission card), drops every turn queued for it and closes the result it
	// still owes as interrupted. It returns once the session is idle or a bound
	// has passed. It reports whether anything was running or queued.
	StopSession(ctx context.Context, sessionID string) (stopped bool, err error)
}

// WorkspaceRemover is the part of an AgentControl that can clean up an isolated
// worker's worktree (H6.2b). CloseAgent asks it once the worker has stopped.
type WorkspaceRemover interface {
	RemoveWorkspace(ctx context.Context, roomID, agentID string) RemoveOutcome
}

// closedWorkspace is the workspace object CloseAgent adds for a worker that has a
// worktree: whether it was removed, and if not why and which branch holds the work.
type closedWorkspace struct {
	Removed    bool   `json:"removed"`
	KeptReason string `json:"kept_reason,omitempty"`
	Branch     string `json:"branch"`
}

// lifecycle is what the four tools share: who calls and where.
type lifecycle struct {
	store     *room.Store
	events    *sessionlog.Store
	agentID   string
	sessionID string
}

// refuseSubagentGuestFor is refuseSubagentGuest for a tool that is not
// InviteAgent: what names the thing the guest may not do.
func refuseSubagentGuestFor(ctx context.Context, store *room.Store, sessionID, what string) (Result, bool) {
	res, refused := refuseSubagentGuest(ctx, store, sessionID)
	if refused {
		res.Output = strings.Replace(res.Output, "sub-agents cannot invite agents", "sub-agents cannot "+what, 1)
	}
	return res, refused
}

// room resolves the room a call names. A room that is not this session's own
// looks exactly like one that does not exist. manage is for the tools that
// change something: they are the owner's; ListAgents is open to every member of
// a group room.
func (l lifecycle) room(ctx context.Context, roomID string, manage bool, what string) (room.Room, Result, bool) {
	if res, refused := refuseSubagentGuestFor(ctx, l.store, l.sessionID, what); refused {
		return room.Room{}, res, false
	}
	notFound := Fail(ClassNotFound, "no such room: %s", roomID)
	own, found, err := l.store.RoomForSession(ctx, l.sessionID)
	if err != nil {
		return room.Room{}, Fail(ClassInvalidInput, "could not look up the room: %v", err), false
	}
	if !found || own != roomID {
		return room.Room{}, notFound, false
	}
	rm, err := l.store.Get(ctx, roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		return room.Room{}, notFound, false
	}
	if err != nil {
		return room.Room{}, Fail(ClassInvalidInput, "could not read the room: %v", err), false
	}
	switch {
	case rm.Kind == room.KindSubagent && rm.CreatedByAgentID != l.agentID:
		return room.Room{}, notFound, false
	case manage && rm.CreatedByAgentID != l.agentID:
		return room.Room{}, Fail(ClassDenied, "only the agent that opened a group room can %s", what), false
	}
	return rm, Result{}, true
}

// target resolves the agent a managing call names: a member of the room other
// than the caller, running in its own room session.
func (l lifecycle) target(ctx context.Context, rm room.Room, agentID, what string) (room.Participant, Result, bool) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return room.Participant{}, Fail(ClassInvalidInput, "agent_id is required"), false
	}
	if agentID == l.agentID {
		return room.Participant{}, Fail(ClassInvalidInput, "you cannot %s yourself", what), false
	}
	if l.store.AgentHidden(agentID) {
		return room.Participant{}, Fail(ClassNotFound, "no such agent in this room: %s", agentID), false
	}
	participants, err := l.store.Participants(ctx, rm.ID)
	if err != nil {
		return room.Participant{}, Fail(ClassInvalidInput, "could not read the room's agents: %v", err), false
	}
	for _, p := range participants {
		if p.AgentID != agentID {
			continue
		}
		if p.SessionID != room.SessionIDFor(rm.ID, p.AgentID) {
			return room.Participant{}, Fail(ClassInvalidInput, "%s is not a sub-agent session of this room and cannot be %s", agentID, what), false
		}
		return p, Result{}, true
	}
	return room.Participant{}, Fail(ClassNotFound, "no such agent in this room: %s", agentID), false
}

type agentSnapshot struct {
	participant  room.Participant
	status       string
	resultStatus *string
	turns        int
	lastActivity time.Time
	lastMessage  string
	// task is what the agent was last invited to do.
	task string
}

// snapshots is every participant's state now, newest joined first.
func (l lifecycle) snapshots(ctx context.Context, rm room.Room) ([]agentSnapshot, error) {
	participants, err := l.store.Participants(ctx, rm.ID)
	if err != nil {
		return nil, err
	}
	summaries, err := l.store.AgentSummaries(ctx, rm.ID)
	if err != nil {
		return nil, err
	}
	rows, err := l.store.ResultsFor(ctx, rm.ID)
	if err != nil {
		return nil, err
	}
	results := make(map[string]string, len(rows))
	for _, row := range rows {
		results[row.AgentID] = row.Status
	}
	views, err := roomstate.Participants(ctx, l.events, participants, summaries, "")
	if err != nil {
		return nil, err
	}
	out := make([]agentSnapshot, 0, len(views))
	for i, view := range views {
		snap := agentSnapshot{participant: participants[i], lastMessage: view.LastMessage, task: summaries[view.AgentID].Task}
		projectionStatus := ""
		if l.events != nil {
			projection, err := l.events.ReadProjection(ctx, view.SessionID)
			if err != nil && !errors.Is(err, sessionlog.ErrNotFound) {
				return nil, err
			}
			if err == nil {
				snap.turns, projectionStatus = projection.Turns, projection.Status
			}
		}
		snap.status = agentState(rm, view, projectionStatus)
		if status, ok := results[view.AgentID]; ok {
			snap.resultStatus = &status
		}
		if view.LastActivityAt != nil {
			snap.lastActivity = *view.LastActivityAt
		}
		out = append(out, snap)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].participant.JoinedAt.After(out[j].participant.JoinedAt)
	})
	return out, nil
}

// snapshot is one agent's state now.
func (l lifecycle) snapshot(ctx context.Context, rm room.Room, agentID string) (agentSnapshot, error) {
	all, err := l.snapshots(ctx, rm)
	if err != nil {
		return agentSnapshot{}, err
	}
	for _, s := range all {
		if s.participant.AgentID == agentID {
			return s, nil
		}
	}
	return agentSnapshot{}, room.ErrNotAParticipant
}

// agentState folds the room projection into one word. Order matters: a queued
// resume turn still has the failed or interrupted turn before it as its last
// outcome, and that must not hide that something is about to run.
func agentState(rm room.Room, view roomstate.Participant, projectionStatus string) string {
	switch {
	case rm.Status != room.StatusOpen || view.LeftAt != nil:
		return AgentClosed
	case view.AwaitingApproval:
		return AgentAwaitingApproval
	case view.State == "working" && view.ActiveTurnID == "" && len(view.Queued) > 0:
		// A command waits in the inbox and no turn has started: roomstate counts
		// a queued command as work, but nothing runs yet.
		return AgentQueued
	case view.State == "working":
		return AgentRunning
	case len(view.Queued) > 0:
		return AgentQueued
	case view.State == "failed":
		return AgentFailed
	case projectionStatus == "interrupted":
		return AgentInterrupted
	}
	return AgentIdle
}

// AgentStatus is the state ListAgents and InterruptAgent report for one agent
// of rm, for callers outside a tool call (the phone's stop endpoint).
func AgentStatus(ctx context.Context, store *room.Store, events *sessionlog.Store, rm room.Room, agentID string) (string, error) {
	snap, err := (lifecycle{store: store, events: events}).snapshot(ctx, rm, agentID)
	if err != nil {
		return "", err
	}
	return snap.status, nil
}

// jsonOut marshals v without escaping <, > and &: the text is read by a model.
func jsonOut(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n")
}

// --- ListAgents ---

type listAgentsTool struct {
	lifecycle
	// worktrees adds the merge sentence to the description.
	worktrees bool
	// shared adds the tasks field and its sentence (the shared board is on).
	shared bool
}

// NewListAgents builds ListAgents for the session sessionID of agent agentID.
func NewListAgents(store *room.Store, events *sessionlog.Store, agentID, sessionID string) Tool {
	return &listAgentsTool{lifecycle: lifecycle{store: store, events: events, agentID: agentID, sessionID: sessionID}}
}

func (t *listAgentsTool) Name() string { return ToolListAgents }

// ReadOnly implements ReadOnlyTool.
func (t *listAgentsTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool: it only reads the room and session stores.
func (t *listAgentsTool) ParallelSafe() bool { return true }

func (t *listAgentsTool) Schema() Schema {
	description := listAgentsDescription
	if t.worktrees {
		description += workerWorktreeSentence
	}
	if t.shared {
		description += sharedTasksSentence
	}
	return Schema{
		Name:        ToolListAgents,
		Description: description,
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "room_id": {"type": "string", "description": "Optional. The room id InviteAgent returned; by default your own room"}
  },
  "additionalProperties": false
}`),
	}
}

const listAgentsDescription = "List the agents in your room (the ones you invited). Returns JSON " +
	`{"agents":[{"room_id","agent_id","status","result_status","turns","last_activity_s","last_message"}],"truncated":bool}, newest first, at most 50. ` +
	"status is running, queued, awaiting_approval, idle, interrupted, failed or closed; " +
	"result_status is the state of the result you asked for with result_schema (pending, ok, failed, interrupted, closed) or null."

type listedAgent struct {
	RoomID       string  `json:"room_id"`
	AgentID      string  `json:"agent_id"`
	Status       string  `json:"status"`
	ResultStatus *string `json:"result_status"`
	Turns        int     `json:"turns"`
	LastActivity int     `json:"last_activity_s"`
	LastMessage  string  `json:"last_message"`
	// Workspace is the worktree of an agent invited with isolation "worktree".
	Workspace *workspaceView `json:"workspace,omitempty"`
	// Tasks are the agent's tasks of the chat's board (shared board only).
	Tasks *workerTasksView `json:"tasks,omitempty"`
}

type listedAgents struct {
	Agents    []listedAgent `json:"agents"`
	Truncated bool          `json:"truncated"`
}

func (t *listAgentsTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		RoomID string `json:"room_id"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	roomID := strings.TrimSpace(in.RoomID)
	if roomID == "" {
		// A session belongs to at most one room, so "all of mine" is that room.
		own, found, err := t.store.RoomForSession(ctx, t.sessionID)
		if err != nil {
			return Fail(ClassInvalidInput, "could not look up the room: %v", err)
		}
		if !found {
			if res, refused := refuseSubagentGuestFor(ctx, t.store, t.sessionID, "list agents"); refused {
				return res
			}
			return Ok(jsonOut(listedAgents{Agents: []listedAgent{}}))
		}
		roomID = own
	}
	rm, res, ok := t.room(ctx, roomID, false, "list agents")
	if !ok {
		return res
	}
	snaps, err := t.snapshots(ctx, rm)
	if err != nil {
		return Fail(ClassInvalidInput, "could not read the agents' state: %v", err)
	}
	now := time.Now()
	out := listedAgents{Agents: []listedAgent{}}
	for _, s := range snaps {
		if s.participant.AgentID == t.agentID || t.store.AgentHidden(s.participant.AgentID) {
			continue
		}
		if len(out.Agents) == maxListedAgents {
			out.Truncated = true
			break
		}
		idle := 0
		if !s.lastActivity.IsZero() {
			idle = max(0, int(now.Sub(s.lastActivity).Seconds()))
		}
		workerBusy := s.status == AgentRunning || s.status == AgentQueued || s.status == AgentAwaitingApproval
		view, err := workspaceReport(ctx, t.store, rm.ID, s.participant.AgentID, func(context.Context) bool { return workerBusy }, false)
		if err != nil {
			return Fail(ClassInvalidInput, "could not read the agents' workspaces: %v", err)
		}
		listed := listedAgent{
			RoomID: rm.ID, AgentID: s.participant.AgentID, Status: s.status, ResultStatus: s.resultStatus,
			Turns: s.turns, LastActivity: idle, LastMessage: cutRunes(s.lastMessage, 300), Workspace: view,
		}
		if t.shared {
			if listed.Tasks, err = workerTasksReport(ctx, t.store, rm.ID, s.participant.AgentID); err != nil {
				return Fail(ClassInvalidInput, "could not read the agents' tasks: %v", err)
			}
		}
		out.Agents = append(out.Agents, listed)
	}
	return Ok(jsonOut(out))
}

// cutRunes cuts s to at most n runes.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// --- InterruptAgent ---

type interruptAgentTool struct {
	lifecycle
	control AgentControl
}

// NewInterruptAgent builds InterruptAgent; control is the gateway's way to stop
// a session's turns.
func NewInterruptAgent(store *room.Store, events *sessionlog.Store, control AgentControl, agentID, sessionID string) Tool {
	return &interruptAgentTool{lifecycle: lifecycle{store: store, events: events, agentID: agentID, sessionID: sessionID}, control: control}
}

func (t *interruptAgentTool) Name() string { return ToolInterruptAgent }

func (t *interruptAgentTool) Schema() Schema {
	return Schema{
		Name: ToolInterruptAgent,
		Description: "Stop an agent you invited: cancels its running turn (also one waiting on a permission card) and drops the turns queued for it. " +
			`Returns {"interrupted":bool,"status"}; nothing running is not an error (interrupted false, status says what it is doing). ` +
			"A result it owed with result_schema is closed as interrupted. ResumeAgent continues it.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "room_id": {"type": "string", "description": "The room id InviteAgent returned"},
    "agent_id": {"type": "string", "description": "The invited agent to stop"}
  },
  "required": ["room_id", "agent_id"],
  "additionalProperties": false
}`),
	}
}

func (t *interruptAgentTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		RoomID  string `json:"room_id"`
		AgentID string `json:"agent_id"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.RoomID) == "" {
		return Fail(ClassInvalidInput, "room_id is required")
	}
	rm, res, ok := t.room(ctx, strings.TrimSpace(in.RoomID), true, "interrupt agents")
	if !ok {
		return res
	}
	target, res, ok := t.target(ctx, rm, in.AgentID, "interrupt")
	if !ok {
		return res
	}
	if t.control == nil {
		return Fail(ClassInvalidInput, "stopping agents is not available in this session")
	}
	unlock := LockAgentLifecycle()
	stopped, err := t.control.StopSession(ctx, target.SessionID)
	unlock()
	if err != nil {
		return Fail(ClassInvalidInput, "could not stop %s: %v", target.AgentID, err)
	}
	snap, err := t.snapshot(ctx, rm, target.AgentID)
	if err != nil {
		return Fail(ClassInvalidInput, "could not read the agent's state: %v", err)
	}
	return Ok(jsonOut(struct {
		Interrupted bool   `json:"interrupted"`
		Status      string `json:"status"`
	}{stopped, snap.status}))
}

// --- CloseAgent ---

type closeAgentTool struct {
	lifecycle
	control AgentControl
}

// NewCloseAgent builds CloseAgent.
func NewCloseAgent(store *room.Store, events *sessionlog.Store, control AgentControl, agentID, sessionID string) Tool {
	return &closeAgentTool{lifecycle: lifecycle{store: store, events: events, agentID: agentID, sessionID: sessionID}, control: control}
}

func (t *closeAgentTool) Name() string { return ToolCloseAgent }

func (t *closeAgentTool) Schema() Schema {
	return Schema{
		Name: ToolCloseAgent,
		Description: "Close an agent you invited: stops its turn, takes it out of the room and closes a result it still owed as closed (WaitAgent then reports closed). " +
			`Returns {"closed":true,"interrupted":bool}; closing twice is harmless. A closed agent cannot be resumed; invite it again for new work.`,
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "room_id": {"type": "string", "description": "The room id InviteAgent returned"},
    "agent_id": {"type": "string", "description": "The invited agent to close"}
  },
  "required": ["room_id", "agent_id"],
  "additionalProperties": false
}`),
	}
}

func (t *closeAgentTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		RoomID  string `json:"room_id"`
		AgentID string `json:"agent_id"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.RoomID) == "" {
		return Fail(ClassInvalidInput, "room_id is required")
	}
	rm, res, ok := t.room(ctx, strings.TrimSpace(in.RoomID), true, "close agents")
	if !ok {
		return res
	}
	target, res, ok := t.target(ctx, rm, in.AgentID, "close")
	if !ok {
		return res
	}
	// The worker's worktree is cleaned up when the work is merged and the tree
	// clean, kept otherwise; either way the answer says which, and the branch.
	closed := func(interrupted bool) Result {
		out := struct {
			Closed      bool             `json:"closed"`
			Interrupted bool             `json:"interrupted"`
			Workspace   *closedWorkspace `json:"workspace,omitempty"`
		}{Closed: true, Interrupted: interrupted}
		if remover, ok := t.control.(WorkspaceRemover); ok {
			if res := remover.RemoveWorkspace(ctx, rm.ID, target.AgentID); res.Found {
				out.Workspace = &closedWorkspace{Removed: res.Removed, KeptReason: res.KeptReason, Branch: res.Branch}
			}
		} else if w, found, err := t.store.WorkspaceFor(ctx, rm.ID, target.AgentID); err == nil && found {
			out.Workspace = &closedWorkspace{Removed: w.State == room.WorkspaceRemoved, Branch: w.Branch}
			if !out.Workspace.Removed {
				out.Workspace.KeptReason = "temizlik bu bağlamda yapılamadı"
			}
		}
		return Ok(jsonOut(out))
	}
	if target.LeftAt != nil {
		return closed(false)
	}
	// The result first: the turn that is stopped next would otherwise close it
	// as interrupted while it unwinds.
	if _, err := t.store.CloseResult(ctx, rm.ID, target.AgentID, room.ResultClosed, "closed by the agent that invited it", ""); err != nil && !errors.Is(err, room.ErrRoomClosed) {
		return Fail(ClassInvalidInput, "could not close the result of %s: %v", target.AgentID, err)
	}
	interrupted := false
	if t.control != nil {
		unlock := LockAgentLifecycle()
		stopped, err := t.control.StopSession(ctx, target.SessionID)
		unlock()
		if err != nil {
			return Fail(ClassInvalidInput, "could not stop %s: %v", target.AgentID, err)
		}
		interrupted = stopped
	}
	if rm.Status == room.StatusOpen {
		if _, err := t.store.Leave(ctx, rm.ID, target.AgentID, "closed by "+t.agentID); err != nil && !errors.Is(err, room.ErrNotAParticipant) {
			return Fail(ClassInvalidInput, "could not take %s out of the room: %v", target.AgentID, err)
		}
	}
	return closed(interrupted)
}

// --- ResumeAgent ---

type resumeAgentTool struct {
	lifecycle
	dispatcher RoomDispatcher
	agents     *agents.Table
	workDir    string
	// turnID is the durable turn this session is in; it scopes call ids, which
	// CLI transports number again in each turn.
	turnID string
	// shared hands a resumed agent back the tasks it gave back (the shared board
	// is on); nil: ResumeAgent is what it was.
	shared *SharedTasks
}

// NewResumeAgent builds ResumeAgent; the new turn goes through the same room
// dispatcher SendMessage uses.
func NewResumeAgent(store *room.Store, events *sessionlog.Store, dispatcher RoomDispatcher, agentsTable *agents.Table, agentID, sessionID, workDir string) Tool {
	return &resumeAgentTool{
		lifecycle:  lifecycle{store: store, events: events, agentID: agentID, sessionID: sessionID},
		dispatcher: dispatcher, agents: agentsTable, workDir: workDir,
	}
}

func (t *resumeAgentTool) Name() string { return ToolResumeAgent }

func (t *resumeAgentTool) Schema() Schema {
	return Schema{
		Name: ToolResumeAgent,
		Description: "Continue an agent whose turn was interrupted or failed: queues a new turn in its own session, with its conversation so far. " +
			"It does not pick up inside the tool call it was stopped in; it starts a fresh turn with the history of its completed turns (a stopped turn leaves none), and the task is restated. " +
			"A result it owed with result_schema becomes pending again for the same invite, with its corrections renewed. " +
			"Refused while the agent runs or is queued, after it returned a result (invite it again for new work) and when it is closed.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "room_id": {"type": "string", "description": "The room id InviteAgent returned"},
    "agent_id": {"type": "string", "description": "The invited agent to continue"},
    "message": {"type": "string", "maxLength": 4000, "description": "Optional. What to tell it; default: Continue from where you stopped."}
  },
  "required": ["room_id", "agent_id"],
  "additionalProperties": false
}`),
	}
}

// LockAgentLifecycle serialises stopping an agent with resuming one: without it
// a stop that lands between a resume's reopening of the result and the queueing
// of its turn finds nothing to stop, and the turn runs anyway.
func LockAgentLifecycle() (unlock func()) {
	resumeGate.mu.Lock()
	return resumeGate.mu.Unlock
}

// resumeGate makes a resume one step: the state check, the reopening of the
// result and the queueing of the turn happen under one lock, so two calls
// cannot both see a stopped agent. It also remembers the answer of each call id
// that succeeded, so a replay of the same tool call queues no second turn.
var resumeGate struct {
	mu      sync.Mutex
	replies map[string]Result
	order   []string
}

func rememberResume(key string, res Result) {
	if key == "" {
		return
	}
	if resumeGate.replies == nil {
		resumeGate.replies = make(map[string]Result)
	}
	resumeGate.replies[key] = res
	resumeGate.order = append(resumeGate.order, key)
	if len(resumeGate.order) > maxResumeReplays {
		delete(resumeGate.replies, resumeGate.order[0])
		resumeGate.order = resumeGate.order[1:]
	}
}

func (t *resumeAgentTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		RoomID  string `json:"room_id"`
		AgentID string `json:"agent_id"`
		Message string `json:"message"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.RoomID) == "" {
		return Fail(ClassInvalidInput, "room_id is required")
	}
	if utf8.RuneCountInString(in.Message) > maxResumeMessage {
		return Fail(ClassInvalidInput, "message is longer than %d characters", maxResumeMessage)
	}
	rm, res, ok := t.room(ctx, strings.TrimSpace(in.RoomID), true, "resume agents")
	if !ok {
		return res
	}
	resumeGate.mu.Lock()
	defer resumeGate.mu.Unlock()
	replayKey := ""
	// Without a turn a call id says nothing about which call it was: the state
	// check alone guards such a call.
	if id := ToolCallID(ctx); id != "" && t.turnID != "" {
		replayKey = fmt.Sprintf("%q:%q:%q:%q:%q", t.sessionID, t.turnID, rm.ID, strings.TrimSpace(in.AgentID), id)
		if prior, found := resumeGate.replies[replayKey]; found {
			return prior
		}
	}
	if rm.Kind != room.KindSubagent {
		return Fail(ClassInvalidInput, "ResumeAgent works in sub-agent rooms, not in group rooms: mention the member with SendMessage instead")
	}
	target, res, ok := t.target(ctx, rm, in.AgentID, "resume")
	if !ok {
		return res
	}
	if t.dispatcher == nil {
		return Fail(ClassInvalidInput, "resuming agents is not available in this session")
	}
	if rm.Status != room.StatusOpen {
		return Fail(ClassInvalidInput, "the room is closed; %s cannot be resumed", target.AgentID)
	}
	row, hasRow, err := t.store.ResultFor(ctx, rm.ID, target.AgentID)
	if err != nil {
		return Fail(ClassInvalidInput, "could not read the result state: %v", err)
	}
	if hasRow && row.Status == room.ResultOK {
		return Fail(ClassInvalidInput, "already returned; invite again for new work")
	}
	snap, err := t.snapshot(ctx, rm, target.AgentID)
	if err != nil {
		return Fail(ClassInvalidInput, "could not read the agent's state: %v", err)
	}
	if target.LeftAt != nil || snap.status == AgentClosed || (hasRow && row.Status == room.ResultClosed) {
		return Fail(ClassInvalidInput, "%s is closed; invite it again with InviteAgent for new work", target.AgentID)
	}
	switch snap.status {
	case AgentRunning, AgentQueued, AgentAwaitingApproval:
		return Fail(ClassInvalidInput, "%s is already running (%s)", target.AgentID, snap.status)
	}
	if hasRow && row.Status == room.ResultPending {
		return Fail(ClassInvalidInput, "the result of %s is still pending; wait for it with WaitAgent or stop the agent with InterruptAgent first", target.AgentID)
	}
	stopped := snap.status == AgentInterrupted || snap.status == AgentFailed ||
		(hasRow && (row.Status == room.ResultInterrupted || row.Status == room.ResultFailed))
	if !stopped {
		return Fail(ClassInvalidInput, "nothing to resume: %s is idle and was not interrupted or failed", target.AgentID)
	}
	// The result first: the new turn may return it at once.
	if hasRow {
		if _, err := t.store.ResumeResult(ctx, rm.ID, target.AgentID); err != nil {
			if errors.Is(err, room.ErrResultNotStopped) {
				return Fail(ClassInvalidInput, "%s is already running (resumed by another call)", target.AgentID)
			}
			return Fail(ClassInvalidInput, "could not reopen the result of %s: %v", target.AgentID, err)
		}
	}
	message := strings.TrimSpace(in.Message)
	if message == "" {
		message = ResumeDefaultMessage
	}
	// The tasks it gave back, if they are still free, are its again before it runs.
	var reassigned *room.ReassignOutcome
	if t.shared != nil {
		out, err := t.store.ReassignReleased(ctx, rm.ID, target.AgentID)
		if err != nil {
			if hasRow {
				_, _ = t.store.CloseResult(ctx, rm.ID, target.AgentID, room.ResultInterrupted, "resume failed: "+firstLineOf(err.Error()), row.Partial)
			}
			return Fail(ClassInvalidInput, "could not hand back the tasks of %s: %v", target.AgentID, err)
		}
		reassigned = &out
		if len(out.Assigned) > 0 {
			message += workerTaskBrief(out.Assignment.Tasks)
		}
	}
	// A turn that was stopped or failed leaves nothing in the saved conversation
	// (it is stored when a turn completes), so an agent whose first turn was the
	// stopped one would not know its task. Say it again.
	if snap.task != "" {
		message += "\n\n(Your task, in case the stopped turn left nothing of it in your history: " + cutRunes(snap.task, resumeTaskRunes) + ")"
	}
	posted, err := PostToRoomAndDispatchTurnWithAgents(ctx, t.store, t.dispatcher, nil, t.agents, rm.ID, t.agentID, rm.WorkDir, message, "", target.AgentID)
	if err == nil && len(posted.DispatchFailed) > 0 {
		err = fmt.Errorf("the turn could not be queued: %s", posted.DispatchErrors[target.AgentID])
	}
	if err != nil {
		if reassigned != nil && len(reassigned.Assigned) > 0 {
			_ = t.store.RevertAssignment(context.WithoutCancel(ctx), reassigned.Assignment)
		}
		if reassigned != nil {
			t.store.RestoreReleased(rm.ID, target.AgentID, *reassigned)
		}
		if hasRow {
			// Nothing is running for it: leave the result as it was.
			_, _ = t.store.CloseResult(ctx, rm.ID, target.AgentID, room.ResultInterrupted, "resume failed: "+firstLineOf(err.Error()), row.Partial)
		}
		return Fail(ClassInvalidInput, "could not resume %s: %v", target.AgentID, err)
	}
	text := fmt.Sprintf("%s resumed (room: %s).", target.AgentID, rm.ID)
	if hasRow {
		text += fmt.Sprintf(" Collect the result with WaitAgent (room_id %s, agent_id %s).", rm.ID, target.AgentID)
	}
	if reassigned != nil {
		text += t.reassignedText(ctx, rm, target.AgentID, *reassigned)
	}
	reply := Ok(text)
	rememberResume(replayKey, reply)
	return reply
}

// reassignedText says, in ResumeAgent's answer, which tasks went back to the
// agent, which are no longer free, or that the record of what it gave back is
// gone (a restart) and nothing was handed out.
func (t *resumeAgentTool) reassignedText(ctx context.Context, rm room.Room, agentID string, out room.ReassignOutcome) string {
	switch {
	case !out.Known:
		return " Bu işçinin geri bıraktığı kayıtlı bir görev yok, görev yeniden atanmadı. Görevi vardıysa (gateway yeniden başlamış olabilir) TaskList'e bak, gerekirse InviteAgent(task_ids) ile ata."
	case len(out.Assigned) == 0 && len(out.Skipped) == 0:
		return ""
	}
	text := ""
	if len(out.Assigned) > 0 {
		text += " Yeniden atanan görevler: " + idListText(out.Assigned) + "."
		t.shared.changed(ctx, t.store, out.Assignment.BoardID, fmt.Sprintf("Görevler yeniden atandı (%s): %s", agentID, idListText(out.Assigned)))
	}
	if len(out.Skipped) > 0 {
		text += " Artık boş olmadığı için atanmayanlar: " + idListText(out.Skipped) + "."
	}
	return text
}
