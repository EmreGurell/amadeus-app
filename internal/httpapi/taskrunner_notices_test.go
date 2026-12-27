package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/taskrunner"
)

// H7.3e-3b: NotifyUser in an automation's run, through the real runner, its
// executor and a loop's room, against a fake tasks backend. The notice goes to
// the backend; nothing else of the delivery tools is there.

// automationBackend serves one claim and answers the notices of its run as the
// real backend does (POST /tasks/:id/deliveries): only to the credential and
// runner that claimed the task, and once per id.
type automationBackend struct {
	url string

	mu         sync.Mutex
	claim      map[string]any // taken by the first claim
	owner      string         // Authorization and runner_id of the claim
	statuses   []string
	output     string
	failure    string
	posts      []automationNotice
	kept       []automationNotice
	mismatches int
	// refuse, when set, is the status and code of every notice's answer.
	refuse     int
	refuseCode string
	terminal   chan struct{}

	// hold, when set before the runner starts, keeps every notice's request
	// without an answer until it is closed or the client leaves; held tells of
	// each.
	hold chan struct{}
	held chan struct{}
}

type automationNotice struct {
	RunnerID string `json:"runner_id"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	At       string `json:"at"`
}

func newAutomationBackend(t *testing.T, f *deliveryFixture, claim map[string]any) *automationBackend {
	t.Helper()
	b := &automationBackend{claim: claim, terminal: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b.hold != nil && r.URL.Path == "/tasks/1/deliveries" {
			// Read to its end, so that the server sees the client leave.
			_, _ = io.Copy(io.Discard, r.Body)
			b.held <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-b.hold:
			}
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		answer := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		who := func(runnerID string) string { return r.Header.Get("Authorization") + "|" + runnerID }
		switch {
		case r.URL.Path == "/tasks/claim":
			if b.claim == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var body struct {
				RunnerID string `json:"runner_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			b.owner = who(body.RunnerID)
			answer(http.StatusOK, b.claim)
			b.claim = nil
		case r.URL.Path == "/tasks/1/deliveries" && r.Method == http.MethodPost:
			var n automationNotice
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&n); err != nil {
				answer(http.StatusBadRequest, map[string]any{"message": err.Error()})
				return
			}
			if who(n.RunnerID) != b.owner {
				b.mismatches++
				answer(http.StatusForbidden, map[string]any{"code": "runner_identity_mismatch"})
				return
			}
			b.posts = append(b.posts, n)
			if b.refuse != 0 {
				answer(b.refuse, map[string]any{"code": b.refuseCode})
				return
			}
			if !slices.ContainsFunc(b.kept, func(k automationNotice) bool { return k.ID == n.ID }) {
				b.kept = append(b.kept, n)
			}
			answer(http.StatusOK, map[string]any{"id": n.ID, "chat_session_id": 12, "message_id": "routine-notice:34:" + n.ID})
		case r.URL.Path == "/tasks/9":
			answer(http.StatusOK, map[string]any{"id": 9, "worktree_path": f.workDir})
		case r.URL.Path == "/tasks/1" && r.Method == http.MethodPatch:
			var p struct {
				Status       string  `json:"status"`
				Output       *string `json:"output"`
				ErrorMessage string  `json:"error_message"`
			}
			_ = json.NewDecoder(r.Body).Decode(&p)
			if p.Status != "" {
				b.statuses = append(b.statuses, p.Status)
			}
			if p.Output != nil {
				b.output = *p.Output
			}
			if p.Status == "done" || p.Status == "error" {
				b.failure = p.ErrorMessage
				select {
				case <-b.terminal:
				default:
					close(b.terminal)
				}
			}
			answer(http.StatusOK, map[string]any{"id": 1})
		default:
			answer(http.StatusOK, map[string]any{})
		}
	}))
	t.Cleanup(srv.Close)
	b.url = srv.URL
	return b
}

func (b *automationBackend) seen() (posts, kept []automationNotice, statuses []string, failure string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.posts), slices.Clone(b.kept), slices.Clone(b.statuses), b.failure
}

