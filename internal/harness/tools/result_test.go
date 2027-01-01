package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/room"
)

const summarySchema = `{"type":"object","required":["summary"],"properties":{"summary":{"type":"string"},"n":{"type":"integer"}},"additionalProperties":false}`

type resultFixture struct {
	t          *testing.T
	store      *room.Store
	dispatcher *fakeDispatcher
	invite     Tool
	wait       Tool
	roomID     string
}

// newResultFixture is a main chat ("boss", session chat-boss) with its tools.
func newResultFixture(t *testing.T) *resultFixture {
	t.Helper()
	store := newRoomStore(t)
	dispatcher := &fakeDispatcher{}
	agentsTable := fixtureAgents(t, "boss", "worker", "worker2")
	return &resultFixture{
		t: t, store: store, dispatcher: dispatcher,
		invite: NewInviteAgent(store, dispatcher, agentsTable, "boss", "chat-boss", "wd", 0, 0, nil),
		wait:   NewWaitAgent(store, nil, "boss", "chat-boss"),
	}
}

func (f *resultFixture) inviteSchema(agent, task, schema string) Result {
	f.t.Helper()
	input := map[string]any{"agent_id": agent, "task": task}
	if schema != "" {
		input["result_schema"] = json.RawMessage(schema)
	}
	res := call(f.t, f.invite, input)
	if f.roomID == "" {
		if id, found, _ := f.store.RoomForSession(context.Background(), "chat-boss"); found {
			f.roomID = id
		}
	}
	return res
}

func (f *resultFixture) returnResult(agent, args string) Result {
	f.t.Helper()
	tool := NewReturnResult(f.store, room.SessionIDFor(f.roomID, agent), summarySchema)
	return tool.Execute(context.Background(), json.RawMessage(args))
}

func (f *resultFixture) waitFor(input map[string]any) Result {
	f.t.Helper()
	if _, ok := input["room_id"]; !ok {
		input["room_id"] = f.roomID
	}
	return call(f.t, f.wait, input)
}

func TestInviteAgentWithoutSchemaKeepsItsResultByteForByte(t *testing.T) {
	f := newResultFixture(t)
	res := f.inviteSchema("worker", "do it", "")
	want := fmt.Sprintf("worker odaya davet edildi (oda: %s). yeni görev iletildi. Odadaki herkesle @worker yazarak konuşabilirsin.", f.roomID)
	if res.IsError || res.Output != want {
		t.Fatalf("output = %q (error %v), want %q", res.Output, res.IsError, want)
	}
	if rows, _ := f.store.ResultsFor(context.Background(), f.roomID); len(rows) != 0 {
		t.Fatalf("an invite without a schema declares no result: %+v", rows)
	}
}

func TestInviteAgentWithSchemaDeclaresAndTellsWhereToGetIt(t *testing.T) {
	f := newResultFixture(t)
	res := f.inviteSchema("worker", "do it", summarySchema)
	if res.IsError {
		t.Fatalf("invite failed: %s", res.Output)
	}
	base := fmt.Sprintf("worker odaya davet edildi (oda: %s). yeni görev iletildi. Odadaki herkesle @worker yazarak konuşabilirsin.", f.roomID)
	if !strings.HasPrefix(res.Output, base) || !strings.Contains(res.Output[len(base):], "WaitAgent") {
		t.Fatalf("output = %q, want the old text plus one sentence naming WaitAgent", res.Output)
	}
	row, found, _ := f.store.ResultFor(context.Background(), f.roomID, "worker")
	if !found || row.Status != room.ResultPending || strings.ContainsAny(row.Schema, " \n") {
		t.Fatalf("declared row = %+v (found %v), want a pending row with the compact schema", row, found)
	}
	if len(f.dispatcher.calls) != 1 {
		t.Fatalf("dispatches = %d", len(f.dispatcher.calls))
	}
}

func TestInviteAgentRejectsABadSchemaBeforeOpeningAnything(t *testing.T) {
	cases := map[string]string{
		"unsupported keyword": `{"type":"object","properties":{"a":{"type":"string","pattern":"x"}}}`,
		"not an object root":  `{"type":"array","items":{"type":"string"}}`,
		"not a schema":        `"hello"`,
	}
	for name, schema := range cases {
		t.Run(name, func(t *testing.T) {
			f := newResultFixture(t)
			res := f.inviteSchema("worker", "do it", schema)
			if !res.IsError || !strings.Contains(res.Output, "result_schema") {
				t.Fatalf("res = %+v, want a result_schema error", res)
			}
			if _, found, _ := f.store.RoomForSession(context.Background(), "chat-boss"); found || len(f.dispatcher.calls) != 0 {
				t.Fatal("a rejected schema must not open a room or dispatch")
			}
		})
	}
	f := newResultFixture(t)
	res := f.inviteSchema("worker", "do it", `{"type":"object","properties":{"a":{"$ref":"#/x"}}}`)
	if !res.IsError || !strings.Contains(res.Output, "unsupported: $ref") {
		t.Fatalf("res = %+v, want 'unsupported: $ref'", res)
	}
}

