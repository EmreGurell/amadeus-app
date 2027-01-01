package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/resultschema"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/worktree"
)

// RoomConfig configures the room tool set NewFullRegistry registers when
// Store is non-nil - the same optional-dependency shape memStore/recaller
// already have (Amadeus#21 R3). AgentID/SessionID are this session's own
// identity, carried in from engine.Request the same way Workdir already is;
// Agents validates InviteAgent's targets against the real roster.
// MaxTurns/MaxCostUSD are the caps a room InviteAgent creates gets - already
// resolved to concrete positive numbers (engine.BuildBridge falls back to
// room.DefaultMaxTurns/DefaultMaxCostUSD when the gateway operator has not
// set -room-max-turns/-room-max-cost-usd, Amadeus#21 R4). RoomConfig itself
// carries no zero-means-default meaning, matching room.Store's own rule.
// PreApproved is this session's OWN currently-active grants (engine.Request.
// PreApproved) - InviteAgent's only use for OA-07 (below).
type RoomConfig struct {
	Store             *room.Store
	Events            *sessionlog.Store
	Dispatcher        RoomDispatcher
	Agents            *agents.Table
	BrandAccounts     *accounts.Table
	ResponderSelector RoomResponderSelector
	AgentID           string
	SessionID         string
	TurnID            string
	MaxTurns          int
	MaxCostUSD        float64
	PreApproved       []string
	// Origin is what a room InviteAgent opens keeps of where it was opened
	// from (room.OriginChat, room.OriginSession).
	Origin string
	// LaneYield frees this turn's worker lane while WaitAgent waits (nil: the
	// turn is not on a pooled lane, or the host does not pool).
	LaneYield func() (resume func())
	// SettleResult is WaitAgent's safety net: it finishes what the gateway left
	// open for a sub-agent's pending result (nil: none).
	SettleResult func(ctx context.Context, sessionID string)
	// NoSpawn is set for a session that was itself invited into a sub-agent
	// room: it gets neither InviteAgent nor WaitAgent, so a sub-agent cannot
	// open sub-agents of its own (H6.1a, one level only).
	NoSpawn bool
	// ResultSchema is the normalized schema this session owes a result for
	// (it was invited with a result_schema): only then ReturnResult is
	// registered, so every other session's tool list stays as it was.
	ResultSchema string
	// Control stops a sub-agent's turns for InterruptAgent and CloseAgent (nil:
	// those two tools answer that stopping is not available).
	Control AgentControl
	// WorkerWorktrees turns InviteAgent's isolation parameter on (the gateway's
	// -worker-worktrees switch). Nil: the tools are exactly what they were.
	WorkerWorktrees *WorkerWorktrees
	// SharedTasks turns the shared task board on for the chat's room tools
	// (H6.2c, the gateway's -shared-tasks): InviteAgent takes task_ids, WaitAgent
	// and ListAgents report each agent's tasks, ResumeAgent hands back what the
	// agent gave back. Set for the main chat only. Nil: the tools are exactly what
	// they were.
	SharedTasks *SharedTasks
}

// roomReplyInstruction is appended to every room-dispatch prompt (both
// InviteAgent's first turn and SendMessage's re-dispatch of a mention).
//
// Dogfood bulgusu (2026-09-15): a mentioned/invited agent's turn ran fine,
// produced a real, on-topic assistant response (real cost, real content),
// but that response never reached the room - the model just answered as
// plain text, the way any ordinary chat turn does, because nothing in the
// dispatch prompt told it a plain-text answer is invisible here. Verified
// live: three separate @amadeus turns each completed with a real reply in
// session_events, zero of them ever showed up in the room's own message
// list. InviteAgent's own first-turn prompt ("... seni bu odaya davet
// etti: <task>") happened to work in one observed case, probably because
// its own wording already implies a room - but that is inference, not a
// guarantee, and SendMessage's re-dispatch prompt (just "[author]
// message", no framing at all) had nothing to infer from. Both now say
// this explicitly instead of relying on the model to notice.
const roomReplyInstruction = "\n\n(Bu bir oda konuşması - burada yalnız değilsin. " +
	"Cevap vermek istiyorsan SendMessage aracını kullan; düz metin cevabın hiçbir " +
	"katılımcıya görünmez ve sessizce kaybolur.)"

// carriableRoomGrants is InviteAgent's own filter for OA-07 (2026-09-13
// audit, kabul #2: "which grants a newly invited agent inherits must be a
// defined security decision, never a blind copy to every room
// participant"). Bash signatures are excluded for the exact reason
// internal/httpapi's rememberSessionGrants already excludes them from its
// own same-agent, turn-to-turn carry: a signature is a command PREFIX, and
// prefix-matching cannot see command substitution hiding extra execution
// behind an allowed one (that carry's own doc comment, unchanged since Faz 8
// madde 1e). Handing a bash grant to a DIFFERENT agent - one the granter
// never ran alongside - is strictly riskier than the same-agent case that
// rule already refuses, so the same exclusion applies here, deliberately
// duplicated rather than shared: it is three lines, and internal/harness/
// tools cannot import internal/httpapi to reuse it (import direction is the
// other way).
func carriableRoomGrants(grants []string) []string {
	var out []string
	for _, g := range grants {
		if IsBashSignature(g) {
			continue
		}
		out = append(out, g)
	}
	return out
}

// RoomDispatcher schedules a durable next turn for one participant, the way
// H2's inbox already schedules any other harness turn - independent of
// whichever connection triggered it. A room tool never runs a turn itself
// (that would block this turn on another agent's whole reply); it enqueues
// one and returns immediately. The concrete implementation lives in
// internal/httpapi (Amadeus#21 R3), the only place that knows the queued-turn
// wire shape and holds the sessionlog store - this interface is the narrow
// seam between them, the same role Recaller/GraphQuerier already play for
// other tools that need something only the gateway layer can provide.
type RoomDispatcher interface {
	// Dispatch schedules agentID's next turn on sessionID (that agent's own
	// harness session scoped to this room) in workDir, with prompt as the
	// new message it wakes up to. Enqueueing, not running: the caller's own
	// turn is not blocked waiting for agentID to actually respond.
	//
	// preApproved (OA-07) seeds that FIRST turn's own pre-approved grants -
	// InviteAgent's only caller, passing its own session's grants through
	// carriableRoomGrants, never all of them unfiltered. SendMessage's
	// re-dispatch of an ALREADY-joined participant always passes nil: that
	// participant's own turn-to-turn grants already flow through
	// HarnessDeps.carriedSessionGrants, a separate, pre-existing mechanism -
	// this parameter exists only for a session's very first turn, which has
	// no prior turn to carry anything from.
	Dispatch(ctx context.Context, agentID, sessionID, workDir, prompt string, preApproved []string) error
}

// roomIdentity is the fixed identity every room tool is constructed with -
// which agent is calling, which of its own sessions the call belongs to, and
// where it runs - the same way bashTool is constructed with a fixed Workdir.
// It is bound once, at registry-build time (engine.BuildBridge), not passed
// per-call: a tool cannot be handed identity by the model, which is exactly
// the input a call must not be able to forge.
type roomIdentity struct {
	store             *room.Store
	dispatcher        RoomDispatcher
	responderSelector RoomResponderSelector
	agentID           string
	sessionID         string
	turnID            string
	workDir           string
}