// startRunner runs a task runner over f and b until the returned stop, or the
// test's end; with it, the queue's worker the loop rooms need.
func (f *deliveryFixture) startRunner(t *testing.T, b *automationBackend, change ...func(*taskrunner.Config)) (stop func()) {
	t.Helper()
	rooms := &RoomsDeps{Store: f.rooms, Dispatcher: NewRoomDispatcherWithRooms(f.events, f.rooms, f.deps.Engine.Accounts), Agents: f.deps.Engine.Agents, Events: f.events,
		WorktreeBaseDir: t.TempDir(), MaxTurns: room.DefaultMaxTurns, MaxCostUSD: room.DefaultMaxCostUSD}
	cfg := taskrunner.Config{
		SourceURL: b.url, Token: "task-token", RunnerID: "runner-1", RunnerLabel: "sunucu", PollInterval: 10 * time.Millisecond,
		Executor: &taskrunner.GatewayExecutor{Router: f.deps.Router, Engine: f.deps.Engine, Broker: f.broker,
			Conversations: f.conversations, WorkDir: f.workDir},
		Rooms: NewTaskRunnerRoomClient(rooms, []string{f.base}, f.deps), NotifyUserOff: f.deps.NotifyUserOff,
	}
	for _, c := range change {
		c(&cfg)
	}
	runner, err := taskrunner.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); runner.Run(ctx) }()
	go func() { defer wg.Done(); _ = f.deps.RunWorker(ctx, "automation-test") }()
	var once sync.Once
	stop = func() { once.Do(func() { cancel(); wg.Wait() }) }
	t.Cleanup(stop)
	return stop
}

func singleClaim(agent string, extra map[string]any) map[string]any {
	claim := map[string]any{"id": 1, "prompt": "işi yap", "session_id": "oto-1", "mode": "single", "requested_agent_id": agent}
	for k, v := range extra {
		claim[k] = v
	}
	return claim
}

func loopClaim(agent string, extra map[string]any) map[string]any {
	claim := map[string]any{"id": 1, "prompt": "işi yap", "session_id": "oto-1", "mode": "loop", "target_agent_id": agent, "continue_of_task_id": 9}
	for k, v := range extra {
		claim[k] = v
	}
	return claim
}

var allowed = map[string]any{"rule_id": 7, "notify": map[string]any{"allowed": true}}

// loopSession is agentID's session in the automation's room.
func loopSession(agentID string) string { return room.SessionIDFor("room-oto-1", agentID) }