func TestInviteAgentRepeatedInvite(t *testing.T) {
	f := newResultFixture(t)
	if res := f.inviteSchema("worker", "do it", summarySchema); res.IsError {
		t.Fatal(res.Output)
	}
	// The same invite, spelled differently, is harmless.
	reordered := `{"additionalProperties":false,"properties":{"n":{"type":"integer"},"summary":{"type":"string"}},"required":["summary"],"type":"object"}`
	if res := f.inviteSchema("worker", "do it", reordered); res.IsError {
		t.Fatalf("same invite with the same schema: %s", res.Output)
	}
	other := `{"type":"object","properties":{"x":{"type":"string"}}}`
	if res := f.inviteSchema("worker", "do it", other); !res.IsError || !strings.Contains(res.Output, "different result_schema") {
		t.Fatalf("same invite with another schema = %+v", res)
	}
	if res := f.inviteSchema("worker", "another job", summarySchema); !res.IsError || !strings.Contains(res.Output, "WaitAgent") {
		t.Fatalf("a new job before the result came = %+v", res)
	}
	if len(f.dispatcher.calls) != 1 {
		t.Fatalf("only the first invite may dispatch, got %d", len(f.dispatcher.calls))
	}
}

func TestReturnResultAcceptsAValidResultOnce(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	if res := f.returnResult("worker", `{"summary":"all good","n":3}`); res.IsError || res.Output != "accepted" {
		t.Fatalf("res = %+v", res)
	}
	res := f.returnResult("worker", `{"summary":"again"}`)
	if !res.IsError || !strings.Contains(res.Output, "already returned") {
		t.Fatalf("second call = %+v, want already returned", res)
	}
	row, _, _ := f.store.ResultFor(context.Background(), f.roomID, "worker")
	if row.Status != room.ResultOK || string(row.Value) != `{"n":3,"summary":"all good"}` {
		t.Fatalf("row = %+v", row)
	}
}

func TestReturnResultOneCorrectionThenFailed(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	res := f.returnResult("worker", `{"summary":5}`)
	if !res.IsError || !strings.Contains(res.Output, "$.summary: expected string, got integer") || !strings.Contains(res.Output, "only correction") {
		t.Fatalf("first mismatch = %+v", res)
	}
	if res := f.returnResult("worker", `{"summary":"fixed"}`); res.IsError {
		t.Fatalf("corrected result = %+v", res)
	}

	g := newResultFixture(t)
	g.inviteSchema("worker", "do it", summarySchema)
	g.returnResult("worker", `{"summary":5}`)
	res = g.returnResult("worker", `{"nope":1}`)
	if !res.IsError || !strings.Contains(res.Output, "failed") || !strings.Contains(res.Output, "$.summary: required property is missing") {
		t.Fatalf("second mismatch = %+v", res)
	}
	row, _, _ := g.store.ResultFor(context.Background(), g.roomID, "worker")
	if row.Status != room.ResultFailed || row.Partial != `{"nope":1}` || !strings.Contains(row.Error, "$.nope: additional property is not allowed") {
		t.Fatalf("failed row = %+v", row)
	}
	if res := g.returnResult("worker", `{"summary":"late"}`); !res.IsError {
		t.Fatalf("a failed result takes nothing more: %+v", res)
	}
}

func TestReturnResultBoundsTheResultSize(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	res := f.returnResult("worker", `{"summary":"`+strings.Repeat("x", 300<<10)+`"}`)
	if !res.IsError || !strings.Contains(res.Output, "256 KiB") {
		t.Fatalf("oversized result = %.200s", res.Output)
	}
}

func TestReturnResultWithoutADeclaration(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", "")
	res := f.returnResult("worker", `{"summary":"x"}`)
	if !res.IsError {
		t.Fatalf("res = %+v", res)
	}
}

func TestReturnResultParametersAreTheSchema(t *testing.T) {
	norm := `{"additionalProperties":false,"properties":{"n":{"type":"integer"},"summary":{"type":"string"}},"required":["summary"],"type":"object"}`
	schema := NewReturnResult(nil, "s", norm).Schema()
	if string(schema.Parameters) != norm || schema.Name != "ReturnResult" {
		t.Fatalf("schema = %+v", schema)
	}
	if !strings.Contains(schema.Description, "ONCE") || !strings.Contains(schema.Description, "plain-text") {
		t.Fatalf("description = %q", schema.Description)
	}
}

// --- WaitAgent ---

func TestWaitAgentReturnsTheValidatedObject(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	f.returnResult("worker", `{"summary":"done","n":2}`)
	res := f.waitFor(map[string]any{"timeout_s": 5})
	want := `{"results":[{"agent_id":"worker","status":"ok","result":{"n":2,"summary":"done"},"error":null,"partial":null}],"timed_out":false}`
	if res.IsError || res.Output != want {
		t.Fatalf("output = %s\nwant     %s", res.Output, want)
	}
}

func TestWaitAgentTimesOutWithoutError(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	start := time.Now()
	res := f.waitFor(map[string]any{"timeout_s": 1})
	if res.IsError || !strings.Contains(res.Output, `"status":"running"`) || !strings.Contains(res.Output, `"timed_out":true`) {
		t.Fatalf("res = %+v", res)
	}
	if took := time.Since(start); took < 900*time.Millisecond || took > 3*time.Second {
		t.Fatalf("waited %s for a 1 s timeout", took)
	}
}

func TestWaitAgentZeroLooksAtOnce(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	start := time.Now()
	res := f.waitFor(map[string]any{"timeout_s": 0})
	if res.IsError || !strings.Contains(res.Output, `"status":"running"`) || !strings.Contains(res.Output, `"timed_out":true`) {
		t.Fatalf("res = %+v", res)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("timeout_s 0 waited %s", time.Since(start))
	}
}

func TestWaitAgentWakesWhenTheResultArrives(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	go func() {
		time.Sleep(150 * time.Millisecond)
		f.returnResult("worker", `{"summary":"late but fine"}`)
	}()
	start := time.Now()
	res := f.waitFor(map[string]any{"timeout_s": 30})
	if res.IsError || !strings.Contains(res.Output, `"status":"ok"`) || !strings.Contains(res.Output, `"timed_out":false`) {
		t.Fatalf("res = %+v", res)
	}
	if took := time.Since(start); took > 900*time.Millisecond {
		t.Fatalf("took %s: the wait must wake on the result, not on its check interval", took)
	}
}