// currentRoom resolves which room, if any, this identity's session belongs
// to. The tools that require an existing room (SendMessage,
// LeaveRoom, CloseRoom, RoomStatus) all start here and fail the same way when there
// is none - a session that never called InviteAgent is an ordinary 1:1
// chat, not a broken room.
func (id roomIdentity) currentRoom(ctx context.Context) (string, Result, bool) {
	roomID, found, err := id.store.RoomForSession(ctx, id.sessionID)
	if err != nil {
		return "", Fail(ClassInvalidInput, "oda aranamadı: %v", err), false
	}
	if !found {
		return "", Fail(ClassInvalidInput, "bu oturum bir odaya ait değil - önce InviteAgent çağır"), false
	}
	return roomID, Result{}, true
}

// --- InviteAgent ---

// delegationConfigured reports whether d carries any explicit signal at all -
// Configured, Enabled, a non-empty AllowedAgents, or a positive MaxDepth. Every agent
// written before the 2026-09-11 agent-screen redesign, and every one since
// that nobody has touched this field on, has the zero Delegation{}, which
// must keep meaning "unrestricted" - the same backward-compatible "auto"
// contract FilesystemAccessAuto already has (OA-03 Faz C). Enforcing
// Enabled=true unconditionally would silently break every live room-
// delegation flow - the orchestrator agent's entire job - the day this
// ships, for agents nobody has migrated to the new field yet.
func delegationConfigured(d agents.Delegation) bool {
	return d.Configured || d.Enabled || len(d.AllowedAgents) > 0 || d.MaxDepth > 0
}

// checkDelegationAllowed enforces OA-05's kabul #1/#2 for a caller that HAS
// opted into a delegation policy (delegationConfigured): Enabled must be
// true, and a non-empty AllowedAgents is a real allowlist, not merely
// descriptive metadata. MaxDepth is not enforced here - no durable,
// model-input-independent chain-depth metadata exists yet to check it
// against (kabul #4, deliberately deferred: Amadeus#21's rooms are flat
// participant sets, not a call tree, so "depth" needs its own design before
// it can be verified rather than trusted from the model).
func checkDelegationAllowed(d agents.Delegation, targetID string) error {
	if !delegationConfigured(d) {
		return nil
	}
	if !d.Enabled {
		return fmt.Errorf("delegasyon bu ajan için kapalı (delegation.enabled=false)")
	}
	if len(d.AllowedAgents) > 0 && !slices.Contains(d.AllowedAgents, targetID) {
		return fmt.Errorf("%s izin verilen delegasyon hedefleri arasında değil", targetID)
	}
	return nil
}

type inviteAgentTool struct {
	roomIdentity
	agents        *agents.Table
	brandAccounts *accounts.Table
	maxTurns      int
	maxCostUSD    float64
	preApproved   []string
	origin        string // RoomConfig.Origin
	// worktrees switches the isolation parameter on (RoomConfig.WorkerWorktrees);
	// nil keeps the tool exactly as it was.
	worktrees *WorkerWorktrees
	// shared switches the task_ids parameter on (RoomConfig.SharedTasks); nil
	// keeps the tool exactly as it was.
	shared *SharedTasks
}

// NewInviteAgent builds the InviteAgent tool. agentsTable validates that the
// invited agent_id is real (Amadeus#21's SendMessage rejects mentions of
// agents that were never invited - inviting a name that does not exist at
// all would just defer the same problem one call later). workDir is this
// session's own root, reused as the room's root the first time it invites
// anyone (a room is scoped to one task, not per-participant). maxTurns/
// maxCostUSD are the caps a NEW room gets (Amadeus#21 R4) - already resolved
// to concrete positive numbers by the caller (engine.BuildBridge), never a
// choice this tool or the model it serves gets to make: a model picking its
// own budget cap would defeat the point of having one. preApproved is this
// session's own currently-active grants (OA-07) - see carriableRoomGrants
// for what actually gets forwarded to a newly invited agent's first turn.
func NewInviteAgent(store *room.Store, dispatcher RoomDispatcher, agentsTable *agents.Table, agentID, sessionID, workDir string, maxTurns int, maxCostUSD float64, preApproved []string) Tool {
	return NewInviteAgentWithBrands(store, dispatcher, agentsTable, nil, agentID, sessionID, workDir, maxTurns, maxCostUSD, preApproved)
}

func NewInviteAgentWithBrands(store *room.Store, dispatcher RoomDispatcher, agentsTable *agents.Table, brandAccounts *accounts.Table, agentID, sessionID, workDir string, maxTurns int, maxCostUSD float64, preApproved []string) Tool {
	return &inviteAgentTool{
		roomIdentity: roomIdentity{store: store, dispatcher: dispatcher, agentID: agentID, sessionID: sessionID, workDir: workDir},
		agents:       agentsTable, brandAccounts: brandAccounts, maxTurns: maxTurns, maxCostUSD: maxCostUSD, preApproved: preApproved,
	}
}

// inviteAgentParameters is InviteAgent's parameter schema; the isolation
// variant is used only while the gateway's worker worktrees are on.
var inviteAgentParameters = json.RawMessage(`{
  "type": "object",
  "properties": {
    "agent_id": {"type": "string", "description": "Davet edilecek gerçek ajanın kimliği ya da ham marka katılımcısı için brand:claude / brand:codex"},
    "task": {"type": "string", "description": "Bu ajana ne yapması gerektiğini anlatan görev metni - odaya görünür şekilde yazılır"},
    "result_schema": {"type": "object", "description": "Optional. A JSON Schema object for the result you want back from this agent. With it the agent returns its result by calling ReturnResult, and you collect it with WaitAgent as a validated object. Supported keywords: type (one of object, array, string, number, integer, boolean, null; the root must be object), properties, required, additionalProperties (boolean only), items (one schema), enum (primitives), description, minItems, maxItems, minLength, maxLength, minimum, maximum. Anything else is rejected. At most 16 KiB, 8 levels deep, 200 properties. One invite yields one result; new work needs a new invite, and a new invite to the same agent invalidates its earlier result."}
  },
  "required": ["agent_id", "task"],
  "additionalProperties": false
}`)

var inviteAgentParametersIsolation = inviteParametersWith(true, false)

// inviteParametersWith is the parameter schema with the optional properties of
// the switches that are on; with none it is inviteAgentParameters, byte for byte.
func inviteParametersWith(isolation, taskIDs bool) json.RawMessage {
	const tail = "\n  },\n  \"required\""
	var props string
	if isolation {
		desc, _ := json.Marshal(isolationParamDescription)
		props += ",\n    \"isolation\": {\"type\": \"string\", \"enum\": [\"worktree\"], \"description\": " + string(desc) + "}"
	}
	if taskIDs {
		desc, _ := json.Marshal(taskIDsDescription)
		props += ",\n    \"task_ids\": {\"type\": \"array\", \"items\": {\"type\": \"integer\", \"minimum\": 1}, \"minItems\": 1, \"maxItems\": 20, \"uniqueItems\": true, \"description\": " + string(desc) + "}"
	}
	if props == "" {
		return inviteAgentParameters
	}
	return json.RawMessage(strings.Replace(string(inviteAgentParameters), tail, props+tail, 1))
}

