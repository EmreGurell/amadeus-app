package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sort"
	"sync"

	"amadeus/internal/memory/vaultread"
)

// Registry is the set of tools one harness session exposes. It is the single
// place that turns a provider's tool_call back into an executed Result, so the
// native loop and the MCP bridge stay in step by construction: both dispatch
// through the same registry, so neither can drift into offering a tool the
// other lacks.
//
// Safe for concurrent read; writes (Register) are expected at session setup.
// Mirrors the mutex pattern of agents.Table and accounts.Table.
type Registry struct {
	mu     sync.RWMutex
	byName map[string]Tool
	// order preserves registration order for Schemas, because map iteration
	// is random and a reshuffled tool list on every request would break the
	// providers' prompt prefix caching for no reason.
	order []string
	// deferred are the tools registered with RegisterDeferred (H2.9d): in
	// byName, so they dispatch, but not in order, so not on the tool list.
	deferred map[string]bool
	// repeats notices the same call returning the same result again (H2.6).
	// It lives with the registry because both engines dispatch through it:
	// native builds one registry per user turn (engine.Build), the bridge one
	// per CLI turn (startHarnessBridge, amadeus chat) or per raw /v1/mcp
	// session (httpapi.bridgeSessions).
	repeats repeatGuard
	// guard, when set, may refuse a call of a known tool before it runs (the
	// search worker's step budget, H6.3a). Nil for every other registry.
	guard func(Call) (Result, bool)
	// lease, when set, runs after the guard: it hands the tool its context and
	// sees the result before the caller does (the search worker's cut-off).
	lease func(ctx context.Context, call Call) (context.Context, func(Result) Result, Result, bool)
	// post is asked after a tool ran (post_hook.go).
	post postHook
	// afterEdit, when set, adds a note to the result of a finished Edit or
	// Write (lsp_edit.go, H8.4b); it runs before the hooks.
	afterEdit func(ctx context.Context, call Call, res Result) string
}

// SetAfterEdit installs the note added to the result of an Edit or Write that
// succeeded (H8.4b): the text, or "" for none. The note never changes the
// result's error state, code or file changes. Set at session setup.
func (r *Registry) SetAfterEdit(note func(ctx context.Context, call Call, res Result) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.afterEdit = note
}

// SetLease installs a function that brackets each call of a known tool: it
// returns the context the tool runs on, a finish that sees (and may replace) the
// result and always runs, or the Result to refuse with and true. Set at session
// setup.
func (r *Registry) SetLease(lease func(ctx context.Context, call Call) (context.Context, func(Result) Result, Result, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lease = lease
}

// SetGuard installs a function that can refuse a call before its tool runs: it
// returns the Result to answer with and true to refuse. Set at session setup.
func (r *Registry) SetGuard(guard func(Call) (Result, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.guard = guard
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]Tool)}
}

// ParallelSafe reports whether name resolves to a registered tool that
// declares itself parallel-safe (IsParallelSafe). An unknown name is not.
func (r *Registry) ParallelSafe(name string) bool {
	t, ok := r.Get(name)
	return ok && IsParallelSafe(t)
}

// NewCoreRegistry returns a Registry holding the six core tools bound to wd -
// the set that makes a real coding task completable end to end (read, search,
// edit, run), which is the pattern that actually won Faz 4's comparison.
//
// Registration order is the order a model sees them in, so it is chosen
// deliberately: read before write, search before run, cheap before expensive.
// NewFullRegistry places TodoWrite directly after WebFetch.
func NewCoreRegistry(wd *Workdir) *Registry {
	r := NewRegistry()
	r.Register(NewReadFile(wd))
	// Right after Read: the same files, seen as pixels (H2.9a).
	r.Register(NewReadMediaFile(wd))
	r.Register(NewGrep(wd))
	r.Register(NewGlob(wd))
	r.Register(NewEditFile(wd))
	r.Register(NewWriteFile(wd))
	r.Register(NewBash(wd))
	// Monitor and TaskStop follow Bash wherever it is, and only when the
	// session has a background job manager (H2.4).
	registerJobTools(r, wd)
	return r
}