func TestWaitAgentStopsAtOnceWhenTheTurnIsCancelled(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	input, _ := json.Marshal(map[string]any{"room_id": f.roomID, "timeout_s": 3600})
	go func() { done <- f.wait.Execute(ctx, input) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case res := <-done:
		if !res.IsError || !strings.Contains(res.Output, ClassTimeout) {
			t.Fatalf("res = %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelling the turn did not end the wait")
	}
}

func TestWaitAgentRefusesAnotherChatsRoomWithoutLeakingIt(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	// Another chat with a room of its own.
	otherInvite := NewInviteAgent(f.store, f.dispatcher, fixtureAgents(t, "other", "worker"), "other", "chat-other", "wd", 0, 0, nil)
	call(t, otherInvite, map[string]any{"agent_id": "worker", "task": "x", "result_schema": json.RawMessage(summarySchema)})
	otherWait := NewWaitAgent(f.store, nil, "other", "chat-other")

	foreign := call(t, otherWait, map[string]any{"room_id": f.roomID, "timeout_s": 0})
	missing := call(t, otherWait, map[string]any{"room_id": "rm-0000000000000000", "timeout_s": 0})
	if !foreign.IsError || !missing.IsError {
		t.Fatalf("foreign = %+v, missing = %+v", foreign, missing)
	}
	if strings.ReplaceAll(foreign.Output, f.roomID, "X") != strings.ReplaceAll(missing.Output, "rm-0000000000000000", "X") {
		t.Fatalf("a foreign room must look like a missing one:\n%s\n%s", foreign.Output, missing.Output)
	}
	// A chat that never opened a room has none to wait on either.
	lonely := NewWaitAgent(f.store, nil, "third", "chat-third")
	if res := call(t, lonely, map[string]any{"room_id": f.roomID}); !res.IsError {
		t.Fatalf("res = %+v", res)
	}
}

func TestWaitAgentWithoutASchemaGivesTheLastMessage(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", "")
	if _, err := f.store.Post(context.Background(), f.roomID, "worker", "here is what I found", nil); err != nil {
		t.Fatal(err)
	}
	res := f.waitFor(map[string]any{"agent_id": "worker", "timeout_s": 0})
	want := `{"results":[{"agent_id":"worker","status":"ok","result":null,"error":null,"partial":"here is what I found"}],"timed_out":false}`
	if res.IsError || res.Output != want {
		t.Fatalf("output = %s\nwant     %s", res.Output, want)
	}
	// With no agent_id there is nothing schema-invited to wait for.
	if res := f.waitFor(map[string]any{"timeout_s": 0}); !res.IsError || !strings.Contains(res.Output, "result_schema") {
		t.Fatalf("res = %+v", res)
	}
	if res := f.waitFor(map[string]any{"agent_id": "ghost", "timeout_s": 0}); !res.IsError {
		t.Fatalf("res = %+v", res)
	}
}

func TestWaitAgentWaitsForTwoAgentsTogether(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "job a", summarySchema)
	f.inviteSchema("worker2", "job b", summarySchema)
	f.returnResult("worker", `{"summary":"a"}`)

	res := f.waitFor(map[string]any{"timeout_s": 0})
	if !strings.Contains(res.Output, `"agent_id":"worker","status":"ok"`) || !strings.Contains(res.Output, `"agent_id":"worker2","status":"running"`) || !strings.Contains(res.Output, `"timed_out":true`) {
		t.Fatalf("partial = %s", res.Output)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.returnResult("worker2", `{"summary":"b"}`)
	}()
	res = f.waitFor(map[string]any{"timeout_s": 30})
	var report struct {
		Results []struct {
			AgentID string `json:"agent_id"`
			Status  string `json:"status"`
		} `json:"results"`
		TimedOut bool `json:"timed_out"`
	}
	if err := json.Unmarshal([]byte(res.Output), &report); err != nil {
		t.Fatal(err)
	}
	if report.TimedOut || len(report.Results) != 2 || report.Results[0].Status != "ok" || report.Results[1].Status != "ok" {
		t.Fatalf("report = %+v", report)
	}
}

func TestWaitAgentReportsAFailedResult(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	if _, err := f.store.FailResult(context.Background(), f.roomID, "worker", "no result returned", "I looked at the files"); err != nil {
		t.Fatal(err)
	}
	res := f.waitFor(map[string]any{"timeout_s": 0})
	want := `{"results":[{"agent_id":"worker","status":"failed","result":null,"error":"no result returned","partial":"I looked at the files"}],"timed_out":false}`
	if res.Output != want {
		t.Fatalf("output = %s\nwant     %s", res.Output, want)
	}
}

type fakeLive struct{ state string }

func (f fakeLive) Live(context.Context, room.Participant, room.AgentSummary) (string, error) {
	return f.state, nil
}

func TestWaitAgentLiveStates(t *testing.T) {
	cases := map[string]struct {
		live       string
		status     string
		terminal   bool
		wantsError bool
	}{
		"working":           {"working", "running", false, false},
		"approval":          {"awaiting_approval", "awaiting_approval", false, false},
		"interrupted":       {"interrupted", "interrupted", true, false},
		"turn failed":       {"failed", "failed", true, true},
		"done, owes result": {"done", "running", false, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newResultFixture(t)
			f.inviteSchema("worker", "do it", summarySchema)
			wait := NewWaitAgent(f.store, fakeLive{c.live}, "boss", "chat-boss")
			res := call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 0})
			if !strings.Contains(res.Output, `"status":"`+c.status+`"`) {
				t.Fatalf("output = %s, want status %s", res.Output, c.status)
			}
			if got := strings.Contains(res.Output, `"timed_out":false`); got != c.terminal {
				t.Fatalf("timed_out false = %v, want %v (%s)", got, c.terminal, res.Output)
			}
			if got := strings.Contains(res.Output, `"error":"`); got != c.wantsError {
				t.Fatalf("error present = %v, want %v (%s)", got, c.wantsError, res.Output)
			}
		})
	}
}