var inviteAgentParametersTasks = inviteParametersWith(false, true)
var inviteAgentParametersIsolationTasks = inviteParametersWith(true, true)

func (t *inviteAgentTool) Name() string { return ToolInviteAgent }

func (t *inviteAgentTool) Schema() Schema {
	params := inviteAgentParameters
	switch {
	case t.worktrees != nil && t.shared != nil:
		params = inviteAgentParametersIsolationTasks
	case t.worktrees != nil:
		params = inviteAgentParametersIsolation
	case t.shared != nil:
		params = inviteAgentParametersTasks
	}
	return Schema{
		Name: ToolInviteAgent,
		Description: "Başka bir ajanı bu konuşmaya davet eder. İlk çağrıda konuşma bir " +
			"odaya dönüşür (sen zaten içindesin); sonraki çağrılar aynı odaya yeni katılımcı ekler. " +
			"Zaten davetli bir ajanı tekrar davet etmek zararsızdır. Odadaki herkes @agent_id ile " +
			"birbirini çağırabilir - davet eden üzerinden yönlenmez.",
		Parameters: params,
	}
}

// inviteTurns are the seats inviteTurn hands out; two sessions sharing one only
// wait for each other.
var inviteTurns = func() (seats [64]chan struct{}) {
	for i := range seats {
		seats[i] = make(chan struct{}, 1)
	}
	return seats
}()