// NewFullRegistry returns the core tools plus web access and live task
// tracking, the two memory layers, optional read-only vault tools, and - when
// roomCfg is non-nil - the room tools (Amadeus#21), including RoomStatus. TodoWrite follows WebFetch.
//
// mem, recaller and roomCfg may be nil. A session without memory or
// rooms configured simply does not offer those tools, rather than offering
// tools that fail on every call - a model handed a broken tool wastes turns
// discovering it is broken. mem is the store bound to the session's view
// (MemoryFor, H4.1b), as recaller is bound to its agent.
func NewFullRegistry(wd *Workdir, mem *SessionMemory, recaller Recaller, roomCfg *RoomConfig, vaultReaders ...*vaultread.Reader) *Registry {
	r := NewCoreRegistry(wd)
	r.Register(NewWebFetch())
	r.Register(NewTodoWrite())
	if recaller != nil {
		r.Register(NewRecall(recaller))
	}
	if t := mem.tool(); t != nil {
		r.Register(t)
	}
	registerVaultTools(r, vaultReaders)
	if roomCfg != nil && roomCfg.Store != nil {
		registerRoomTools(r, roomCfg, wd, NewPostToRoomForTurnWithAgents(roomCfg.Store, roomCfg.Dispatcher, roomCfg.ResponderSelector, roomCfg.AgentID, roomCfg.SessionID, wd.Root(), roomCfg.TurnID, roomCfg.Agents))
	}
	return r
}

// NewReadOnlyRegistry is NewFullRegistry without Write/Edit/bash -
// FilesystemAccessReadOnly's real enforcement (OA-03): an agent declared
// read-only gets tools that can observe (read, search, fetch) but never
// mutate a workdir file or run a command. Configured vault tools are also
// read-only. There is no OS-level sandbox behind this (no "shell but
// confined" option in this build), so bash is omitted outright.
//
// mem, recaller and roomCfg carry the same nil-degrades contract as
// NewFullRegistry.
func NewReadOnlyRegistry(wd *Workdir, mem *SessionMemory, recaller Recaller, roomCfg *RoomConfig, vaultReaders ...*vaultread.Reader) *Registry {
	r := NewRegistry()
	r.Register(NewReadFile(wd))
	r.Register(NewReadMediaFile(wd))
	r.Register(NewGrep(wd))
	r.Register(NewGlob(wd))
	r.Register(NewWebFetch())
	r.Register(NewTodoWrite())
	if recaller != nil {
		r.Register(NewRecall(recaller))
	}
	if t := mem.tool(); t != nil {
		r.Register(t)
	}
	registerVaultTools(r, vaultReaders)
	if roomCfg != nil && roomCfg.Store != nil {
		registerRoomTools(r, roomCfg, wd, NewPostToRoomForTurnWithAgents(roomCfg.Store, roomCfg.Dispatcher, roomCfg.ResponderSelector, roomCfg.AgentID, roomCfg.SessionID, wd.Root(), roomCfg.TurnID, roomCfg.Agents))
	}
	return r
}

// NewNoFilesystemRegistry has no workdir file/bash/web tools -
// FilesystemAccessNone's real enforcement (OA-03): an agent that only
// tracks tasks and orchestrates, with memory/room tools and optional
// read-only vault tools when configured. wd is still threaded through to the
// room tools, which attribute a post/invite to a workdir the same way a full
// registry's do - it grants no access of its own.
func NewNoFilesystemRegistry(wd *Workdir, mem *SessionMemory, recaller Recaller, roomCfg *RoomConfig, vaultReaders ...*vaultread.Reader) *Registry {
	r := NewRegistry()
	r.Register(NewTodoWrite())
	if recaller != nil {
		r.Register(NewRecall(recaller))
	}
	if t := mem.tool(); t != nil {
		r.Register(t)
	}
	registerVaultTools(r, vaultReaders)
	if roomCfg != nil && roomCfg.Store != nil {
		registerRoomTools(r, roomCfg, wd, NewPostToRoomWithAgents(roomCfg.Store, roomCfg.Dispatcher, roomCfg.ResponderSelector, roomCfg.AgentID, roomCfg.SessionID, wd.Root(), roomCfg.Agents))
	}
	return r
}