func TestWaitAgentReportsAClosedRoom(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	if err := f.store.CloseRoom(context.Background(), f.roomID, "boss", "stop"); err != nil {
		t.Fatal(err)
	}
	res := f.waitFor(map[string]any{"timeout_s": 5})
	if !strings.Contains(res.Output, `"status":"closed"`) || !strings.Contains(res.Output, `"timed_out":false`) {
		t.Fatalf("res = %+v", res)
	}
}

func TestWaitAgentValidatesItsInput(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	for name, input := range map[string]map[string]any{
		"too long":  {"room_id": f.roomID, "timeout_s": 3601},
		"negative":  {"room_id": f.roomID, "timeout_s": -1},
		"no room":   {"timeout_s": 1},
		"extra key": {"room_id": f.roomID, "wait": true},
	} {
		if res := call(t, f.wait, input); !res.IsError {
			t.Errorf("%s: res = %+v, want an error", name, res)
		}
	}
	schema := f.wait.Schema()
	if schema.Name != "WaitAgent" || !IsReadOnly(f.wait) || !IsParallelSafe(f.wait) {
		t.Fatalf("WaitAgent must be read-only and parallel-safe: %+v", schema)
	}
}

// --- registry ---

func roomCfg(t *testing.T, store *room.Store, mutate func(*RoomConfig)) *RoomConfig {
	t.Helper()
	cfg := &RoomConfig{
		Store: store, Dispatcher: &fakeDispatcher{}, Agents: fixtureAgents(t, "boss", "worker"),
		AgentID: "boss", SessionID: "chat-boss",
	}
	if mutate != nil {
		mutate(cfg)
	}
	return cfg
}

func TestRegistriesRoomToolSets(t *testing.T) {
	wd, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := newRoomStore(t)
	builds := map[string]func(*RoomConfig) *Registry{
		"full":     func(c *RoomConfig) *Registry { return NewFullRegistry(wd, nil, nil, c) },
		"readonly": func(c *RoomConfig) *Registry { return NewReadOnlyRegistry(wd, nil, nil, c) },
		"nofs":     func(c *RoomConfig) *Registry { return NewNoFilesystemRegistry(wd, nil, nil, c) },
	}
	for name, build := range builds {
		t.Run(name, func(t *testing.T) {
			base := build(roomCfg(t, store, nil)).Names()
			for _, want := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom", "RoomStatus", "WaitAgent"} {
				if !slices.Contains(base, want) {
					t.Errorf("the owner lacks %s: %v", want, base)
				}
			}
			if slices.Contains(base, "ReturnResult") {
				t.Errorf("ReturnResult must not exist in a session that owes no result: %v", base)
			}
			// WaitAgent and the lifecycle tools are all the owner gains.
			gained := []string{"WaitAgent", "ListAgents", "InterruptAgent", "CloseAgent", "ResumeAgent"}
			without := slices.DeleteFunc(slices.Clone(base), func(n string) bool { return slices.Contains(gained, n) })
			if i := slices.Index(without, "RoomStatus"); i < 0 || i != len(without)-1 {
				t.Errorf("RoomStatus must stay the last room tool once the gained tools are set aside: %v", without)
			}
			for i, want := range gained {
				if at := slices.Index(base, want); at != slices.Index(base, "RoomStatus")+1+i {
					t.Errorf("%s must follow RoomStatus in order: %v", want, base)
				}
			}

			sub := build(roomCfg(t, store, func(c *RoomConfig) { c.NoSpawn = true })).Names()
			for _, banned := range []string{"InviteAgent", "WaitAgent", "ReturnResult", "ListAgents", "InterruptAgent", "CloseAgent", "ResumeAgent"} {
				if slices.Contains(sub, banned) {
					t.Errorf("a sub-agent session has %s: %v", banned, sub)
				}
			}
			for _, kept := range []string{"SendMessage", "LeaveRoom", "CloseRoom", "RoomStatus"} {
				if !slices.Contains(sub, kept) {
					t.Errorf("a sub-agent session lost %s: %v", kept, sub)
				}
			}

			owing := build(roomCfg(t, store, func(c *RoomConfig) { c.NoSpawn, c.ResultSchema = true, summarySchema })).Names()
			if !slices.Contains(owing, "ReturnResult") || slices.Contains(owing, "InviteAgent") || slices.Contains(owing, "WaitAgent") {
				t.Errorf("a sub-agent owing a result: %v", owing)
			}
		})
	}
}

// Safe under -race: the wait and the writer share the store's broadcast.
func TestWaitAgentConcurrentWritersDoNotRace(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "a", summarySchema)
	f.inviteSchema("worker2", "b", summarySchema)
	var wg sync.WaitGroup
	for _, agent := range []string{"worker", "worker2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(50 * time.Millisecond)
			f.returnResult(agent, `{"summary":"x"}`)
		}()
	}
	res := f.waitFor(map[string]any{"timeout_s": 10})
	wg.Wait()
	if strings.Contains(res.Output, `"timed_out":true`) {
		t.Fatalf("res = %s", res.Output)
	}
}