func inviteTurn(ctx context.Context, sessionID string) (free func(), err error) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(sessionID))
	seat := inviteTurns[h.Sum32()%uint32(len(inviteTurns))]
	select {
	case seat <- struct{}{}:
		return func() { <-seat }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *inviteAgentTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		AgentID      string          `json:"agent_id"`
		Task         string          `json:"task"`
		ResultSchema json.RawMessage `json:"result_schema"`
		Isolation    json.RawMessage `json:"isolation"`
		TaskIDs      json.RawMessage `json:"task_ids"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.AgentID) == "" || strings.TrimSpace(in.Task) == "" {
		return Fail(ClassInvalidInput, "agent_id ve task zorunlu")
	}
	// A given isolation is never ignored: sharing the directory silently would
	// look like isolation to the model. With the switch off the field is refused
	// in any form (null too); with it on, null means it was not given.
	isolated := false
	if given := len(bytes.TrimSpace(in.Isolation)) > 0; given {
		if t.worktrees == nil {
			return Fail(ClassInvalidInput, "isolation bu gateway'de kapalı (-worker-worktrees); parametreyi göndermeden davet edersen işçi senin dizinini paylaşır")
		}
		if string(bytes.TrimSpace(in.Isolation)) != "null" {
			var value string
			if err := json.Unmarshal(in.Isolation, &value); err != nil || value != IsolationWorktree {
				return Fail(ClassInvalidInput, "isolation yalnız %q olabilir", IsolationWorktree)
			}
			isolated = true
		}
	}
	// task_ids is read the same way: refused in any form while the switch is off,
	// null meaning "not given" while it is on.
	var taskIDs []int64
	if given := len(bytes.TrimSpace(in.TaskIDs)) > 0; given {
		if t.shared == nil {
			return Fail(ClassInvalidInput, "task_ids bu gateway'de kapalı (-shared-tasks); görevleri davet isteminde anlat")
		}
		if string(bytes.TrimSpace(in.TaskIDs)) != "null" {
			if t.origin != room.OriginChat {
				return Fail(ClassInvalidInput, "task_ids yalnız ana sohbetin görev panosu içindir")
			}
			var err error
			if taskIDs, err = taskIDList(in.TaskIDs); err != nil {
				return Fail(ClassInvalidInput, "%v", err)
			}
		}
	}
	if res, refused := refuseSubagentGuest(ctx, t.store, t.sessionID); refused {
		return res
	}
	// Checked before anything is opened or written: a schema that cannot be
	// enforced must not leave a room or a member behind.
	var resultSchema string
	// Present means given: an explicit null is a schema that is not an object
	// (refused below), not the same as leaving the parameter out.
	if len(strings.TrimSpace(string(in.ResultSchema))) > 0 {
		if _, err := resultschema.Compile(in.ResultSchema); err != nil {
			return Fail(ClassInvalidInput, "result_schema: %v", err)
		}
		normalized, err := resultschema.Normalize(in.ResultSchema)
		if err != nil {
			return Fail(ClassInvalidInput, "result_schema: %v", err)
		}
		resultSchema = normalized
	}
	targetID := resolveRoomParticipantID(in.AgentID, t.agents)
	brand, isBrand := roomParticipantBrand(targetID)
	if isBrand {
		if !hasActiveBrandAccount(t.brandAccounts, brand) {
			return Fail(ClassInvalidInput, "CLI hesabı yok")
		}
	} else {
		if t.agents == nil {
			return Fail(ClassInvalidInput, "ajan tablosu yapılandırılmamış")
		}
		target, ok := t.agents.Resolve(targetID)
		if !ok {
			return Fail(ClassInvalidInput, "böyle bir ajan yok: %s (ham marka katılımcıları: brand:claude, brand:codex, brand:antigravity)", in.AgentID)
		}
		if target.Disabled {
			return Fail(ClassInvalidInput, "%s ajanı devre dışı bırakılmış - davet edilemez", in.AgentID)
		}
	}
	if targetID == t.agentID {
		return Fail(ClassInvalidInput, "kendini davet edemezsin")
	}
	// OA-05 (2026-09-13 audit): the caller's own Delegation policy, if it has
	// configured one at all - see checkDelegationAllowed's doc for why an
	// unconfigured (zero-value) Delegation must stay permissive.
	if t.agents != nil {
		if caller, ok := t.agents.Resolve(t.agentID); ok {
			if err := checkDelegationAllowed(caller.Delegation, targetID); err != nil {
				return Fail(ClassInvalidInput, "%v", err)
			}
		}
	}

	// Invites of one session go one at a time: each looks for the session's room
	// and opens one when there is none, so two at once would open two.
	free, err := inviteTurn(ctx, t.sessionID)
	if err != nil {
		return Fail(ClassInvalidInput, "davet edilmedi: %v", err)
	}
	defer free()
	roomID, found, err := t.store.RoomForSession(ctx, t.sessionID)
	if err != nil {
		return Fail(ClassInvalidInput, "oda aranamadı: %v", err)
	}
	// Without a dispatcher the invitee's turn can never start (a chat bridge
	// session is driven elsewhere). Refuse before anything is written, rather
	// than commit the membership and report success (H6.1e).
	if t.dispatcher == nil && (!found || !room.IsChatBridgeSessionID(room.SessionIDFor(roomID, targetID))) {
		return Fail(ClassInvalidInput, "oda dağıtıcısı yapılandırılmamış: %s davet edilmedi", targetID)
	}
	if !found {
		roomID = room.NewID()
	}
	// Everything an isolated invite needs is checked before the first write: a
	// refusal leaves no room, no membership, no worktree behind.
	var plan *workspacePlan
	if isolated {
		var res Result
		var ok bool
		if plan, res, ok = t.planWorkspace(ctx, roomID, found, targetID); !ok {
			return res
		}
	}
	// The tasks are handed over before any of that is written, all or none, in
	// one transaction; whatever fails after this gives them back.
	var assignment *room.TaskAssignment
	if len(taskIDs) > 0 {
		if found {
			if existing, err := t.store.Get(ctx, roomID); err != nil {
				return Fail(ClassInvalidInput, "oda okunamadı: %v", err)
			} else if existing.Kind != room.KindSubagent {
				return Fail(ClassInvalidInput, "task_ids yalnız alt ajan odalarında kullanılır, grup odalarında değil")
			}
		}
		a, err := t.store.AssignTasks(ctx, t.sessionID, targetID, taskIDs)
		if err != nil {
			return Fail(ClassInvalidInput, "%v", err)
		}
		assignment = &a
	}
	invited := false
	defer func() {
		if assignment != nil && !invited {
			// Only what this call changed, and only if nobody changed it since.
			_ = t.store.RevertAssignment(context.WithoutCancel(ctx), *assignment)
		}
	}()
	var workspace *room.Workspace
	// abandon gives the reserved seat back and takes the worktree away when the
	// invite fails after the worktree was made; what it could not undo is added
	// to the refusal.
	abandon := func(madeWorktree bool, refusal string) Result {
		if err := t.abandonWorktree(ctx, plan, roomID, targetID, madeWorktree); err != nil {
			refusal += fmt.Sprintf("; geri alma: %v; worktree önce temizlenmeli: %s", err, plan.dir)
		}
		return Fail(ClassInvalidInput, "%s", refusal)
	}
	if plan != nil && plan.existing == nil {
		// The seat is taken in one transaction with the count, before any
		// directory is made, so concurrent invites cannot pass the limit.
		seat, taken, err := t.store.ReserveWorkspace(ctx, plan.reservation(roomID, targetID), maxRoomWorktrees)
		if errors.Is(err, room.ErrWorkspaceLimit) {
			return Fail(ClassInvalidInput, "bu odada zaten %d worktree var (en çok %d); isolation vermeden davet et", maxRoomWorktrees, maxRoomWorktrees)
		}
		if err != nil {
			return Fail(ClassInvalidInput, "worktree yeri ayrılamadı: %v", err)
		}
		if !taken {
			// Another invite of the same worker got there first.
			if seat.State == room.WorkspaceBroken {
				return brokenWorkspaceFail(seat)
			}
			if err := verifyWorkspace(seat); err != nil {
				return Fail(ClassInvalidInput, "%s için worktree başka bir davetle hazırlanıyor ya da kullanılamıyor: %v", targetID, err)
			}
			plan.existing = &seat
		}
	}
	if plan != nil && plan.existing == nil {
		created, err := plan.create(t.worktrees)
		if err != nil {
			// A creation that could not undo itself leaves a broken seat, not a
			// free one: the leftover is named, never forgotten.
			if errors.Is(err, worktree.ErrRollbackFailed) {
				return brokenInviteFail(ctx, t.store, roomID, targetID, plan.dir, err)
			}
			return abandon(false, err.Error())
		}
		// Before the worker can start, and never a reason to refuse it.
		plan.included = worktree.CopyIncluded(ctx, plan.repoRoot, created.WorktreeRoot, secretForWorker)
		if plan.included.Leftover != nil {
			return abandon(true, fmt.Sprintf("kopyaya gelmemesi gereken dosya temizlenemedi: %v", plan.included.Leftover))
		}
		workspace = &created
	}
	if !found {
		if _, err := t.store.CreateRoomFrom(ctx, t.origin, roomID, t.agentID, t.sessionID, t.workDir, t.maxTurns, t.maxCostUSD); err != nil {
			if workspace != nil {
				return abandon(true, fmt.Sprintf("oda açılamadı: %v", err))
			}
			return Fail(ClassInvalidInput, "oda açılamadı: %v", err)
		}
	}
	if workspace != nil {
		stored, err := t.store.ActivateWorkspace(ctx, roomID, targetID, workspace.Path)
		if err != nil {
			return abandon(true, fmt.Sprintf("worktree kaydedilemedi: %v", err))
		}
		workspace = &stored
	} else if plan != nil {
		workspace = plan.existing
	}
	// Where the invited agent's turns run: its worktree if it has one (also for
	// a plain re-invite of an isolated worker), this session's directory if not.
	workDir, err := workDirForAgent(ctx, t.store, roomID, targetID, t.workDir)
	if err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}

	inviteeSession := room.SessionIDFor(roomID, targetID)
	currentRoom, err := t.store.Get(ctx, roomID)
	if err != nil {
		return Fail(ClassInvalidInput, "oda okunamadı: %v", err)
	}
	if currentRoom.Kind == room.KindSubagent && currentRoom.Status == room.StatusHardClosed {
		if reopened, err := t.store.ReopenRoom(ctx, roomID, t.agentID); err != nil {
			return Fail(ClassInvalidInput, "oda yeniden açılamadı: %v", err)
		} else if reopened {
			currentRoom.Status = room.StatusOpen
		}
	}
	if resultSchema != "" && currentRoom.Kind != room.KindSubagent {
		return Fail(ClassInvalidInput, "result_schema is only supported in sub-agent rooms, not in group rooms")
	}
	var inviteErr error
	var invitedParticipant room.Participant
	if currentRoom.Kind == room.KindGroup {
		invitedParticipant, inviteErr = t.store.InviteWithActor(ctx, roomID, t.agentID, targetID, inviteeSession, in.Task)
	} else {
		invitedParticipant, inviteErr = t.store.Invite(ctx, roomID, targetID, inviteeSession, in.Task)
	}
	if inviteErr != nil {
		return Fail(ClassInvalidInput, "%s davet edilemedi: %v", targetID, inviteErr)
	}
	inviteeSession = invitedParticipant.SessionID
	if resultSchema != "" {
		// Before the first turn is queued: that turn may call ReturnResult at once.
		taskHash := sha256.Sum256([]byte(strings.Join(strings.Fields(in.Task), " ")))
		// The call's identity ties the result to THIS invite: the same call
		// replayed leaves it alone, a new call replaces it. A call without an id
		// is always new.
		inviteRef := ToolCallID(ctx)
		if inviteRef == "" {
			inviteRef = sessionlog.NewID()
		}
		inviteRef = fmt.Sprintf("%s:%s:%s", t.sessionID, t.turnID, inviteRef)
		if err := t.store.DeclareResultFor(ctx, roomID, targetID, resultSchema, fmt.Sprintf("%x", taskHash), inviteRef); err != nil {
			return Fail(ClassInvalidInput, "%s: %s", targetID, strings.TrimPrefix(err.Error(), "room: "))
		}
	}
	delivery := ""
	if t.dispatcher != nil && !room.IsChatBridgeSessionID(inviteeSession) {
		note := ""
		if workspace != nil {
			var included worktree.IncludeReport
			if plan != nil {
				included = plan.included
			}
			note = isolationNote(*workspace, included, plan != nil && plan.existing == nil)
		}
		if assignment != nil {
			note += workerTaskBrief(assignment.Tasks)
		}
		prompt := fmt.Sprintf("[%s] seni bu odaya davet etti: %s%s%s", t.agentID, in.Task, note, roomReplyInstruction)
		if currentRoom.Kind == room.KindGroup {
			history, historyErr := groupInviteDispatchHistory(ctx, t.store, roomID, t.agentID, targetID, invitedParticipant.JoinedAt)
			if historyErr != nil {
				return Fail(ClassInvalidInput, "%s davet edildi ama grup geçmişi yüklenemedi: %v", targetID, historyErr)
			}
			if history != "" {
				prompt = fmt.Sprintf("[%s] seni bu odaya davet etti: %s%s\n\nMevcut grup geçmişi (en eskiden yeniye):\n%s%s", t.agentID, in.Task, note, history, roomReplyInstruction)
			}
		}
		// Whitespace-only differences describe the same task; a different task must queue
		// even while this membership generation is already running a turn.
		taskText := strings.Join(strings.Fields(in.Task), " ")
		if assignment != nil {
			// Other tasks for the same words are another job: it must not be
			// swallowed as a repeat of the first.
			taskText += "\x00tasks:" + joinIDs(assignment.IDs())
		}
		taskHash := sha256.Sum256([]byte(taskText))
		key := fmt.Sprintf("invite:%s:%s:%d:%x", roomID, targetID, invitedParticipant.JoinedAt.UnixNano(), taskHash)
		// Scope provider IDs to the calling session and turn. Direct users without
		// an ID are fresh calls; active task dedupe still applies to them.
		callID := ToolCallID(ctx)
		if callID == "" {
			callID = sessionlog.NewID()
		}
		ctx = context.WithValue(ctx, toolCallIDKey{}, fmt.Sprintf("%q:%q:%q", t.sessionID, t.turnID, callID))
		var dispatchErr error
		var dispatched bool
		keyedDispatch := false
		if keyed, ok := t.dispatcher.(interface {
			DispatchOnceWithMessage(context.Context, string, string, string, string, string, []string, func(string) error) (bool, error)
		}); ok {
			keyedDispatch = true
			dispatched, dispatchErr = keyed.DispatchOnceWithMessage(ctx, key, targetID, inviteeSession, workDir, prompt, carriableRoomGrants(t.preApproved), func(turnID string) error {
				return t.store.RecordInviteTask(ctx, roomID, t.agentID, targetID, invitedParticipant.JoinedAt, in.Task, turnID)
			})
		} else if keyed, ok := t.dispatcher.(interface {
			DispatchOnce(context.Context, string, string, string, string, string, []string) (bool, error)
		}); ok {
			keyedDispatch = true
			dispatched, dispatchErr = keyed.DispatchOnce(ctx, key, targetID, inviteeSession, workDir, prompt, carriableRoomGrants(t.preApproved))
		} else if invitedParticipant.Invited {
			// Legacy dispatchers lack durable dedupe; only the keyed path can
			// safely recover a dispatch after membership was already committed.
			dispatchErr = t.dispatcher.Dispatch(ctx, targetID, inviteeSession, workDir, prompt, carriableRoomGrants(t.preApproved))
			dispatched = dispatchErr == nil
		}
		if err := dispatchErr; err != nil {
			// Membership is already committed. Report enqueue or message-write
			// failures so a retry can repair the missing step using the same
			// durable key without scheduling another turn, even after completion.
			return Fail(ClassInvalidInput, "%s davet edildi ama görevi zamanlanamadı: %v", targetID, err)
		}
		if dispatched {
			delivery = " yeni görev iletildi."
		} else if keyedDispatch {
			delivery = " aynı görev zaten kuyrukta/çalışıyor, tekrar eklenmedi."
			if statusReader, ok := t.dispatcher.(interface {
				InviteDispatchStatus(context.Context, string) (string, error)
			}); ok {
				status, err := statusReader.InviteDispatchStatus(ctx, key)
				if err != nil {
					return Fail(ClassInvalidInput, "görev durumu okunamadı: %v", err)
				}
				if status != "queued" && status != "running" {
					delivery = " önceki çağrının görevi sonlanmış; oda kaydı tamamlandı, tekrar eklenmedi."
				}
			}
		}
	}
	mention := targetID
	if isBrand {
		mention = brand
	}
	text := fmt.Sprintf("%s odaya davet edildi (oda: %s).%s Odadaki herkesle @%s yazarak konuşabilirsin.", targetID, roomID, delivery, mention)
	if resultSchema != "" {
		text += fmt.Sprintf(" Collect the result with WaitAgent (room_id %s, agent_id %s).", roomID, targetID)
	}
	if isolated && workspace != nil {
		text += "\n" + jsonOut(inviteWorkspaceInfo(*workspace, plan))
	}
	if t.shared != nil {
		// A new invite is new work: what the agent gave back earlier is not its to
		// have again on a later resume.
		t.store.ForgetReleased(roomID, targetID)
	}
	if assignment != nil {
		invited = true
		text += fmt.Sprintf(" Atanan görevler: %s.", idListText(assignment.IDs()))
		t.shared.changed(ctx, t.store, t.sessionID, fmt.Sprintf("Görevler atandı (%s): %s", targetID, idListText(assignment.IDs())))
	}
	return Ok(text)
}

// inviteWorkspaceInfo is the line an isolated invite appends to its answer.
type inviteWorkspaceOut struct {
	Workspace struct {
		Branch   string `json:"branch"`
		BaseSHA  string `json:"base_sha"`
		Isolated bool   `json:"isolated"`
	} `json:"workspace"`
	Warning string `json:"warning,omitempty"`
}

func inviteWorkspaceInfo(w room.Workspace, plan *workspacePlan) inviteWorkspaceOut {
	var out inviteWorkspaceOut
	out.Workspace.Branch, out.Workspace.BaseSHA, out.Workspace.Isolated = w.Branch, w.BaseSHA, true
	if plan != nil && plan.existing == nil {
		out.Warning = plan.dirtyWarning()
		if w := plan.includeWarning(); w != "" {
			out.Warning = strings.TrimPrefix(out.Warning+". "+w, ". ")
		}
	}
	return out
}

// ResolveRoomMentionTargets applies the room's stable brand aliases. A real
// agent whose ID is a brand's ("claude", "codex", "antigravity") wins over the short brand alias;
// callers can always name the brand explicitly as @brand:claude/codex.
func ResolveRoomMentionTargets(content string, agentsTable *agents.Table) []string {
	mentions := room.ParseMentions(content)
	for index, mention := range mentions {
		mentions[index] = resolveRoomParticipantID(mention, agentsTable)
	}
	return mentions
}

func resolveRoomParticipantID(id string, agentsTable *agents.Table) string {
	if _, explicit := roomParticipantBrand(id); explicit {
		return id
	}
	if agentsTable != nil {
		if _, found := agentsTable.Resolve(id); found {
			return id
		}
	}
	if accounts.BridgeCLIBrand(id) {
		return "brand:" + id
	}
	return id
}

func roomParticipantBrand(id string) (string, bool) {
	brand, found := strings.CutPrefix(id, "brand:")
	if !found || !accounts.BridgeCLIBrand(brand) {
		return "", false
	}
	return brand, true
}

func hasActiveBrandAccount(source *accounts.Table, brand string) bool {
	if source == nil {
		return false
	}
	for _, account := range source.ByBrand(brand) {
		if account.CanRunCLI() {
			return true
		}
	}
	return false
}

// --- SendMessage ---

// PostToRoomResult reports what a message actually did once posted - shared
// between SendMessage's own tool result formatting and the dashboard's own
// "user posts into a room" HTTP path (Amadeus#21 R6b), so neither can drift
// from what the other means by "sent, but...".
type PostToRoomResult struct {
	Seq int
	// DeliveredToChat holds root participants whose bridge session is not a
	// harness session; their messages remain in the room for the chat client.
	DeliveredToChat []string
	// Unknown holds mentions of an agent_id that was never invited into this
	// room - the message is still posted, only that mention is inert.
	Unknown []string
	// DispatchFailed holds mentions that WERE valid participants but whose
	// next-turn enqueue itself failed (e.g. the gateway's inbox rejected it).
	DispatchFailed []string
	// SystemSelected holds active participants selected by the responder
	// selector, rather than explicitly named by an @mention.
	SystemSelected []string
	// NoMentions is true when the message carried no @mention at all (OA-11,
	// 2026-09-13 audit, live incident: a user posted "onayı nasıl
	// verebilirim" into a room with no @agent_id, nobody was ever dispatched,
	// and the API still returned a bare success - the user waited on a
	// silent no-op). Distinct from Unknown, which means the author DID try
	// to name someone, just got the id wrong - this is "named no one at
	// all." It is a warning only when the system did not select a responder.
	NoMentions bool
	// MentionedSelf is true when an agent named itself; that mention starts no
	// turn.
	MentionedSelf bool
	// DispatchErrors preserves the scheduler's underlying error for callers
	// that need a human-readable start failure in addition to failed agent ids.
	DispatchErrors map[string]string
}

const roomResponderSelectionTimeout = 5 * time.Second

// PostToRoomAndDispatch is SendMessage's own core, factored out so an
// HTTP-originated message (Amadeus#21 R6b: the dashboard user posting into a
// room, not an agent's tool call) gets byte-for-byte the same mention-parse,
// auto-revive (Rejoin) and dispatch semantics - a user's @mention must
// behave exactly like an agent's, not a second, subtly different path.
// authorAgentID is whoever the message is FROM (an agent's own id, or
// room.CallerUser for the human) - Post accepts any non-empty string here,
// it need not already be a participant.
func PostToRoomAndDispatch(ctx context.Context, store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, roomID, authorAgentID, workDir, message string, dispatchTo ...string) (PostToRoomResult, error) {
	return PostToRoomAndDispatchTurn(ctx, store, dispatcher, responderSelector, roomID, authorAgentID, workDir, message, "", dispatchTo...)
}

func PostToRoomAndDispatchWithAgents(ctx context.Context, store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentsTable *agents.Table, roomID, authorAgentID, workDir, message string, dispatchTo ...string) (PostToRoomResult, error) {
	return postToRoomAndDispatchTurn(ctx, store, dispatcher, responderSelector, agentsTable, roomID, authorAgentID, workDir, message, "", dispatchTo...)
}

func PostToRoomAndDispatchTurn(ctx context.Context, store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, roomID, authorAgentID, workDir, message, turnID string, dispatchTo ...string) (PostToRoomResult, error) {
	return postToRoomAndDispatchTurn(ctx, store, dispatcher, responderSelector, nil, roomID, authorAgentID, workDir, message, turnID, dispatchTo...)
}

func PostToRoomAndDispatchTurnWithAgents(ctx context.Context, store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentsTable *agents.Table, roomID, authorAgentID, workDir, message, turnID string, dispatchTo ...string) (PostToRoomResult, error) {
	return postToRoomAndDispatchTurn(ctx, store, dispatcher, responderSelector, agentsTable, roomID, authorAgentID, workDir, message, turnID, dispatchTo...)
}

func postToRoomAndDispatchTurn(ctx context.Context, store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentsTable *agents.Table, roomID, authorAgentID, workDir, message, turnID string, dispatchTo ...string) (PostToRoomResult, error) {
	currentRoom, err := store.Get(ctx, roomID)
	if err != nil {
		return PostToRoomResult{}, fmt.Errorf("oda okunamadı: %w", err)
	}
	mentions := appendRoomRecipients(ResolveRoomMentionTargets(message, agentsTable), dispatchTo)
	// An agent naming itself ("@coder here is my part") is not addressing
	// anyone: waking it with its own message only burns the room's turns.
	mentionedSelf := authorAgentID != room.CallerUser && slices.Contains(mentions, authorAgentID)
	if mentionedSelf {
		mentions = slices.DeleteFunc(mentions, func(m string) bool { return m == authorAgentID })
	}
	var unknown, activated, systemSelected []string
	participantsBeforePost, err := store.Participants(ctx, roomID)
	if err != nil {
		return PostToRoomResult{}, err
	}
	known := make(map[string]bool, len(participantsBeforePost))
	for _, p := range participantsBeforePost {
		known[p.AgentID] = true
	}
	for _, m := range mentions {
		// A search worker (Explore) is never addressed by name.
		if !known[m] || store.AgentHidden(m) {
			unknown = append(unknown, m)
			continue
		}
		activated = append(activated, m)
	}

	msg, err := store.PostTurn(ctx, roomID, authorAgentID, message, mentions, turnID)
	if err != nil {
		return PostToRoomResult{}, fmt.Errorf("mesaj gönderilemedi: %w", err)
	}
	participants, err := store.Participants(ctx, roomID)
	if err != nil {
		return PostToRoomResult{}, fmt.Errorf("oda katılımcıları okunamadı: %w", err)
	}
	sessionIDs := make(map[string]string, len(participants))
	for _, participant := range participants {
		sessionIDs[participant.AgentID] = participant.SessionID
	}
	if len(mentions) == 0 && responderSelector != nil {
		// Responder selection is optional. Bound the complete probe + inference
		// so a cold or unhealthy local model cannot turn posting into a long wait.
		selectionCtx, cancel := context.WithTimeout(ctx, roomResponderSelectionTimeout)
		selected := responderSelector.Select(selectionCtx, roomID, authorAgentID, message)
		cancel()
		for _, agentID := range activeSelectedResponders(ctx, store, roomID, selected) {
			systemSelected = append(systemSelected, agentID)
			activated = append(activated, agentID)
		}
	}
	if authorAgentID == room.CallerUser && len(systemSelected) > 0 {
		if err := store.AddMessageMentions(ctx, roomID, msg.Seq, systemSelected); err != nil {
			return PostToRoomResult{}, fmt.Errorf("sistem seçimi mesaja kaydedilemedi: %w", err)
		}
	}

	// Dispatch happens after Post succeeds - a mentioned agent's next turn
	// should see its own mention already in the transcript when it wakes up,
	// not a moment before.
	var dispatchFailed, deliveredToChat []string
	var dispatchErrors map[string]string
	prompt := fmt.Sprintf("[%s] %s%s", authorAgentID, message, roomReplyInstruction)
	for _, m := range activated {
		sessionID, found := sessionIDs[m]
		if !found {
			dispatchFailed = append(dispatchFailed, m)
			continue
		}
		if room.IsChatBridgeSessionID(sessionID) {
			deliveredToChat = append(deliveredToChat, m)
			continue
		}
		if dispatcher == nil {
			dispatchFailed = append(dispatchFailed, m)
			continue
		}
		dispatchPrompt := prompt
		if currentRoom.Kind == room.KindGroup {
			history, historyErr := groupDispatchHistory(ctx, store, roomID, m, msg.Seq)
			if historyErr != nil {
				dispatchFailed = append(dispatchFailed, m)
				if dispatchErrors == nil {
					dispatchErrors = make(map[string]string)
				}
				dispatchErrors[m] = fmt.Sprintf("grup geçmişi yüklenemedi: %v", historyErr)
				continue
			}
			if history != "" {
				dispatchPrompt = fmt.Sprintf("[%s] %s\n\nÖnceki grup mesajları (en eskiden yeniye):\n%s%s", authorAgentID, message, history, roomReplyInstruction)
			}
		}
		// preApproved is deliberately nil here (OA-07 kabul #2): m is
		// already a room participant re-dispatched by a mention, not a
		// fresh invite - its own turn-to-turn grants already flow through
		// HarnessDeps.carriedSessionGrants, keyed to its own session.
		// A worker with its own worktree keeps running in it, whoever mentions it.
		recipientDir, dirErr := workDirForAgent(ctx, store, roomID, m, workDir)
		if dirErr != nil {
			dispatchFailed = append(dispatchFailed, m)
			if dispatchErrors == nil {
				dispatchErrors = make(map[string]string)
			}
			dispatchErrors[m] = dirErr.Error()
			continue
		}
		if err := dispatcher.Dispatch(ctx, m, sessionID, recipientDir, dispatchPrompt, nil); err != nil {
			dispatchFailed = append(dispatchFailed, m)
			if dispatchErrors == nil {
				dispatchErrors = make(map[string]string)
			}
			dispatchErrors[m] = err.Error()
		}
	}
	return PostToRoomResult{
		Seq: msg.Seq, Unknown: unknown, DispatchFailed: dispatchFailed, DeliveredToChat: deliveredToChat,
		SystemSelected: systemSelected, NoMentions: len(mentions) == 0 && len(systemSelected) == 0,
		MentionedSelf:  mentionedSelf,
		DispatchErrors: dispatchErrors,
	}, nil
}

const (
	groupDispatchHistoryExtraRows  = 2 // The trigger and one row to detect truncation.
	groupDispatchHistoryFetchLimit = room.GroupHistoryMaxMessages + groupDispatchHistoryExtraRows
)

func groupInviteDispatchHistory(ctx context.Context, store *room.Store, roomID, actorID, invitedAgentID string, joinedAt time.Time) (string, error) {
	messages, err := store.RecentMessages(ctx, roomID, groupDispatchHistoryFetchLimit)
	if err != nil {
		return "", err
	}
	triggerSeq := 0
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if message.Type == room.MessageTypeInvite && message.AgentID == actorID && message.CreatedAt.Equal(joinedAt) && slices.Contains(message.Mentions, invitedAgentID) {
			triggerSeq = message.Seq
			break
		}
	}
	return room.FormatGroupHistory(messages, triggerSeq), nil
}

func groupDispatchHistory(ctx context.Context, store *room.Store, roomID, agentID string, triggerSeq int) (string, error) {
	startSeq, err := store.GroupHistoryStartSeq(ctx, roomID, agentID, triggerSeq)
	if err != nil {
		return "", err
	}
	messages, err := store.RecentMessagesAfter(ctx, roomID, startSeq, groupDispatchHistoryFetchLimit)
	if err != nil {
		return "", err
	}
	return room.FormatGroupHistory(messages, triggerSeq), nil
}

func appendRoomRecipients(mentions, dispatchTo []string) []string {
	combined := append([]string(nil), mentions...)
	for _, agentID := range dispatchTo {
		agentID = strings.TrimSpace(agentID)
		if agentID != "" && !slices.Contains(combined, agentID) {
			combined = append(combined, agentID)
		}
	}
	return combined
}

func activeSelectedResponders(ctx context.Context, store *room.Store, roomID string, selected []string) []string {
	rm, err := store.Get(ctx, roomID)
	if err != nil || rm.Status != room.StatusOpen {
		return nil
	}
	participants, err := store.Participants(ctx, roomID)
	if err != nil {
		return nil
	}
	active := make(map[string]bool, len(participants))
	for _, participant := range participants {
		active[participant.AgentID] = participant.LeftAt == nil
	}
	var valid []string
	for _, agentID := range selected {
		if active[agentID] && !containsString(valid, agentID) {
			valid = append(valid, agentID)
		}
	}
	return valid
}

type postToRoomTool struct {
	roomIdentity
	agents *agents.Table
}

func NewPostToRoom(store *room.Store, dispatcher RoomDispatcher, agentID, sessionID, workDir string) Tool {
	return NewPostToRoomWithResponderSelector(store, dispatcher, nil, agentID, sessionID, workDir)
}

// NewPostToRoomWithResponderSelector adds best-effort system selection to
// SendMessage without changing the behavior of existing callers.
func NewPostToRoomWithResponderSelector(store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentID, sessionID, workDir string) Tool {
	return &postToRoomTool{roomIdentity: roomIdentity{store: store, dispatcher: dispatcher, responderSelector: responderSelector, agentID: agentID, sessionID: sessionID, workDir: workDir}}
}

func NewPostToRoomWithAgents(store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentID, sessionID, workDir string, agentsTable *agents.Table) Tool {
	return &postToRoomTool{roomIdentity: roomIdentity{store: store, dispatcher: dispatcher, responderSelector: responderSelector,
		agentID: agentID, sessionID: sessionID, workDir: workDir}, agents: agentsTable}
}

func NewPostToRoomForTurnWithAgents(store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentID, sessionID, workDir, turnID string, agentsTable *agents.Table) Tool {
	return &postToRoomTool{roomIdentity: roomIdentity{store: store, dispatcher: dispatcher, responderSelector: responderSelector,
		agentID: agentID, sessionID: sessionID, turnID: turnID, workDir: workDir}, agents: agentsTable}
}

func NewPostToRoomForTurn(store *room.Store, dispatcher RoomDispatcher, responderSelector RoomResponderSelector, agentID, sessionID, workDir, turnID string) Tool {
	return &postToRoomTool{roomIdentity: roomIdentity{store: store, dispatcher: dispatcher, responderSelector: responderSelector,
		agentID: agentID, sessionID: sessionID, turnID: turnID, workDir: workDir}}
}

func (t *postToRoomTool) Name() string { return ToolSendMessage }

func (t *postToRoomTool) Schema() Schema {
	return Schema{
		Name: ToolSendMessage,
		Description: "Bu odadaki herkesin gördüğü tek paylaşımlı thread'e mesaj yazar. " +
			"Mesajdaki @agent_id, o ajanın bir sonraki turunu tetikler - sıra veya rol sabit değil, " +
			"kimi mention edersen sıradaki o. Odada olmayan biri mention edilirse mesaj yine de " +
			"gönderilir ama o mention hataya düşer; önce InviteAgent ile davet etmen gerekir.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "message": {"type": "string", "description": "Odaya gönderilecek mesaj; devretmek için @agent_id yaz"}
  },
  "required": ["message"],
  "additionalProperties": false
}`),
	}
}