// registerRoomTools registers the room tools in the one order every registry
// variant shares; post is the variant's own SendMessage. A session invited into
// a sub-agent room (NoSpawn) gets neither InviteAgent nor WaitAgent: one level
// of sub-agents only. ReturnResult exists only for the session that owes a
// result, so no other session's tool list (and its prompt cache) changes.
func registerRoomTools(r *Registry, cfg *RoomConfig, wd *Workdir, post Tool) {
	workDir := wd.Root()
	if !cfg.NoSpawn {
		r.Register(newRoomInviteAgent(cfg, workDir))
	}
	r.Register(post)
	r.Register(NewLeaveRoom(cfg.Store, cfg.AgentID, cfg.SessionID))
	r.Register(NewCloseRoom(cfg.Store, cfg.AgentID, cfg.SessionID))
	r.Register(NewRoomStatus(cfg.Store, cfg.Events, cfg.Agents, cfg.SessionID))
	if !cfg.NoSpawn {
		r.Register(NewWaitAgentWith(cfg.Store, WaitAgentOptions{
			Live: NewSessionLiveState(cfg.Events), Yield: cfg.LaneYield, Settle: cfg.SettleResult, Spill: wd.Spill,
			WorkerWorktrees: cfg.WorkerWorktrees != nil, SharedTasks: cfg.SharedTasks != nil,
		}, cfg.AgentID, cfg.SessionID))
		// Right after WaitAgent: the rest of the inviting side's lifecycle.
		list := NewListAgents(cfg.Store, cfg.Events, cfg.AgentID, cfg.SessionID).(*listAgentsTool)
		list.worktrees = cfg.WorkerWorktrees != nil
		list.shared = cfg.SharedTasks != nil
		r.Register(list)
		r.Register(NewInterruptAgent(cfg.Store, cfg.Events, cfg.Control, cfg.AgentID, cfg.SessionID))
		r.Register(NewCloseAgent(cfg.Store, cfg.Events, cfg.Control, cfg.AgentID, cfg.SessionID))
		resume := NewResumeAgent(cfg.Store, cfg.Events, cfg.Dispatcher, cfg.Agents, cfg.AgentID, cfg.SessionID, workDir).(*resumeAgentTool)
		resume.turnID = cfg.TurnID
		resume.shared = cfg.SharedTasks
		r.Register(resume)
	}
	if cfg.ResultSchema != "" {
		r.Register(NewReturnResult(cfg.Store, cfg.SessionID, cfg.ResultSchema))
	}
}

func registerVaultTools(registry *Registry, readers []*vaultread.Reader) {
	for _, reader := range readers {
		if reader == nil {
			continue
		}
		registry.Register(NewVaultSearch(reader))
		registry.Register(NewVaultRead(reader))
		return
	}
}

// Register adds t. A duplicate name is a programming error (two tools fighting
// over one name would make dispatch ambiguous), so it panics rather than
// returning an error - registration happens at startup, not from user input.
func (r *Registry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Name()
	if name == "" {
		panic("tools: registered a tool with an empty name")
	}
	if _, dup := r.byName[name]; dup {
		panic(fmt.Sprintf("tools: duplicate tool name %q", name))
	}
	r.byName[name] = t
	r.order = append(r.order, name)
}

