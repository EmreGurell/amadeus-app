package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/gwtemp"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// The Explore tool (H6.3a, the gateway's -explore flag): the gateway's side of
// it. The tool and the engine pick the model, seat the worker and read its
// result; this file queues the worker's turn, tells the engine which accounts
// are cooling, and closes a worker turn a restart left behind.

// EnableExplore turns Explore on. Called once at start, before any turn is
// built, so a session's tool list never changes.
func (d *HarnessDeps) EnableExplore() {
	if d == nil || d.Engine == nil || d.Engine.Room == nil || d.Events == nil {
		return
	}
	var cooldowns accountCooldowns
	if d.Router != nil {
		cooldowns = routerCooldowns(d.Router)
	}
	deps := &engine.ExploreDeps{
		Gate:       tools.NewExploreGate(),
		Dispatcher: exploreDispatcher{events: d.Events, deps: d},
	}
	if cooldowns != nil {
		deps.Cooling = func(id string) bool { return coolingDown(cooldowns, id) }
		deps.AccountFailed = func(id string, f tools.ExploreFailure) {
			if f.Class == tools.ExploreFailAccountGone {
				return // not a state the account heals from by waiting
			}
			// The cooldown rule a native chat's account failure already has:
			// the server's own wait hint when it gave one, else the class's.
			cooldowns.MarkAccountCooldown(id, nativeCooldown(harness.AccountFailure{AccountID: id, Class: f.Class, RetryAfter: f.RetryAfter}))
		}
	}
	d.Engine.Explore = deps
	// The one rule that tells a search worker from a real agent that happens to
	// be called explore-<something>: the room store asks it for its deliveries,
	// wakes and agent tools.
	agentsTable := d.Engine.Agents
	d.Engine.Room.SetAgentHidden(func(id string) bool { return tools.IsExploreWorker(agentsTable, id) })
}

// StopExplore ends the background cleanups of the searches that handed their
// result in (the gateway's shutdown): each stops its worker at once instead of
// waiting for it to end, and the call waits a short, bounded time for them. A
// no-op when explore is off.
func StopExplore(d *HarnessDeps) {
	if gate := d.exploreGate(); gate != nil {
		gate.Shutdown(exploreShutdownWait)
	}
}

// exploreShutdownWait bounds how long the shutdown waits for the cleanups.
const exploreShutdownWait = 5 * time.Second

// exploreOrigin is the origin the gateway writes on a worker's queued turn: the
// room transport plus the mark. Only exploreDispatcher writes it; every HTTP
// entry point writes its own fixed origin, so a caller cannot.
func exploreOrigin() json.RawMessage {
	return mustJSON(map[string]any{"transport": "room", "explore": true})
}

// exploreWebOrigin is exploreOrigin for an internet search's worker (H3.5a): the
// same mark plus where=web, written only by exploreDispatcher.
func exploreWebOrigin() json.RawMessage {
	return mustJSON(map[string]any{"transport": "room", "explore": true, "where": tools.ExploreWhereWeb})
}

// isExploreWebCommand says the queued command is an internet search worker's turn:
// a search worker's (isExploreCommand) whose server-written origin carries
// where=web. The payload is never read for it.
func isExploreWebCommand(cmd sessionlog.Command) bool {
	if !isExploreCommand(cmd) {
		return false
	}
	var origin struct {
		Where string `json:"where"`
	}
	return json.Unmarshal(cmd.Origin, &origin) == nil && origin.Where == tools.ExploreWhereWeb
}

// EnableExploreWeb turns on where=web for Explore (the gateway's -explore-web,
// H3.5a). It needs EnableExplore to have run: without Explore there is nothing
// to add it to. Called once at start, so a session's tool list never changes.
func (d *HarnessDeps) EnableExploreWeb() {
	if d == nil || d.Engine == nil || d.Engine.Explore == nil {
		return
	}
	d.Engine.Explore.Web = true
}

// exploreWebDirOf is the throwaway directory of a web worker's queued turn, or ""
// when the command is not one's or the path is not one the Explore tool made: a
// directory named explore-web-* directly inside the gateway's own private
// temporary directory. The payload is the gateway's own (a server actor wrote
// it), but a path is only ever removed when it has that exact shape.
func exploreWebDirOf(cmd sessionlog.Command) string {
	if !isExploreWebCommand(cmd) {
		return ""
	}
	var body harnessStreamRequest
	if json.Unmarshal(cmd.Payload, &body) != nil {
		return ""
	}
	dir := filepath.Clean(body.WorkDir)
	if !filepath.IsAbs(dir) {
		return ""
	}
	if ok, _ := filepath.Match("explore-web-*", filepath.Base(dir)); !ok {
		return ""
	}
	if !strings.HasPrefix(filepath.Base(filepath.Dir(dir)), gwtemp.Prefix) {
		return ""
	}
	return dir
}