func (t *postToRoomTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		Message string `json:"message"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.Message) == "" {
		return Fail(ClassInvalidInput, "message zorunlu")
	}

	roomID, failed, ok := t.currentRoom(ctx)
	if !ok {
		return failed
	}

	result, err := PostToRoomAndDispatchTurnWithAgents(ctx, t.store, t.dispatcher, t.responderSelector, t.agents, roomID, t.agentID, t.workDir, in.Message, t.turnID)
	if err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}

	if len(result.Unknown) > 0 || len(result.DispatchFailed) > 0 || result.NoMentions {
		var parts []string
		if len(result.SystemSelected) > 0 {
			parts = append(parts, fmt.Sprintf("sistem seçti: %s", strings.Join(result.SystemSelected, ", ")))
		}
		if result.NoMentions && result.MentionedSelf {
			parts = append(parts, "yalnız kendini @mention ettin; bu sana yeni tur açmaz, kimseye bildirim gitmedi")
		} else if result.NoMentions {
			// OA-11: no @mention at all means nobody was ever dispatched -
			// the exact silent no-op a real user waited on. Surfaced to the
			// AGENT here too (not just the human HTTP path below), for the
			// same "one shared function, one meaning" reason Unknown/
			// DispatchFailed already are.
			parts = append(parts, "hiçbir agent @mention edilmedi, kimseye bildirim gitmedi (bir yanıt bekliyorsan @agent_id kullan)")
		}
		if len(result.Unknown) > 0 {
			parts = append(parts, fmt.Sprintf("bu odada olmayan: %s (önce InviteAgent ile davet et)", strings.Join(result.Unknown, ", ")))
		}
		if len(result.DeliveredToChat) > 0 {
			parts = append(parts, fmt.Sprintf("%s ana sohbete iletilecek", strings.Join(result.DeliveredToChat, ", ")))
		}
		if len(result.DispatchFailed) > 0 {
			parts = append(parts, fmt.Sprintf("turu zamanlanamayan: %s", strings.Join(result.DispatchFailed, ", ")))
		}
		return Fail(ClassInvalidInput, "mesaj gönderildi (seq %d) ama %s", result.Seq, strings.Join(parts, "; "))
	}
	if len(result.SystemSelected) > 0 {
		parts := []string{fmt.Sprintf("sistem seçti: %s", strings.Join(result.SystemSelected, ", "))}
		if len(result.DeliveredToChat) > 0 {
			parts = append(parts, fmt.Sprintf("%s ana sohbete iletilecek", strings.Join(result.DeliveredToChat, ", ")))
		}
		return Ok(fmt.Sprintf("mesaj gönderildi (seq %d; %s)", result.Seq, strings.Join(parts, "; ")))
	}
	if len(result.DeliveredToChat) > 0 {
		return Ok(fmt.Sprintf("mesaj gönderildi (seq %d; %s ana sohbete iletilecek)", result.Seq, strings.Join(result.DeliveredToChat, ", ")))
	}
	return Ok(fmt.Sprintf("mesaj gönderildi (seq %d)", result.Seq))
}

// --- LeaveRoom ---

type leaveRoomTool struct{ roomIdentity }

func NewLeaveRoom(store *room.Store, agentID, sessionID string) Tool {
	return &leaveRoomTool{roomIdentity{store: store, agentID: agentID, sessionID: sessionID}}
}

func (t *leaveRoomTool) Name() string { return ToolLeaveRoom }

func (t *leaveRoomTool) Schema() Schema {
	return Schema{
		Name: ToolLeaveRoom,
		Description: "Bu odadaki kendi payını kapatır (soft close) - oda diğer katılımcılar " +
			"için açık kalır. Herkes ayrılınca oda otomatik tamamen kapanır. Sonradan @mention " +
			"edilirsen otomatik geri dönersin - ayrılmak kalıcı değildir.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "summary": {"type": "string", "description": "Ne yaptığının kısa özeti - odaya kaydedilir"}
  },
  "required": ["summary"],
  "additionalProperties": false
}`),
	}
}