// A wait gives its worker lane back for as long as it waits and takes nothing
// when the answer is already there (H6.1a review 1).
func TestWaitAgentYieldsItsLaneOnlyWhileWaiting(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	var yields, resumes int
	var mu sync.Mutex
	yield := func() func() {
		mu.Lock()
		yields++
		mu.Unlock()
		return func() { mu.Lock(); resumes++; mu.Unlock() }
	}
	wait := NewWaitAgentWithYield(f.store, nil, yield, "boss", "chat-boss")
	counts := func() (int, int) { mu.Lock(); defer mu.Unlock(); return yields, resumes }

	call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 0})
	if y, r := counts(); y != 0 || r != 0 {
		t.Fatalf("a look without waiting must not touch the lane: yields=%d resumes=%d", y, r)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.returnResult("worker", `{"summary":"x"}`)
	}()
	res := call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 30})
	if res.IsError || !strings.Contains(res.Output, `"status":"ok"`) {
		t.Fatalf("res = %+v", res)
	}
	if y, r := counts(); y != 1 || r != 1 {
		t.Fatalf("one wait = one yield and one resume: yields=%d resumes=%d", y, r)
	}
	call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 30})
	if y, _ := counts(); y != 1 {
		t.Fatalf("an answer that is already there must not yield: yields=%d", y)
	}
}

func (f *resultFixture) inviteWithCall(callID, agent, task, schema string) Result {
	f.t.Helper()
	input, _ := json.Marshal(map[string]any{"agent_id": agent, "task": task, "result_schema": json.RawMessage(schema)})
	return f.invite.Execute(context.WithValue(context.Background(), toolCallIDKey{}, callID), input)
}

// The same InviteAgent call played again must not reopen a finished result;
// only a new call (a new invite) replaces it.
func TestInviteAgentReplayOfTheSameCallKeepsTheResult(t *testing.T) {
	f := newResultFixture(t)
	if res := f.inviteWithCall("call-1", "worker", "do it", summarySchema); res.IsError {
		t.Fatalf("invite: %s", res.Output)
	}
	f.roomID, _, _ = f.store.RoomForSession(context.Background(), "chat-boss")
	if res := f.returnResult("worker", `{"summary":"done"}`); res.IsError {
		t.Fatalf("return: %s", res.Output)
	}
	if res := f.inviteWithCall("call-1", "worker", "do it", summarySchema); res.IsError {
		t.Fatalf("replayed invite: %s", res.Output)
	}
	out := f.waitFor(map[string]any{"timeout_s": 0})
	if !strings.Contains(out.Output, `"status":"ok"`) || !strings.Contains(out.Output, `"summary":"done"`) {
		t.Fatalf("a replayed invite reset the result: %s", out.Output)
	}
	if res := f.inviteWithCall("call-2", "worker", "do something else", summarySchema); res.IsError {
		t.Fatalf("new invite: %s", res.Output)
	}
	out = f.waitFor(map[string]any{"timeout_s": 0})
	if strings.Contains(out.Output, `"status":"ok"`) {
		t.Fatalf("a new invite must replace the earlier result: %s", out.Output)
	}
}

// A result that stays pending while nothing runs for it (the gateway lost the
// reminder somewhere) is handed to the settle hook after a short grace, so the
// wait does not sit on a "running" that nothing will ever change.
func TestWaitAgentTriggersTheSettleHookForAnIdlePendingResult(t *testing.T) {
	old := waitIdleGrace
	waitIdleGrace = 60 * time.Millisecond
	defer func() { waitIdleGrace = old }()

	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	var mu sync.Mutex
	var sessions []string
	settle := func(_ context.Context, session string) {
		mu.Lock()
		sessions = append(sessions, session)
		mu.Unlock()
	}
	// The settle closes the result, as the gateway's does after its last step.
	wait := NewWaitAgentWithSettle(f.store, fakeLive{"done"}, nil, func(ctx context.Context, session string) {
		settle(ctx, session)
		_, _ = f.store.FailResult(ctx, f.roomID, "worker", "no result returned", "")
	}, "boss", "chat-boss")
	start := time.Now()
	res := call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 30})
	if !strings.Contains(res.Output, `"status":"failed"`) || !strings.Contains(res.Output, `"timed_out":false`) {
		t.Fatalf("res = %s", res.Output)
	}
	if took := time.Since(start); took < 50*time.Millisecond || took > 5*time.Second {
		t.Fatalf("took %s: the hook must wait out the grace and then act", took)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 1 || sessions[0] != room.SessionIDFor(f.roomID, "worker") {
		t.Fatalf("settle sessions = %v", sessions)
	}
}

// A sub-agent that is working (or waiting on a card) is never poked.
func TestWaitAgentDoesNotSettleAWorkingAgent(t *testing.T) {
	old := waitIdleGrace
	waitIdleGrace = 20 * time.Millisecond
	defer func() { waitIdleGrace = old }()

	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	var calls int
	var mu sync.Mutex
	wait := NewWaitAgentWithSettle(f.store, fakeLive{"working"}, nil, func(context.Context, string) {
		mu.Lock()
		calls++
		mu.Unlock()
	}, "boss", "chat-boss")
	call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 1})
	mu.Lock()
	defer mu.Unlock()
	if calls != 0 {
		t.Fatalf("settle ran %d times for a working agent", calls)
	}
}

// --- large results ---

const bigSchema = `{"type":"object","required":["text"],"properties":{"text":{"type":"string"}},"additionalProperties":false}`

func bigResultJSON(n int) string {
	return `{"text":"` + strings.Repeat("x", n) + `"}`
}

func waitWithSpill(f *resultFixture, dir string) Tool {
	return NewWaitAgentWith(f.store, WaitAgentOptions{Spill: func() SpillTarget { return SpillTarget{Dir: dir} }}, "boss", "chat-boss")
}

