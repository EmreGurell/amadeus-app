package httpapi

import (
	"context"
	"errors"
	"slices"
	"testing"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
)

// H2.9d fix 1: a chat's ToolSearch decision is made once and kept, in the
// durable record (rooms.db) and in the process; -tool-search on|off overrides
// it without changing it.

type scriptedToolSearchRecords struct {
	readErr, writeErr error
	deferred, found   bool
	writes            int
}

func (s *scriptedToolSearchRecords) SetSessionToolSearch(_ context.Context, _ string, deferred bool) error {
	s.writes++
	if s.writeErr != nil {
		return s.writeErr
	}
	s.deferred, s.found = deferred, true
	return nil
}

func (s *scriptedToolSearchRecords) SessionToolSearch(context.Context, string) (bool, bool, error) {
	return s.deferred, s.found, s.readErr
}

func TestChatToolSearchPriorAndRecord(t *testing.T) {
	ctx := context.Background()
	fake := &scriptedToolSearchRecords{}
	deps := &HarnessDeps{toolSearchRecords: fake}

	if prior, noRecord := chatToolSearchPrior(ctx, deps, "chat-1"); prior != nil || noRecord {
		t.Fatalf("nothing recorded: prior=%v noRecord=%v", prior, noRecord)
	}
	recordChatToolSearch(ctx, deps, "chat-1", true)
	recordChatToolSearch(ctx, deps, "chat-1", false) // the first decision holds
	if prior, _ := chatToolSearchPrior(ctx, deps, "chat-1"); prior == nil || !*prior {
		t.Fatalf("recorded deferred, read %v", prior)
	}
	if fake.writes != 1 {
		t.Fatalf("%d durable writes for one decision", fake.writes)
	}

	// A durable write that fails: the process still holds the decision.
	failing := &HarnessDeps{toolSearchRecords: &scriptedToolSearchRecords{writeErr: errors.New("disk")}}
	recordChatToolSearch(ctx, failing, "chat-2", false)
	if prior, _ := chatToolSearchPrior(ctx, failing, "chat-2"); prior == nil || *prior {
		t.Fatalf("after a failed write, read %v", prior)
	}

	// A record that cannot be read, and none in the process: no prior, and
	// the turn is told not to record its own decision.
	unreadable := &HarnessDeps{toolSearchRecords: &scriptedToolSearchRecords{readErr: errors.New("disk")}}
	if prior, noRecord := chatToolSearchPrior(ctx, unreadable, "chat-3"); prior != nil || !noRecord {
		t.Fatalf("unreadable: prior=%v noRecord=%v", prior, noRecord)
	}

	// No store at all: the process alone keeps it.
	bare := &HarnessDeps{}
	recordChatToolSearch(ctx, bare, "chat-4", true)
	if prior, _ := chatToolSearchPrior(ctx, bare, "chat-4"); prior == nil || !*prior {
		t.Fatalf("without a store, read %v", prior)
	}
}

func TestNativeChatToolSearchDecisionIsKeptAcrossTurns(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second []string
		wantDeferred  bool
	}{
		{"3 tools then 12", []string{"small"}, []string{"small", "big"}, false},
		{"12 tools then 3", []string{"small", "big"}, []string{"small"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			small := newMCPFake(t, "a1", "a2", "a3")
			big := newMCPFake(t, "b1", "b2", "b3", "b4", "b5", "b6", "b7", "b8", "b9")
			f := newMCPChatFixture(t, httpMCPSkill("small", "Küçük", small.srv.URL, nil), httpMCPSkill("big", "Büyük", big.srv.URL, nil))
			if f.deps.Engine.Room == nil {
				openGoalRoomStore(t, f.deps) // the durable record
			}
			skillsOf := func(ids ...string) {
				a := f.agent
				a.SkillIDs = ids
				if err := f.deps.Engine.Agents.Update(a.ID, a); err != nil {
					t.Fatal(err)
				}
			}
			listed := func() []string { return toolNamesOf(t, f.llm.rawTools(t, f.llm.count()-1)) }
			assertShape := func(step string, deferred bool) {
				t.Helper()
				names := listed()
				if got := slices.Contains(names, tools.ToolToolSearch); got != deferred {
					t.Fatalf("%s: ToolSearch on the list = %v, want %v: %v", step, got, deferred, names)
				}
				if got := slices.Contains(names, tools.ToolCallTool); got != deferred {
					t.Fatalf("%s: CallTool on the list = %v, want %v", step, got, deferred)
				}
			}

			skillsOf(tc.first...)
			f.llm.queue(sseText("bir"))
			session, _, _ := f.runTurn(t, map[string]any{"agent_id": "circe"})
			firstDeferred := len(tc.first) > 1
			assertShape("first turn", firstDeferred)

			// The tool set changes; the shape does not.
			skillsOf(tc.second...)
			f.llm.queue(sseText("iki"))
			f.runTurn(t, map[string]any{"agent_id": "circe", "cli_session_id": session.CLISessionID})
			assertShape("second turn", tc.wantDeferred)

			// The gateway restarts: the process forgets, the record does not.
			f.deps.toolSearchMemory.reset()
			f.llm.queue(sseText("üç"))
			f.runTurn(t, map[string]any{"agent_id": "circe", "cli_session_id": session.CLISessionID})
			assertShape("after a restart", tc.wantDeferred)

			// The flag overrides the record, and does not change it.
			f.deps.ToolSearch = engine.ToolSearchOn
			if tc.wantDeferred {
				f.deps.ToolSearch = engine.ToolSearchOff
			}
			f.llm.queue(sseText("dört"))
			f.runTurn(t, map[string]any{"agent_id": "circe", "cli_session_id": session.CLISessionID})
			assertShape("forced", !tc.wantDeferred)
			f.deps.ToolSearch = ""
			f.llm.queue(sseText("beş"))
			f.runTurn(t, map[string]any{"agent_id": "circe", "cli_session_id": session.CLISessionID})
			assertShape("flag back to auto", tc.wantDeferred)
		})
	}
}