func (t *leaveRoomTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		Summary string `json:"summary"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.Summary) == "" {
		return Fail(ClassInvalidInput, "summary zorunlu")
	}

	roomID, failed, ok := t.currentRoom(ctx)
	if !ok {
		return failed
	}

	allLeft, err := t.store.Leave(ctx, roomID, t.agentID, in.Summary)
	if err != nil {
		return Fail(ClassInvalidInput, "odadan ayrılınamadı: %v", err)
	}
	if allLeft {
		return Ok("odadan ayrıldın - sen son katılımcıydın, oda tamamen kapandı")
	}
	return Ok("odadan ayrıldın - oda diğer katılımcılar için açık kalıyor")
}

// --- CloseRoom ---

type closeRoomTool struct{ roomIdentity }

func NewCloseRoom(store *room.Store, agentID, sessionID string) Tool {
	return &closeRoomTool{roomIdentity{store: store, agentID: agentID, sessionID: sessionID}}
}

func (t *closeRoomTool) Name() string { return ToolCloseRoom }

func (t *closeRoomTool) Schema() Schema {
	return Schema{
		Name: ToolCloseRoom,
		Description: "Bu odayı TÜM katılımcılar için kalıcı olarak kapatır (hard close). " +
			"Yalnız odayı başlatan ajan çağırabilir - başkası çağırırsa reddedilir. Katılımcıların " +
			"kendi payını kapatması için LeaveRoom kullanılır, bu değil.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "summary": {"type": "string", "description": "Odanın neden/nasıl bittiğinin özeti - odaya kaydedilir"}
  },
  "required": ["summary"],
  "additionalProperties": false
}`),
	}
}