// addBridgeAgents adds an agent of each CLI brand. A Codex agent's turn writes
// its profile under the accounts' folder and looks at the home folder's skills:
// both are the test's.
func (f *deliveryFixture) addBridgeAgents(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	for _, account := range []string{"claude-1", "codex-1"} {
		if err := os.Mkdir(filepath.Join(base, account), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.deps.Router = prefixRouter(t, f.cli, router.WithAgents(f.deps.Engine.Agents), router.WithAccountsConfigBaseDir(base))
	for _, brand := range []string{"claude", "codex"} {
		if err := f.deps.Engine.Agents.Add(agents.Agent{ID: brand + "-ajan", Name: brand, Brand: brand, Engine: agents.EngineBridge, AccountID: brand + "-1"}); err != nil {
			t.Fatal(err)
		}
	}
}

func waitTerminal(t *testing.T, b *automationBackend) {
	t.Helper()
	select {
	case <-b.terminal:
	case <-time.After(20 * time.Second):
		t.Fatal("the task did not end")
	}
}

// offeredTo are the delivery tools the first turn of agent was offered.
func (f *deliveryFixture) offeredTo() []string {
	if f.model.count() > 0 {
		return offeredDeliveries(f.nativeTools(0))
	}
	lists, _ := f.cli.offered()
	if len(lists) == 0 {
		return nil
	}
	return offeredDeliveries(lists[0])
}

// Which runs have the tool: an automation the backend allows, on either path,
// and NotifyUser alone.
func TestAutomationNotifyUserTool(t *testing.T) {
	for _, mode := range []string{"single", "loop"} {
		for _, tc := range []struct {
			name  string
			extra map[string]any
			off   bool
			want  bool
		}{
			{"allowed", allowed, false, true},
			{"an older backend", nil, false, false},
			{"not allowed", map[string]any{"rule_id": 7, "notify": map[string]any{"allowed": false, "reason": "delivery_target_not_chat"}}, false, false},
			{"no rule", map[string]any{"rule_id": nil, "notify": map[string]any{"allowed": true}}, false, false},
			{"-notify-user=false", allowed, true, false},
		} {
			for _, agent := range []string{"coder", "claude-ajan", "codex-ajan"} {
				if mode == "single" && agent != "coder" {
					continue // the CLI path has no bridge: TestAutomationCLIRunHasNoBridge
				}
				t.Run(mode+" "+tc.name+" "+agent, func(t *testing.T) {
					f := newDeliveryFixture(t)
					f.addBridgeAgents(t)
					f.deps.NotifyUserOff = tc.off
					claim := singleClaim(agent, tc.extra)
					if mode == "loop" {
						claim = loopClaim(agent, tc.extra)
					}
					b := newAutomationBackend(t, f, claim)
					stop := f.startRunner(t, b)
					if mode == "loop" {
						waitForCompletedTurns(t, f.events, loopSession(agent), 1)
					} else {
						waitTerminal(t, b)
					}
					stop()
					want := []string{}
					if tc.want {
						want = []string{tools.ToolNotifyUser}
					}
					if got := f.offeredTo(); !slices.Equal(got, want) {
						t.Fatalf("offered %v, want %v", got, want)
					}
				})
			}
		}
	}
}

// The notice is in the backend's hands while the task runs, masked, under the
// claim's own credential; the task's status does not move for it.
func TestAutomationNoticeReachesTheBackend(t *testing.T) {
	input := `{"title":"Durum","message":"yarısı bitti\ntoken=SAHTE0000SAHTE0000"}`
	for _, tc := range []struct{ mode, agent string }{{"single", "coder"}, {"loop", "coder"}, {"loop", "claude-ajan"}, {"loop", "codex-ajan"}} {
		t.Run(tc.mode+" "+tc.agent, func(t *testing.T) {
			f := newDeliveryFixture(t, toolTurn(tools.ToolNotifyUser, input), finalTurn("rapor hazır"))
			f.addBridgeAgents(t)
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolNotifyUser, input}}})
			claim := singleClaim(tc.agent, allowed)
			if tc.mode == "loop" {
				claim = loopClaim(tc.agent, allowed)
			}
			b := newAutomationBackend(t, f, claim)
			stop := f.startRunner(t, b)
			if tc.mode == "loop" {
				waitForCompletedTurns(t, f.events, loopSession(tc.agent), 1)
			} else {
				waitTerminal(t, b)
			}
			posts, _, statuses, failure := b.seen()
			stop()
			if len(posts) != 1 || b.mismatches != 0 {
				t.Fatalf("notices %+v, %d under another identity", posts, b.mismatches)
			}
			n := posts[0]
			if n.RunnerID != "runner-1" || n.Type != "notice" || n.Title != "Durum" || !strings.HasPrefix(n.Message, "yarısı bitti token=") ||
				strings.Contains(n.Message, "SAHTE0000") || !regexp.MustCompile(`^ntc_[0-9a-f]{16}$`).MatchString(n.ID) {
				t.Fatalf("notice %+v", n)
			}
			if at, err := time.Parse(time.RFC3339Nano, n.At); err != nil || !strings.HasSuffix(n.At, "Z") || time.Since(at) > time.Minute {
				t.Fatalf("at %q (%v)", n.At, err)
			}
			if slices.Contains(statuses, "paused") || slices.Contains(statuses, "error") || failure != "" {
				t.Fatalf("statuses %v, %q", statuses, failure)
			}
			if tc.mode == "single" {
				if !slices.Equal(statuses, []string{"done"}) || b.output == "" || !strings.HasPrefix(b.output, "rapor hazır") {
					t.Fatalf("statuses %v, output %q", statuses, b.output)
				}
				messages := f.model.request(1).Messages
				if last := messages[len(messages)-1]; last.Role != "tool" || !strings.Contains(last.Content, `{"delivered":true}`) {
					t.Fatalf("the model was told %+v", last)
				}
				return
			}
			// The room's log has the call, masked, and no delivery of its own.
			events := f.log(t, loopSession(tc.agent))
			if out := toolOutputs(t, events); len(out) != 1 || out[0].IsError || !strings.Contains(out[0].Output, `"delivered":true`) {
				t.Fatalf("result %+v", out)
			}
			if sent := deliveriesOf(t, events); len(sent) != 0 {
				t.Fatalf("in the room's log %+v", sent)
			}
			if text := logText(events); strings.Contains(text, "SAHTE0000") {
				t.Fatalf("raw arguments in the log:\n%s", text)
			}
		})
	}
}