// RegisterDeferred adds t without putting it on the tool list (H2.9d): Get,
// TierOf and Dispatch find it by name, Schemas and Names leave it out. The
// model finds it with ToolSearch and calls it through CallTool
// (ResolveProxy). The native main chat's external MCP tools only, past a
// threshold (engine.ExternalTools). A duplicate name panics, as in Register.
func (r *Registry) RegisterDeferred(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Name()
	if name == "" {
		panic("tools: registered a tool with an empty name")
	}
	if _, dup := r.byName[name]; dup {
		panic(fmt.Sprintf("tools: duplicate tool name %q", name))
	}
	if r.deferred == nil {
		r.deferred = map[string]bool{}
	}
	r.byName[name] = t
	r.deferred[name] = true
}

// IsDeferred reports whether name was registered with RegisterDeferred.
func (r *Registry) IsDeferred(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.deferred[name]
}

// Deferred returns the deferred tools sorted by name: a fixed order whatever
// order they were registered in, because the ToolSearch catalog is built from
// it and rides on every request.
func (r *Registry) Deferred() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.deferred))
	for name := range r.deferred {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Tool, len(names))
	for i, name := range names {
		out[i] = r.byName[name]
	}
	return out
}

// RegisterAfter inserts t after an existing tool while preserving schema order.
func (r *Registry) RegisterAfter(anchor string, t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := t.Name()
	if name == "" {
		panic("tools: registered a tool with an empty name")
	}
	if _, dup := r.byName[name]; dup {
		panic(fmt.Sprintf("tools: duplicate tool name %q", name))
	}
	index := -1
	for i, registered := range r.order {
		if registered == anchor {
			index = i
			break
		}
	}
	if index < 0 {
		panic(fmt.Sprintf("tools: registration anchor %q not found", anchor))
	}
	r.byName[name] = t
	r.order = append(r.order, "")
	copy(r.order[index+2:], r.order[index+1:])
	r.order[index+1] = name
}

// Replace puts ts in place of the tool registered under name, in that order
// and at its position, and takes name out (H2.9f: the Task tools instead of
// TodoWrite). A missing name or a duplicate is a programming error, as in
// Register.
func (r *Registry) Replace(name string, ts ...Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	index := slices.Index(r.order, name)
	if index < 0 {
		panic(fmt.Sprintf("tools: replaced tool %q not found", name))
	}
	names := make([]string, 0, len(ts))
	for _, t := range ts {
		n := t.Name()
		if n == "" {
			panic("tools: registered a tool with an empty name")
		}
		if _, dup := r.byName[n]; (dup && n != name) || slices.Contains(names, n) {
			panic(fmt.Sprintf("tools: duplicate tool name %q", n))
		}
		names = append(names, n)
	}
	delete(r.byName, name)
	for _, t := range ts {
		r.byName[t.Name()] = t
	}
	r.order = slices.Concat(r.order[:index:index], names, r.order[index+1:])
}

// Get returns the tool registered under name. A legacy (pre-H1.2) name, bare
// or mcp__amadeus__-prefixed, resolves to the tool's current name: a session
// resumed from a log written before the rename replays tool_use blocks under
// read_file, bash and so on. The history is never rewritten; the call just
// has to land on the same tool.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if t, ok := r.byName[name]; ok {
		return t, true
	}
	t, ok := r.byName[CanonicalToolName(name)]
	return t, ok
}

// Names returns registered names in registration order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// Len returns how many tools are registered.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.order)
}

// Schemas returns every tool's schema in registration order - what a provider
// adapter puts in its request's tool list, and what the MCP server answers
// tools/list with.
func (r *Registry) Schemas() []Schema {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Schema, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.byName[name].Schema())
	}
	return out
}