func (f *resultFixture) returnBig(agent string, n int) {
	f.t.Helper()
	tool := NewReturnResult(f.store, room.SessionIDFor(f.roomID, agent), bigSchema)
	if res := tool.Execute(context.Background(), json.RawMessage(bigResultJSON(n))); res.IsError {
		f.t.Fatalf("ReturnResult: %s", res.Output)
	}
}

func TestWaitAgentSpillsAResultOverTheInlineLimit(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", bigSchema)
	f.returnBig("worker", 200<<10)
	dir := t.TempDir()
	res := call(t, waitWithSpill(f, dir), map[string]any{"room_id": f.roomID, "timeout_s": 0})
	if res.IsError {
		t.Fatalf("res = %s", res.Output)
	}
	if len(res.Output) > 4<<10 {
		t.Fatalf("a spilled result must not travel inline: %d bytes", len(res.Output))
	}
	var out struct {
		Results []struct {
			Status      string          `json:"status"`
			Result      json.RawMessage `json:"result"`
			ResultFile  string          `json:"result_file"`
			ResultBytes int             `json:"result_bytes"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		t.Fatalf("the answer must stay valid JSON: %v\n%.200s", err, res.Output)
	}
	if len(out.Results) != 1 {
		t.Fatalf("results = %+v", out.Results)
	}
	entry := out.Results[0]
	want := bigResultJSON(200 << 10)
	if entry.Status != "ok" || string(entry.Result) != "null" || entry.ResultBytes != len(want) || entry.ResultFile == "" {
		t.Fatalf("entry = status %s result %.40s bytes %d file %q", entry.Status, entry.Result, entry.ResultBytes, entry.ResultFile)
	}
	if filepath.Dir(entry.ResultFile) != dir {
		t.Fatalf("the file must be in the session's spill directory: %s", entry.ResultFile)
	}
	got, err := os.ReadFile(entry.ResultFile)
	if err != nil || string(got) != want {
		t.Fatalf("file differs from the result (err %v, %d vs %d bytes)", err, len(got), len(want))
	}
}

func TestWaitAgentKeepsSmallResultsInlineAndCapsTheTotal(t *testing.T) {
	f := newResultFixture(t)
	for _, a := range []string{"worker", "worker2"} {
		f.inviteSchema(a, "do it", bigSchema)
	}
	// 30 KiB each: under the per-result limit, and 4 of them would pass the total.
	f.returnBig("worker", 30<<10)
	f.returnBig("worker2", 30<<10)
	res := call(t, waitWithSpill(f, t.TempDir()), map[string]any{"room_id": f.roomID, "timeout_s": 0})
	if strings.Contains(res.Output, "result_file") || !strings.Contains(res.Output, strings.Repeat("x", 30<<10)) {
		t.Fatalf("results under both limits stay inline: %.200s", res.Output)
	}
}

func TestWaitAgentTotalLimitSpillsTheRest(t *testing.T) {
	store := newRoomStore(t)
	agentsTable := fixtureAgents(t, "boss", "w1", "w2", "w3", "w4")
	invite := NewInviteAgent(store, &fakeDispatcher{}, agentsTable, "boss", "chat-boss", "wd", 0, 0, nil)
	f := &resultFixture{t: t, store: store}
	for _, a := range []string{"w1", "w2", "w3", "w4"} {
		in, _ := json.Marshal(map[string]any{"agent_id": a, "task": "t " + a, "result_schema": json.RawMessage(bigSchema)})
		if res := invite.Execute(context.Background(), in); res.IsError {
			t.Fatal(res.Output)
		}
		f.roomID, _, _ = store.RoomForSession(context.Background(), "chat-boss")
		f.returnBig(a, 30<<10)
	}
	res := call(t, waitWithSpill(f, t.TempDir()), map[string]any{"room_id": f.roomID, "timeout_s": 0})
	if !json.Valid([]byte(res.Output)) {
		t.Fatalf("answer is not JSON: %.200s", res.Output)
	}
	if n := strings.Count(res.Output, `"result_file"`); n != 1 {
		t.Fatalf("4 x 30 KiB passes 96 KiB: exactly the last one spills, got %d spilled", n)
	}
	if len(res.Output) > 96<<10+4<<10 {
		t.Fatalf("answer is %d bytes, over the total limit", len(res.Output))
	}
}

// A session with no spill directory (no Bash, so no Read either) gets the first
// 32 KiB of the result as text instead of an error: the result is never lost.
func TestWaitAgentOversizedResultWithoutSpillGivesText(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", bigSchema)
	f.returnBig("worker", 100<<10)
	res := call(t, f.wait, map[string]any{"room_id": f.roomID, "timeout_s": 0})
	var out struct {
		Results []struct {
			Status      string          `json:"status"`
			Result      json.RawMessage `json:"result"`
			ResultText  string          `json:"result_text"`
			ResultFile  string          `json:"result_file"`
			Truncated   bool            `json:"truncated"`
			Note        string          `json:"note"`
			Error       *string         `json:"error"`
			ResultBytes int             `json:"result_bytes"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil || len(out.Results) != 1 || res.IsError {
		t.Fatalf("answer = %.200s (%v)", res.Output, err)
	}
	want := bigResultJSON(100 << 10)
	e := out.Results[0]
	if e.Status != "ok" || string(e.Result) != "null" || e.ResultFile != "" || e.Error != nil {
		t.Fatalf("entry = %+v", e)
	}
	if !e.Truncated || e.ResultBytes != len(want) || e.ResultText != want[:32<<10] {
		t.Fatalf("truncated=%v bytes=%d text=%d bytes", e.Truncated, e.ResultBytes, len(e.ResultText))
	}
	if !strings.Contains(e.Note, "narrower") {
		t.Fatalf("the note must say to ask again with a narrower schema: %q", e.Note)
	}
}

// The whole answer, not just the result values, stays under 128 KiB.
func TestWaitAgentAnswerStaysUnderTheSerializedLimit(t *testing.T) {
	store := newRoomStore(t)
	names := make([]string, 0, waitMaxResults)
	for i := 0; i < waitMaxResults; i++ {
		names = append(names, fmt.Sprintf("w%d", i))
	}
	invite := NewInviteAgent(store, &fakeDispatcher{}, fixtureAgents(t, append([]string{"boss"}, names...)...), "boss", "chat-boss", "wd", 0, 0, nil)
	f := &resultFixture{t: t, store: store}
	for _, a := range names {
		in, _ := json.Marshal(map[string]any{"agent_id": a, "task": "t " + a, "result_schema": json.RawMessage(bigSchema)})
		if res := invite.Execute(context.Background(), in); res.IsError {
			t.Fatal(res.Output)
		}
		f.roomID, _, _ = store.RoomForSession(context.Background(), "chat-boss")
		if _, err := store.FailResult(context.Background(), f.roomID, a, strings.Repeat("e", 4<<10), strings.Repeat("p", room.MaxPartialBytes)); err != nil {
			t.Fatal(err)
		}
	}
	res := call(t, NewWaitAgent(store, nil, "boss", "chat-boss"), map[string]any{"room_id": f.roomID, "timeout_s": 0})
	if res.IsError || !json.Valid([]byte(res.Output)) {
		t.Fatalf("answer is not JSON: %.200s", res.Output)
	}
	if len(res.Output) > waitMaxOutputBytes {
		t.Fatalf("answer is %d bytes, over %d", len(res.Output), waitMaxOutputBytes)
	}
	if strings.Count(res.Output, `"status":"failed"`) != waitMaxResults {
		t.Fatalf("every agent must still be reported")
	}
}

// One call returns at most 32 results; past that the caller waits one by one.
func TestWaitAgentRefusesMoreThanTheResultLimit(t *testing.T) {
	store := newRoomStore(t)
	n := waitMaxResults + 1
	names := make([]string, 0, n)
	for i := 0; i < n; i++ {
		names = append(names, fmt.Sprintf("w%d", i))
	}
	invite := NewInviteAgent(store, &fakeDispatcher{}, fixtureAgents(t, append([]string{"boss"}, names...)...), "boss", "chat-boss", "wd", 0, 0, nil)
	var roomID string
	for _, a := range names {
		in, _ := json.Marshal(map[string]any{"agent_id": a, "task": "t " + a, "result_schema": json.RawMessage(bigSchema)})
		if res := invite.Execute(context.Background(), in); res.IsError {
			t.Fatal(res.Output)
		}
		roomID, _, _ = store.RoomForSession(context.Background(), "chat-boss")
	}
	wait := NewWaitAgent(store, nil, "boss", "chat-boss")
	res := call(t, wait, map[string]any{"room_id": roomID, "timeout_s": 0})
	if !res.IsError || !strings.Contains(res.Output, "agent_id") {
		t.Fatalf("33 results in one call = %+v", res)
	}
	if res := call(t, wait, map[string]any{"room_id": roomID, "agent_id": "w0", "timeout_s": 0}); res.IsError {
		t.Fatalf("one by one must work: %s", res.Output)
	}
}

// No lane could be freed (the pool's cap): the wait must not block, it reports
// the state as it is with timed_out true.
func TestWaitAgentDoesNotWaitWhenNoLaneCanBeFreed(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	wait := NewWaitAgentWithYield(f.store, nil, func() func() { return nil }, "boss", "chat-boss")
	start := time.Now()
	res := call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 30})
	if time.Since(start) > 3*time.Second {
		t.Fatalf("the wait blocked for %v", time.Since(start))
	}
	if res.IsError || !strings.Contains(res.Output, `"timed_out":true`) || !strings.Contains(res.Output, `"status":"running"`) {
		t.Fatalf("res = %+v", res)
	}
}