// A refusal is the call's alone: the 409 that ends a task elsewhere ends
// nothing here, and an older backend's 404 is no delivery.
func TestAutomationNoticeRefusalLeavesTheTask(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{409, "task_not_running"}, {409, "task_not_owned"}, {403, "runner_identity_mismatch"}, {429, "run_notice_limit"}, {404, ""}} {
		t.Run(http.StatusText(tc.status)+" "+tc.code, func(t *testing.T) {
			f := newDeliveryFixture(t, toolTurn(tools.ToolNotifyUser, `{"message":"yarısı bitti"}`), finalTurn("rapor hazır"))
			b := newAutomationBackend(t, f, singleClaim("coder", allowed))
			b.refuse, b.refuseCode = tc.status, tc.code
			f.startRunner(t, b)
			waitTerminal(t, b)
			posts, _, statuses, failure := b.seen()
			if len(posts) != 1 || !slices.Equal(statuses, []string{"done"}) || failure != "" {
				t.Fatalf("notices %+v, statuses %v, %q", posts, statuses, failure)
			}
			messages := f.model.request(1).Messages
			if last := messages[len(messages)-1]; strings.Contains(last.Content, `"delivered":true`) || !strings.Contains(last.Content, "bildirim iletilemedi") {
				t.Fatalf("the model was told %+v", last)
			}
		})
	}
}

// Nobody is there to answer: a person's ask rule for NotifyUser is a refusal
// in a run, not a card that pauses the task or parks the room.
func TestAutomationNoticeOpensNoCard(t *testing.T) {
	for _, tc := range []struct{ mode, agent string }{{"single", "coder"}, {"loop", "coder"}, {"loop", "claude-ajan"}} {
		t.Run(tc.mode+" "+tc.agent, func(t *testing.T) {
			f := newDeliveryFixture(t, toolTurn(tools.ToolNotifyUser, `{"message":"yarısı bitti"}`), finalTurn("rapor hazır"))
			f.addBridgeAgents(t)
			f.deps.Engine.Rules = askRules(t)
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolNotifyUser, `{"message":"yarısı bitti"}`}}})
			claim := singleClaim(tc.agent, allowed)
			if tc.mode == "loop" {
				claim = loopClaim(tc.agent, allowed)
			}
			b := newAutomationBackend(t, f, claim)
			stop := f.startRunner(t, b)
			if tc.mode == "loop" {
				waitForCompletedTurns(t, f.events, loopSession(tc.agent), 1)
				for _, ev := range f.log(t, loopSession(tc.agent)) {
					if ev.Type == sessionlog.ApprovalAsked {
						t.Fatalf("a card: %s", ev.Payload)
					}
				}
			} else {
				waitTerminal(t, b)
			}
			posts, _, statuses, _ := b.seen()
			stop()
			if len(posts) != 0 || slices.Contains(statuses, "paused") {
				t.Fatalf("notices %+v, statuses %v", posts, statuses)
			}
		})
	}
}