// isExploreCommand says the queued command is a search worker's turn: the
// server-written mark on its origin, from a server actor. Neither the agent table
// nor the payload (which an HTTP caller shapes) is read.
func isExploreCommand(cmd sessionlog.Command) bool {
	if cmd.ActorKind != sessionlog.ActorServer {
		return false
	}
	var origin struct {
		Transport string `json:"transport"`
		Explore   bool   `json:"explore"`
	}
	return json.Unmarshal(cmd.Origin, &origin) == nil && origin.Transport == "room" && origin.Explore
}

// exploreClaudeEnv is the environment only a Claude search worker's process
// gets: the CLI loads no CLAUDE.md files (the project's own instruction file is
// not part of a worker's prompt), next to exploreClaudeIsolationArgs.
func exploreClaudeEnv() []string {
	return []string{"CLAUDE_CODE_DISABLE_CLAUDE_MDS=1"}
}

// exploreFailureFromError is the class of a worker turn's error, from the types
// the code already has: a typed provider failure (harness.FailoverClass: its
// limit, payment or credential statuses, with the server's Retry-After) and the
// engine's account refusal. The text of an error is never read: what cannot be
// classified is not the account's fault.
func exploreFailureFromError(err error) (tools.ExploreFailure, bool) {
	if err == nil {
		return tools.ExploreFailure{}, false
	}
	if class, ok := harness.FailoverClass(err); ok {
		var pe *harness.ProviderError
		f := tools.ExploreFailure{Class: class}
		if errors.As(err, &pe) {
			f.RetryAfter = pe.RetryAfter
		}
		return f, true
	}
	if errors.Is(err, engine.ErrExploreAccount) {
		return tools.ExploreFailure{Class: tools.ExploreFailAccountGone}, true
	}
	return tools.ExploreFailure{}, false
}

// exploreFailureFromEvent is the class of a bridged Claude turn's terminal error
// event: the router's structured usage limit (CodeUsageLimit, with its class and
// the reset time when the provider or the usage service said it) and the Claude
// CLI's typed authentication_failed.
func exploreFailureFromEvent(ev router.StreamEvent) (tools.ExploreFailure, bool) {
	if ev.Type != "error" {
		return tools.ExploreFailure{}, false
	}
	switch ev.Code {
	case router.CodeUsageLimit:
		class := harness.FailoverRateLimited
		if ev.ErrorClass == harness.FailoverQuotaExhausted {
			class = harness.FailoverQuotaExhausted
		}
		f := tools.ExploreFailure{Class: class}
		// An estimate is the router's own guess, already in its cooldown.
		if !ev.RetryAt.IsZero() && ev.RetrySource != router.RetrySourceEstimate {
			f.RetryAfter = max(0, time.Until(ev.RetryAt))
		}
		return f, true
	case "authentication_failed":
		return tools.ExploreFailure{Class: harness.FailoverAuth}, true
	}
	return tools.ExploreFailure{}, false
}

// noteExploreEvent tells the Explore call how a worker's bridged turn failed.
// A no-op for any session that is not a live search's.
func (d *HarnessDeps) noteExploreEvent(sessionID string, ev router.StreamEvent) {
	if gate := d.exploreGate(); gate != nil {
		if f, ok := exploreFailureFromEvent(ev); ok {
			gate.NoteFailure(sessionID, f)
		}
	}
}

// noteExploreError is noteExploreEvent for the error a worker's turn ended on.
func (d *HarnessDeps) noteExploreError(sessionID string, err error) {
	if gate := d.exploreGate(); gate != nil {
		if f, ok := exploreFailureFromError(err); ok {
			gate.NoteFailure(sessionID, f)
		}
	}
}

// rejectExploreAgentID refuses a caller-supplied search worker id. A real agent
// record with that id keeps working as any agent.
func rejectExploreAgentID(deps *HarnessDeps, agentID string) error {
	var table *agents.Table
	if deps != nil && deps.Engine != nil {
		table = deps.Engine.Agents
	}
	if !tools.IsExploreWorker(table, agentID) {
		return nil
	}
	return fmt.Errorf("%q kimliği arama işçilerine ayrılmış", tools.ExploreIDPrefix)
}