// An explicit result_schema: null is a schema that is not an object, not "no
// schema": the caller asked for a result and gave nothing to check it by.
func TestInviteAgentRejectsAnExplicitNullSchema(t *testing.T) {
	f := newResultFixture(t)
	res := f.invite.Execute(context.Background(), json.RawMessage(`{"agent_id":"worker","task":"do it","result_schema":null}`))
	if !res.IsError || !strings.Contains(res.Output, "result_schema") {
		t.Fatalf("res = %+v", res)
	}
	if _, found, _ := f.store.RoomForSession(context.Background(), "chat-boss"); found {
		t.Fatal("a rejected schema must not leave a room behind")
	}
	// Left out altogether it is an ordinary invite.
	if res := f.invite.Execute(context.Background(), json.RawMessage(`{"agent_id":"worker","task":"do it"}`)); res.IsError {
		t.Fatalf("no schema: %s", res.Output)
	}
}

// --- one level only, enforced where the call runs (H6.1a review 1) ---

// A tool list that somehow holds InviteAgent / WaitAgent for a sub-agent's
// session (a stale list, a hand-built registry) still cannot use them.
func TestSubagentSessionCannotInviteOrWaitEvenWithTheTools(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	workerSession := room.SessionIDFor(f.roomID, "worker")
	agentsTable := fixtureAgents(t, "boss", "worker", "worker2")

	invite := NewInviteAgent(f.store, &fakeDispatcher{}, agentsTable, "worker", workerSession, "wd", 0, 0, nil)
	res := call(t, invite, map[string]any{"agent_id": "worker2", "task": "sub-sub task"})
	if !res.IsError || !strings.Contains(res.Output, "sub-agents cannot invite agents") {
		t.Fatalf("InviteAgent from a sub-agent session: %+v", res)
	}
	if participants, _ := f.store.Participants(context.Background(), f.roomID); len(participants) != 2 {
		t.Fatalf("the refused invite changed the room: %+v", participants)
	}
	wait := NewWaitAgent(f.store, nil, "worker", workerSession)
	res = call(t, wait, map[string]any{"room_id": f.roomID, "timeout_s": 0})
	if !res.IsError || !strings.Contains(res.Output, "sub-agents cannot invite agents") {
		t.Fatalf("WaitAgent from a sub-agent session: %+v", res)
	}
	// The room's owner is not a guest: both still work.
	if res := call(t, f.wait, map[string]any{"room_id": f.roomID, "timeout_s": 0}); res.IsError {
		t.Fatalf("the owner's WaitAgent: %s", res.Output)
	}
}