// Everyone in the run's room may leave a notice; once the run is over, the
// room's link is gone. Other rooms are as they were (TestDeliveryToolsByTurnKind).
func TestAutomationRoomLink(t *testing.T) {
	f := newDeliveryFixture(t)
	b := newAutomationBackend(t, f, loopClaim("coder", allowed))
	stop := f.startRunner(t, b)
	waitForCompletedTurns(t, f.events, loopSession("coder"), 1)
	invite := func(id string) string {
		if _, err := f.rooms.Invite(context.Background(), "room-oto-1", id, loopSession(id), "görev"); err != nil {
			t.Fatal(err)
		}
		return loopSession(id)
	}
	offered := func(agent, session, turn string) []string {
		t.Helper()
		n := f.model.count()
		if err := <-f.attempt(t, f.command(t, agent, session, turn), 1, 1); err != nil {
			t.Fatal(err)
		}
		return offeredDeliveries(f.nativeTools(n))
	}
	if got := offered("reader", invite("reader"), "t-r"); !slices.Equal(got, []string{tools.ToolNotifyUser}) {
		t.Fatalf("an invited participant: %v", got)
	}
	// Beside the run: a group room, which has its own three (H7.3e-2a) and not
	// the run's, and a turn of no room.
	f.open(t, "rm-grup", "rm-grup.pilot", room.KindGroup)
	if got := offered("reader", room.SessionIDFor("rm-grup", "reader"), "t-g"); !slices.Equal(got, deliveryTools) {
		t.Fatalf("a group room: %v", got)
	}
	if got := offered("reader", "odasiz", "t-o"); len(got) != 0 {
		t.Fatalf("a turn of no room: %v", got)
	}
	stop()
	f.deps.taskRoomsMu.Lock()
	defer f.deps.taskRoomsMu.Unlock()
	if len(f.deps.taskRooms) != 0 {
		t.Fatalf("links left: %v", f.deps.taskRooms)
	}
}

// A room turn that failed and runs again from its beginning does not ask for
// the same notice a second time, however often its model says it.
func TestAutomationRetriedTurnKeepsOneNotice(t *testing.T) {
	again := toolTurn(tools.ToolNotifyUser, `{"message":"başladım"}`)
	f := newDeliveryFixture(t, again, `{"error":"model bozuk"}`+"\n", again, again, finalTurn("bitti"))
	b := newAutomationBackend(t, f, loopClaim("coder", allowed))
	f.startRunner(t, b)
	waitForCompletedTurns(t, f.events, loopSession("coder"), 1)
	posts, _, _, _ := b.seen()
	if len(posts) != 1 || f.model.count() != 5 {
		t.Fatalf("asked for %+v after %d model calls", posts, f.model.count())
	}
	// Every call was answered as delivered, the later ones with no 20 s wait.
	out := toolOutputs(t, f.log(t, loopSession("coder")))
	if len(out) != 3 {
		t.Fatalf("results %+v", out)
	}
	for _, r := range out {
		if r.IsError || !strings.Contains(r.Output, `"delivered":true`) {
			t.Fatalf("result %+v", r)
		}
	}
}