// exploreClaudeIsolationArgs keeps a Claude search worker from reading the
// project's CLAUDE.md, user settings, slash commands or the browser: its prompt
// holds the task and nothing of the main chat.
func exploreClaudeIsolationArgs() []string {
	return []string{"--setting-sources", "", "--disable-slash-commands", "--no-chrome"}
}

// exploreGate is the gate of the running searches (nil: explore is off).
func (d *HarnessDeps) exploreGate() *tools.ExploreGate {
	if d == nil || d.Engine == nil || d.Engine.Explore == nil {
		return nil
	}
	return d.Engine.Explore.Gate
}

// exploreDispatcher queues a worker's turn on the same inbox every room turn
// uses. The chosen account and model travel in the payload.
type exploreDispatcher struct {
	events *sessionlog.Store
	deps   *HarnessDeps
}

func (e exploreDispatcher) DispatchExplore(ctx context.Context, x tools.ExploreDispatch) error {
	if e.events == nil {
		return fmt.Errorf("httpapi: explore kuyruğu yapılandırılmamış")
	}
	commandID, turnID := roomKeyIDs(x.Key)
	body := harnessStreamRequest{
		AgentID: x.AgentID, AccountID: x.AccountID, Model: x.Model,
		SessionID: x.SessionID, WorkDir: x.WorkDir, Prompt: x.Prompt, MaxTurns: x.MaxTurns,
		CommandID: commandID, TurnID: turnID,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("httpapi: explore turu kodlanamadı: %w", err)
	}
	origin := exploreOrigin()
	if x.Where == tools.ExploreWhereWeb {
		origin = exploreWebOrigin()
	}
	_, err = e.events.Enqueue(ctx, sessionlog.Command{
		ID: commandID, SessionID: x.SessionID, Type: "turn.start",
		ActorKind: sessionlog.ActorServer, ActorID: x.AgentID,
		Origin: origin, Payload: payload,
	}, time.Time{})
	if err != nil && !errors.Is(err, sessionlog.ErrCommandConflict) {
		return fmt.Errorf("httpapi: explore turu kuyruğa alınamadı: %w", err)
	}
	return nil
}

// abandonStaleExplore stops a queued or half-finished search worker turn the
// gateway no longer has a search for (it died mid-search: the gate is in
// memory, so after a restart nothing is live). The turn is not re-run: the
// participant leaves and the result it owed is closed. It reports whether the
// turn was one of those.
func (d *HarnessDeps) abandonStaleExplore(ctx context.Context, cmd sessionlog.Command, sessionID string) (bool, error) {
	// Only a turn the gateway marked as a worker's is closed here; the agent
	// table is not asked, so a real agent's open job is never taken for a leftover.
	if d == nil || d.Engine == nil || !isExploreCommand(cmd) {
		return false, nil
	}
	if gate := d.exploreGate(); gate != nil && gate.Live(sessionID) {
		return false, nil
	}
	// A web search that died with the gateway leaves its empty directory behind.
	if dir := exploreWebDirOf(cmd); dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("httpapi: bayat arama işçisinin geçici dizini silinemedi (session %s)", sessionID)
		}
	}
	if d.Engine != nil && d.Engine.Room != nil {
		store := d.Engine.Room
		member, found, err := store.ParticipantForSession(ctx, sessionID)
		if err != nil {
			log.Printf("httpapi: bayat arama işçisi okunamadı (session %s): %v", sessionID, err)
		} else if found {
			if _, err := store.CloseResult(ctx, member.RoomID, member.AgentID, room.ResultFailed, "gateway yeniden başladı, arama çalıştırılmadı", ""); err != nil {
				log.Printf("httpapi: bayat arama sonucu kapatılamadı (session %s): %v", sessionID, err)
			}
			if row, ok, err := store.ResultFor(ctx, member.RoomID, member.AgentID); err == nil && ok {
				if _, err := store.MarkCollected(ctx, []room.ResultKey{row.Key()}); err != nil {
					log.Printf("httpapi: bayat arama sonucu toplanmış işaretlenemedi (session %s): %v", sessionID, err)
				}
			}
			if _, err := store.Leave(ctx, member.RoomID, member.AgentID, "gateway yeniden başladı"); err != nil {
				log.Printf("httpapi: bayat arama işçisi odadan çıkarılamadı (session %s): %v", sessionID, err)
			}
		}
	}
	return true, sessionworker.Permanent(fmt.Errorf("httpapi: arama işçisi yeniden başlatmada çalıştırılmaz"))
}