// Dispatch executes call and returns its Result.
//
// An unknown tool name comes back as a normal failing Result, not a Go error:
// models do invent tool names, and that is a turn the loop should survive by
// telling the model which tools actually exist. The known names are listed
// (sorted, so the message is stable) because a model that guessed a name is
// usually one nudge away from the right one.
//
// A call that repeats an earlier one with the same arguments AND gets the same
// result back (repeatGuard) has a one-line warning appended to its Output;
// nothing else about the Result changes and nothing is refused. Safe for
// concurrent use.
func (r *Registry) Dispatch(ctx context.Context, call Call) Result {
	res, ran := r.dispatch(ctx, call)
	if n := r.repeats.observe(call, res); n >= repeatWarnAt {
		res.Output = withRepeatWarning(res.Output, n)
		if len(res.Content) > 0 {
			// A rich result reaches the bridge as its Content blocks, not
			// Output (mcpserver.toolResult), so the warning travels as one
			// more text block there. Copied: Content may be shared.
			line, _ := json.Marshal(map[string]string{"type": "text", "text": fmt.Sprintf(repeatWarning, n)})
			res.Content = append(append([]json.RawMessage(nil), res.Content...), line)
		}
	}
	// After the repeat guard: it compares what the tool said, and a hook that
	// words itself differently each time must not hide a repeat.
	if ran {
		res = r.afterTool(ctx, call, res)
	}
	return res
}

// A tool that panics does not take the process down: the panic is logged
// with its stack and becomes an error Result the model can read. A panic in
// one tool is a bug in that tool; without this it ended every session of the
// gateway whenever it happened on a goroutine net/http does not recover
// (the MCP server answers a streamed tools/call from one), and left their
// background jobs orphaned.
//
// ran says whether the tool itself was run: not for an unknown name or a call
// the guard or the lease refused.
func (r *Registry) dispatch(ctx context.Context, call Call) (res Result, ran bool) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("tools: %s aracı paniğe düştü (çağrı %s): %v\n%s", call.Name, call.ID, p, debug.Stack())
			res = Result{
				Output:  fmt.Sprintf("%s aracı beklenmedik bir hatayla durdu; bu çağrının sonucu yok (%v)", call.Name, p),
				IsError: true,
			}
		}
	}()
	t, ok := r.Get(call.Name)
	if !ok {
		known := r.Names()
		sort.Strings(known)
		return Fail(ClassInvalidInput, "bilinmeyen araç %q; mevcut araçlar: %v", call.Name, known), false
	}
	r.mu.RLock()
	guard, lease := r.guard, r.lease
	r.mu.RUnlock()
	if guard != nil {
		if res, refuse := guard(call); refuse {
			return res, false
		}
	}
	if lease != nil {
		leased, finish, refusal, refuse := lease(ctx, call)
		if refuse {
			return refusal, false
		}
		ctx = leased
		// Runs before the recover above (deferred earlier), so a panicking tool
		// still gives its lease back.
		defer func() { res = finish(res) }()
	}

	input := call.Input
	if len(input) == 0 {
		// A provider that sends no arguments at all is indistinguishable from
		// one that sends {}; normalizing here keeps every tool's unmarshal
		// path from having to special-case empty input.
		input = json.RawMessage("{}")
	}
	// Set before the call: a tool that panics did run.
	ran = true
	res = t.Execute(context.WithValue(ctx, toolCallIDKey{}, call.ID), input)
	// A call cut short (the turn's cancel, or the lease taken back) gets no
	// PostToolUse hook: nothing may hold its result up.
	return res, ctx.Err() == nil
}

// Bind call identities to the durable parent turn. CLI transports may restart
// request numbering in each turn of the same session.
func newRoomInviteAgent(cfg *RoomConfig, workDir string) Tool {
	invite := NewInviteAgentWithBrands(cfg.Store, cfg.Dispatcher, cfg.Agents, cfg.BrandAccounts, cfg.AgentID, cfg.SessionID, workDir, cfg.MaxTurns, cfg.MaxCostUSD, cfg.PreApproved).(*inviteAgentTool)
	invite.turnID, invite.origin = cfg.TurnID, cfg.Origin
	invite.worktrees = cfg.WorkerWorktrees
	invite.shared = cfg.SharedTasks
	return invite
}