// If the room cannot be read the rule is applied, not skipped.
func TestInviteAndWaitRefuseWhenTheRoomCannotBeRead(t *testing.T) {
	store := newRoomStore(t)
	agentsTable := fixtureAgents(t, "boss", "worker")
	invite := NewInviteAgent(store, &fakeDispatcher{}, agentsTable, "boss", "chat-boss", "wd", 0, 0, nil)
	wait := NewWaitAgent(store, nil, "boss", "chat-boss")
	store.Close()
	inputs := map[string]map[string]any{
		"InviteAgent": {"agent_id": "worker", "task": "x"},
		"WaitAgent":   {"room_id": "rm-x"},
	}
	for name, tool := range map[string]Tool{"InviteAgent": invite, "WaitAgent": wait} {
		res := call(t, tool, inputs[name])
		if !res.IsError || !strings.Contains(res.Output, "sub-agents cannot invite agents") {
			t.Errorf("%s with an unreadable store: %+v", name, res)
		}
	}
}

// An interrupted result is final for WaitAgent (it does not keep waiting) and
// ReturnResult refuses it; a new invite opens the agent again.
func TestWaitAgentReportsAnInterruptedResultAndReinviteWorks(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	if changed, err := f.store.CloseResult(context.Background(), f.roomID, "worker", room.ResultInterrupted, "the turn was stopped", ""); err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	res := f.waitFor(map[string]any{"timeout_s": 5})
	if res.IsError || !strings.Contains(res.Output, `"status":"interrupted"`) || !strings.Contains(res.Output, `"timed_out":false`) {
		t.Fatalf("wait = %+v", res)
	}
	if res := f.returnResult("worker", `{"summary":"late"}`); !res.IsError || !strings.Contains(res.Output, "interrupted") {
		t.Fatalf("ReturnResult after an interruption = %+v", res)
	}
	if res := f.inviteSchema("worker", "another job", summarySchema); res.IsError {
		t.Fatalf("a new invite after an interruption: %s", res.Output)
	}
	if res := f.waitFor(map[string]any{"timeout_s": 0}); !strings.Contains(res.Output, `"status":"running"`) {
		t.Fatalf("the new invite must be waiting for its result: %s", res.Output)
	}
}

// The same call id with another task or schema is an error the model sees, not
// a silent no-op that hides the difference.
func TestInviteAgentSameCallDifferentContentIsRefused(t *testing.T) {
	f := newResultFixture(t)
	if res := f.inviteWithCall("call-1", "worker", "do it", summarySchema); res.IsError {
		t.Fatalf("invite: %s", res.Output)
	}
	if res := f.inviteWithCall("call-1", "worker", "do something else", summarySchema); !res.IsError || !strings.Contains(res.Output, "different") {
		t.Fatalf("same call, other task = %+v", res)
	}
	other := `{"type":"object","properties":{"x":{"type":"string"}}}`
	if res := f.inviteWithCall("call-1", "worker", "do it", other); !res.IsError || !strings.Contains(res.Output, "different") {
		t.Fatalf("same call, other schema = %+v", res)
	}
	if res := f.inviteWithCall("call-1", "worker", "do it", summarySchema); res.IsError {
		t.Fatalf("the same call again must stay a no-op: %s", res.Output)
	}
}

// The first invites of a chat may come at once (a workflow's agent() calls):
// they must all land in one room.
func TestFirstInvitesAtOnceShareOneRoom(t *testing.T) {
	for range 10 {
		store := newRoomStore(t)
		names := []string{"w1", "w2", "w3", "w4"}
		table := fixtureAgents(t, append([]string{"boss"}, names...)...)
		start, results := make(chan struct{}), make(chan Result)
		for _, name := range names {
			invite := NewInviteAgent(store, nopDispatcher{}, table, "boss", "chat-boss", "wd", 0, 0, nil)
			go func() {
				<-start
				results <- invite.Execute(context.Background(), json.RawMessage(fmt.Sprintf(`{"agent_id":%q,"task":"do it"}`, name)))
			}()
		}
		close(start)
		for range names {
			if res := <-results; res.IsError {
				t.Error(res.Output)
			}
		}
		rooms, err := store.ListRooms(context.Background(), 10)
		if err != nil || len(rooms) != 1 {
			t.Fatalf("rooms: %+v, %v", rooms, err)
		}
		if members, err := store.Participants(context.Background(), rooms[0].ID); err != nil || len(members) != len(names)+1 {
			t.Fatalf("members: %+v, %v", members, err)
		}
	}
}

type nopDispatcher struct{}

func (nopDispatcher) Dispatch(context.Context, string, string, string, string, []string) error {
	return nil
}