func (t *closeRoomTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in struct {
		Summary string `json:"summary"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	if strings.TrimSpace(in.Summary) == "" {
		return Fail(ClassInvalidInput, "summary zorunlu")
	}

	roomID, failed, ok := t.currentRoom(ctx)
	if !ok {
		return failed
	}

	if err := t.store.CloseRoom(ctx, roomID, t.agentID, in.Summary); err != nil {
		if errors.Is(err, room.ErrNotRoomOwner) {
			return Fail(ClassDenied, "yalnız odayı başlatan ajan kapatabilir")
		}
		return Fail(ClassInvalidInput, "oda kapatılamadı: %v", err)
	}
	return Ok("oda kapatıldı: " + in.Summary)
}

// refuseSubagentGuest enforces the one-level rule where the call runs, not only
// in the tool list: a session that was invited into somebody else's sub-agent
// room (every participant of a kind=subagent room except its owner) may not
// invite agents or wait for them. A lookup that fails refuses too: the rule is
// closed when it cannot be checked. Group rooms and a room's own owner (a
// chat, a task-runner loop's target agent) are not guests.
func refuseSubagentGuest(ctx context.Context, store *room.Store, sessionID string) (Result, bool) {
	const refusal = "sub-agents cannot invite agents"
	member, found, err := store.ParticipantForSession(ctx, sessionID)
	if err != nil {
		return Fail(ClassInvalidInput, "%s (the room could not be checked: %v)", refusal, err), true
	}
	if !found {
		return Result{}, false
	}
	rm, err := store.Get(ctx, member.RoomID)
	if err != nil {
		return Fail(ClassInvalidInput, "%s (the room could not be checked: %v)", refusal, err), true
	}
	if rm.Kind == room.KindSubagent && rm.CreatedByAgentID != member.AgentID {
		return Fail(ClassInvalidInput, "%s", refusal), true
	}
	return Result{}, false
}