// A room's turn that ends while the backend holds its notice's request does not
// wait for it: stopped on either engine, or left by its CLI.
func TestAutomationTurnEndCutsTheNoticeRequest(t *testing.T) {
	call := goalBridgeCall{tools.ToolNotifyUser, `{"message":"yarısı bitti"}`}
	for _, tc := range []struct{ name, agent string }{{"stopped", "reader"}, {"stopped", "claude-ajan"}, {"left", "codex-ajan"}} {
		t.Run(tc.name+" "+tc.agent, func(t *testing.T) {
			f := newDeliveryFixture(t, finalTurn("hazır"), toolTurn(call.name, call.input))
			f.addBridgeAgents(t)
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{call}})
			b := newAutomationBackend(t, f, loopClaim("coder", allowed))
			b.hold, b.held = make(chan struct{}), make(chan struct{}, 8)
			if tc.name == "left" {
				base := t.TempDir()
				if err := os.Mkdir(filepath.Join(base, "codex-1"), 0o700); err != nil {
					t.Fatal(err)
				}
				f.deps.Router = prefixRouter(t, &leavingCLI{goalBridgeCLI: f.cli, call: call, asked: func() { <-b.held }},
					router.WithAgents(f.deps.Engine.Agents), router.WithAccountsConfigBaseDir(base))
			}
			t.Cleanup(func() { close(b.hold) })
			f.startRunner(t, b)
			waitForCompletedTurns(t, f.events, loopSession("coder"), 1)
			// The run's own turn still writes its usage to the room here.
			if !f.deps.waitSessionsIdle(context.Background(), []string{loopSession("coder")}, 5*time.Second) {
				t.Fatal("the run's first turn did not end")
			}
			if _, err := f.rooms.Invite(context.Background(), "room-oto-1", tc.agent, loopSession(tc.agent), "görev"); err != nil {
				t.Fatal(err)
			}
			done := f.attempt(t, f.command(t, tc.agent, loopSession(tc.agent), "t-dur"), 1, 1)
			if tc.name == "stopped" {
				select {
				case <-b.held:
				case err := <-done:
					t.Fatalf("the turn ended with no notice: %v", err)
				}
				if w := f.do(t, http.MethodPost, "/v1/harness/turns/t-dur/interrupt", ""); w.Code != http.StatusAccepted {
					t.Fatalf("interrupt %d %s", w.Code, w.Body.String())
				}
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second): // half of one request's own bound
				t.Fatal("the turn's end waits for the request")
			}
			if len(b.held) != 0 {
				t.Fatalf("%d more requests", len(b.held))
			}
		})
	}
}

// A turn of the run's room that goes on after an approval has the tool it had,
// and a call that outlives its turn sends nothing.
func TestAutomationRoomTurnEnds(t *testing.T) {
	f := newDeliveryFixture(t)
	b := newAutomationBackend(t, f, loopClaim("coder", allowed))
	f.startRunner(t, b)
	waitForCompletedTurns(t, f.events, loopSession("coder"), 1)
	f.roomID = "room-oto-1"

	n, err := f.deps.taskRoomNotices(context.Background(), loopSession("coder"), "t-gec")
	if err != nil || n == nil {
		t.Fatalf("notices %v, %v", n, err)
	}
	var req engine.Request
	n.bind(&req, false)
	notice := tools.Notice{Message: "geç kaldı", At: time.Now()}
	if err := req.Notices.Publish(context.Background(), notice); !errors.Is(err, errNoticeNoTurn) {
		t.Fatalf("before the turn: %v", err)
	}
	closeTurn := n.open(context.Background())
	if err := req.Notices.Publish(context.Background(), notice); err != nil {
		t.Fatal(err)
	}
	closeTurn()
	if err := req.Notices.Publish(context.Background(), notice); !errors.Is(err, errNoticeNoTurn) {
		t.Fatalf("after the turn: %v", err)
	}
	if posts, _, _, _ := b.seen(); len(posts) != 1 {
		t.Fatalf("notices %+v", posts)
	}

	before := f.model.count()
	f.park(t, "coder", "t-devam")
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/ap-t-devam", `{"decision":"once"}`); w.Code != http.StatusAccepted {
		t.Fatalf("decision %d %s", w.Code, w.Body.String())
	}
	for deadline := time.Now().Add(5 * time.Second); f.model.count() == before; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the turn did not go on")
		}
	}
	if got := offeredDeliveries(f.nativeTools(before)); !slices.Equal(got, []string{tools.ToolNotifyUser}) {
		t.Fatalf("resumed with %v", got)
	}
	waitForCompletedTurns(t, f.events, loopSession("coder"), 2)
}

// A single CLI run gets no bridge, so no tool (H7.3e-5's).
func TestAutomationCLIRunHasNoBridge(t *testing.T) {
	f := newDeliveryFixture(t)
	f.addBridgeAgents(t)
	b := newAutomationBackend(t, f, singleClaim("claude-ajan", allowed))
	f.startRunner(t, b)
	waitTerminal(t, b)
	if lists, _ := f.cli.offered(); len(lists) != 0 {
		t.Fatalf("a bridge: %v", lists)
	}
}
