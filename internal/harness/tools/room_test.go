package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
)

func newRoomStore(t *testing.T) *room.Store {
	t.Helper()
	s, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func fixtureAgents(t *testing.T, ids ...string) *agents.Table {
	t.Helper()
	table := agents.New()
	for _, id := range ids {
		if err := table.Add(agents.Agent{ID: id, Name: id, Brand: "claude"}); err != nil {
			t.Fatalf("Add(%s): %v", id, err)
		}
	}
	return table
}

func call(t *testing.T, tool Tool, input any) Result {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Execute(context.Background(), json.RawMessage(raw))
}

// dispatchCall is one recorded RoomDispatcher.Dispatch invocation.
type dispatchCall struct {
	agentID, sessionID, workDir, prompt string
	preApproved                         []string
}

// fakeDispatcher stands in for internal/httpapi's real implementation
// (which enqueues onto H2's sessionlog store) - room tool tests only need to
// assert THAT a dispatch happened and with what arguments, not that a real
// turn ran; that end-to-end proof belongs to internal/httpapi's own
// integration test (Amadeus#21 R3), which wires the real dispatcher.
type fakeDispatcher struct {
	mu    sync.Mutex
	calls []dispatchCall
	err   error
}

func (f *fakeDispatcher) Dispatch(_ context.Context, agentID, sessionID, workDir, prompt string, preApproved []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, dispatchCall{agentID, sessionID, workDir, prompt, preApproved})
	return f.err
}

// --- InviteAgent ---

func TestInviteAgentRejectsUnknownAgent(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot")
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "ghost", "task": "bir şey yap"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
		t.Fatalf("res = %+v, want invalid_input for an unknown agent", res)
	}
}

func TestInviteAgentSchemaExplainsBrandParticipants(t *testing.T) {
	tool := NewInviteAgent(nil, nil, nil, "pilot", "sess-pilot", "wd", 40, 3, nil)
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	description := schema.Properties["agent_id"].Description
	for _, required := range []string{"gerçek ajanın kimliği", "ham marka katılımcısı", "brand:claude", "brand:codex"} {
		if !strings.Contains(description, required) {
			t.Fatalf("agent_id description = %q, want %q", description, required)
		}
	}
}

func TestInviteAgentResolvesBrandAliases(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			store := newRoomStore(t)
			brandAccounts := accounts.New()
			if err := brandAccounts.Add(accounts.Account{ID: brand + "-cli", Brand: brand, Command: brand, Active: true}); err != nil {
				t.Fatal(err)
			}
			dispatcher := &fakeDispatcher{}
			tool := NewInviteAgentWithBrands(store, dispatcher, fixtureAgents(t, "pilot"), brandAccounts,
				"pilot", "sess-pilot", "wd", 40, 3, nil)
			res := call(t, tool, map[string]string{"agent_id": brand, "task": "incele"})
			targetID := "brand:" + brand
			if res.IsError || !strings.HasPrefix(res.Output, targetID+" odaya davet edildi") || !strings.Contains(res.Output, "@"+brand) {
				t.Fatalf("brand alias invite = %+v, want %s", res, targetID)
			}
			roomID, found, err := store.RoomForSession(context.Background(), "sess-pilot")
			if err != nil || !found {
				t.Fatalf("room = %q, found=%v, err=%v", roomID, found, err)
			}
			participants, err := store.Participants(context.Background(), roomID)
			if err != nil {
				t.Fatal(err)
			}
			sessionID := room.SessionIDFor(roomID, targetID)
			if len(participants) != 2 || participants[1].AgentID != targetID || participants[1].SessionID != sessionID {
				t.Fatalf("brand alias participants = %+v, want %s with session %s", participants, targetID, sessionID)
			}
			if len(dispatcher.calls) != 1 || dispatcher.calls[0].agentID != targetID || dispatcher.calls[0].sessionID != sessionID {
				t.Fatalf("brand alias dispatch = %+v, want %s with session %s", dispatcher.calls, targetID, sessionID)
			}
		})
	}
}

func TestInviteAgentRealAgentWinsOverBrandAlias(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			store := newRoomStore(t)
			dispatcher := &fakeDispatcher{}
			tool := NewInviteAgentWithBrands(store, dispatcher, fixtureAgents(t, "pilot", brand), nil,
				"pilot", "sess-pilot", "wd", 40, 3, nil)
			res := call(t, tool, map[string]string{"agent_id": brand, "task": "incele"})
			if res.IsError || !strings.HasPrefix(res.Output, brand+" odaya davet edildi") {
				t.Fatalf("real agent invite = %+v, want %s without a brand account", res, brand)
			}
			roomID, found, err := store.RoomForSession(context.Background(), "sess-pilot")
			if err != nil || !found {
				t.Fatalf("room = %q, found=%v, err=%v", roomID, found, err)
			}
			participants, err := store.Participants(context.Background(), roomID)
			if err != nil {
				t.Fatal(err)
			}
			sessionID := room.SessionIDFor(roomID, brand)
			if len(participants) != 2 || participants[1].AgentID != brand || participants[1].SessionID != sessionID {
				t.Fatalf("real agent participants = %+v, want %s with session %s", participants, brand, sessionID)
			}
			if len(dispatcher.calls) != 1 || dispatcher.calls[0].agentID != brand || dispatcher.calls[0].sessionID != sessionID {
				t.Fatalf("real agent dispatch = %+v, want %s with session %s", dispatcher.calls, brand, sessionID)
			}
		})
	}
}

func TestInviteAgentRejectsUnsupportedBrandAliases(t *testing.T) {
	store := newRoomStore(t)
	brandAccounts := accounts.New()
	for _, brand := range []string{"claude", "codex"} {
		if err := brandAccounts.Add(accounts.Account{ID: brand + "-cli", Brand: brand, Command: brand, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	dispatcher := &fakeDispatcher{}
	tool := NewInviteAgentWithBrands(store, dispatcher, fixtureAgents(t, "pilot"), brandAccounts,
		"pilot", "sess-pilot", "wd", 40, 3, nil)
	for _, id := range []string{"chatgpt", "gpt", "Codex", "Claude", " codex ", "claude ", "brand:chatgpt"} {
		t.Run(id, func(t *testing.T) {
			res := call(t, tool, map[string]string{"agent_id": id, "task": "incele"})
			want := ClassInvalidInput + ": böyle bir ajan yok: " + id + " (ham marka katılımcıları: brand:claude, brand:codex, brand:antigravity)"
			if !res.IsError || res.Output != want {
				t.Fatalf("unsupported brand alias invite = %+v, want %q", res, want)
			}
		})
	}
	if roomID, found, err := store.RoomForSession(context.Background(), "sess-pilot"); err != nil || found {
		t.Fatalf("rejected invite created room = %q, found=%v, err=%v", roomID, found, err)
	}
	if len(dispatcher.calls) != 0 {
		t.Fatalf("rejected invite dispatched = %+v", dispatcher.calls)
	}
}

func TestInviteAgentBrandAliasesRequireCLIAccount(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			store := newRoomStore(t)
			brandAccounts := accounts.New()
			for _, account := range []accounts.Account{
				{ID: brand + "-api", Brand: brand, Auth: accounts.AuthAPIKey, SecretRef: brand + "-key", Command: brand, Active: true},
				{ID: brand + "-off", Brand: brand, Command: brand},
			} {
				if err := brandAccounts.Add(account); err != nil {
					t.Fatal(err)
				}
			}
			dispatcher := &fakeDispatcher{}
			tool := NewInviteAgentWithBrands(store, dispatcher, fixtureAgents(t, "pilot"), brandAccounts,
				"pilot", "sess-pilot", "wd", 40, 3, nil)
			res := call(t, tool, map[string]string{"agent_id": brand, "task": "incele"})
			if !res.IsError || res.Output != ClassInvalidInput+": CLI hesabı yok" {
				t.Fatalf("brand alias without a CLI account = %+v, want the existing account error", res)
			}
			if roomID, found, err := store.RoomForSession(context.Background(), "sess-pilot"); err != nil || found {
				t.Fatalf("rejected invite created room = %q, found=%v, err=%v", roomID, found, err)
			}
			if len(dispatcher.calls) != 0 {
				t.Fatalf("rejected invite dispatched = %+v", dispatcher.calls)
			}
		})
	}
}

func TestInviteAgentBrandAliasesDoNotRequireAgentTable(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			store := newRoomStore(t)
			brandAccounts := accounts.New()
			if err := brandAccounts.Add(accounts.Account{ID: brand + "-cli", Brand: brand, Command: brand, Active: true}); err != nil {
				t.Fatal(err)
			}
			tool := NewInviteAgentWithBrands(store, &fakeDispatcher{}, nil, brandAccounts,
				"pilot", "sess-pilot", "wd", 40, 3, nil)
			res := call(t, tool, map[string]string{"agent_id": brand, "task": "incele"})
			if res.IsError || !strings.HasPrefix(res.Output, "brand:"+brand+" odaya davet edildi") {
				t.Fatalf("brand alias with nil agent table = %+v, want success", res)
			}
		})
	}
}

func TestInviteAgentBrandAliasesRejectSelfInvite(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			store := newRoomStore(t)
			brandAccounts := accounts.New()
			if err := brandAccounts.Add(accounts.Account{ID: brand + "-cli", Brand: brand, Command: brand, Active: true}); err != nil {
				t.Fatal(err)
			}
			tool := NewInviteAgentWithBrands(store, &fakeDispatcher{}, fixtureAgents(t, "coder"), brandAccounts,
				"brand:"+brand, "sess-brand", "wd", 40, 3, nil)
			res := call(t, tool, map[string]string{"agent_id": brand, "task": "incele"})
			if !res.IsError || res.Output != ClassInvalidInput+": kendini davet edemezsin" {
				t.Fatalf("brand alias self-invite = %+v, want self-invite error", res)
			}
			if roomID, found, err := store.RoomForSession(context.Background(), "sess-brand"); err != nil || found {
				t.Fatalf("self-invite created room = %q, found=%v, err=%v", roomID, found, err)
			}
		})
	}
}

func TestInviteAgentBrandAliasesKeepDisabledAgentCollision(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			store := newRoomStore(t)
			table := fixtureAgents(t, "pilot")
			if err := table.Add(agents.Agent{ID: brand, Name: brand, Brand: brand, Disabled: true}); err != nil {
				t.Fatal(err)
			}
			tool := NewInviteAgent(store, &fakeDispatcher{}, table,
				"pilot", "sess-pilot", "wd", 40, 3, nil)
			res := call(t, tool, map[string]string{"agent_id": brand, "task": "incele"})
			want := ClassInvalidInput + ": " + brand + " ajanı devre dışı bırakılmış - davet edilemez"
			if !res.IsError || res.Output != want {
				t.Fatalf("disabled brand-named agent invite = %+v, want %q", res, want)
			}
		})
	}
}

func TestBrandInviteUsesSyntheticIdentityAndRequiresAnActiveAccount(t *testing.T) {
	store := newRoomStore(t)
	brandAccounts := accounts.New()
	if err := brandAccounts.Add(accounts.Account{ID: "codex-api", Brand: "codex", Auth: accounts.AuthAPIKey, SecretRef: "codex-key", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := brandAccounts.Add(accounts.Account{ID: "codex-off", Brand: "codex", Command: "codex"}); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{}
	tool := NewInviteAgentWithBrands(store, dispatcher, fixtureAgents(t, "coder"), brandAccounts,
		"brand:claude", "chat-raw-claude", "wd", 40, 3, []string{"Write:result.txt"})

	missing := call(t, tool, map[string]string{"agent_id": "brand:codex", "task": "incele"})
	if !missing.IsError || !strings.Contains(missing.Output, "CLI hesabı yok") {
		t.Fatalf("brand invite without a CLI account = %+v", missing)
	}

	if err := brandAccounts.Update("codex-off", accounts.Account{ID: "codex-off", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	invited := call(t, tool, map[string]string{"agent_id": "brand:codex", "task": "incele"})
	if invited.IsError {
		t.Fatalf("brand invite = %+v", invited)
	}
	roomID, found, err := store.RoomForSession(context.Background(), "chat-raw-claude")
	if err != nil || !found {
		t.Fatalf("brand caller room = %q, found=%v, err=%v", roomID, found, err)
	}
	participants, err := store.Participants(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if len(participants) != 2 || participants[1].AgentID != "brand:codex" || participants[1].SessionID != room.SessionIDFor(roomID, "brand:codex") {
		t.Fatalf("brand room participants = %+v", participants)
	}
	if len(dispatcher.calls) != 1 || dispatcher.calls[0].agentID != "brand:codex" || !reflect.DeepEqual(dispatcher.calls[0].preApproved, []string{"Write:result.txt"}) {
		t.Fatalf("brand dispatch = %+v, want Codex target with transferred grant", dispatcher.calls)
	}
}

func TestBrandInviteDoesNotRequireAgentTable(t *testing.T) {
	store := newRoomStore(t)
	brandAccounts := accounts.New()
	if err := brandAccounts.Add(accounts.Account{ID: "codex-cli", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	tool := NewInviteAgentWithBrands(store, &fakeDispatcher{}, nil, brandAccounts,
		"brand:claude", "chat-brand-claude", "wd", 40, 3, nil)

	res := call(t, tool, map[string]string{"agent_id": "brand:codex", "task": "incele"})
	if res.IsError {
		t.Fatalf("brand invite with nil agent table = %+v, want success", res)
	}
}

func TestResolveRoomMentionTargetsKeepsAgentCollisionAndResolvesBrandAliases(t *testing.T) {
	if got, want := ResolveRoomMentionTargets("@claude @codex @brand:codex", fixtureAgents(t, "claude")), []string{"claude", "brand:codex", "brand:codex"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("resolved mentions = %v, want %v", got, want)
	}
}

func TestResolveRoomMentionTargetsKeepsUnknownAliasesAndNilTable(t *testing.T) {
	content := "@claude @codex @brand:claude @brand:codex @chatgpt @gpt @ghost @codex"
	tests := []struct {
		name  string
		table *agents.Table
		want  []string
	}{
		{"nil table", nil, []string{"brand:claude", "brand:codex", "brand:claude", "brand:codex", "chatgpt", "gpt", "ghost"}},
		{"codex collision", fixtureAgents(t, "codex"), []string{"brand:claude", "codex", "brand:claude", "brand:codex", "chatgpt", "gpt", "ghost"}},
		{"both collisions", fixtureAgents(t, "codex", "claude"), []string{"claude", "codex", "brand:claude", "brand:codex", "chatgpt", "gpt", "ghost"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ResolveRoomMentionTargets(content, test.table); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("resolved mentions = %v, want %v", got, test.want)
			}
		})
	}
}

func TestInviteAgentRejectsSelfInvite(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot")
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "pilot", "task": "bir şey yap"})
	if !res.IsError {
		t.Fatalf("res = %+v, want an error for self-invite", res)
	}
}

// TestInviteAgentRejectsDisabledTarget covers OA-05: inviting an agent that
// has been taken out of routing (agents.Agent.Disabled) must fail the same
// way router.go's CLI path and (since OA-03 Faz B) the native engine's
// resolveAgent already refuse to run one - a room invite is a third way to
// reach a disabled agent's turn and must not be the exception.
func TestInviteAgentRejectsDisabledTarget(t *testing.T) {
	store := newRoomStore(t)
	tbl := agents.New()
	_ = tbl.Add(agents.Agent{ID: "pilot", Name: "pilot", Brand: "claude"})
	_ = tbl.Add(agents.Agent{ID: "retired", Name: "retired", Brand: "claude", Disabled: true})
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "retired", "task": "bir şey yap"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
		t.Fatalf("res = %+v, want invalid_input for a disabled target", res)
	}
}

// TestInviteAgentAllowsUnconfiguredDelegation is OA-05's own backward-
// compat guarantee: every agent written before the delegation field existed
// (and every one since that has not touched it) has the zero
// Delegation{}, which must keep behaving exactly as it did before this
// fix - unrestricted - or shipping this would silently break every live
// room-delegation flow (see delegationConfigured's doc). fixtureAgents'
// agents all have the zero Delegation, so this only makes the guarantee
// explicit rather than relying on every other passing test to imply it.
func TestInviteAgentAllowsUnconfiguredDelegation(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder")
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "coder", "task": "bir şey yap"})
	if res.IsError {
		t.Fatalf("res = %+v, want an unconfigured-Delegation caller to invite freely", res)
	}
}

func TestInviteAgentReopensManuallyClosedRoom(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder")
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 0, 0, nil)
	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "ilk iş"}); res.IsError {
		t.Fatalf("first invite = %+v", res)
	}
	roomID, _, _ := store.RoomForSession(context.Background(), "sess-pilot")
	if err := store.CloseRoom(context.Background(), roomID, "pilot", ""); err != nil {
		t.Fatal(err)
	}
	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "ikinci iş"}); res.IsError {
		t.Fatalf("invite after manual close = %+v, want the room reopened", res)
	}
	rm, _ := store.Get(context.Background(), roomID)
	if rm.Status != room.StatusOpen {
		t.Fatalf("status = %s, want open", rm.Status)
	}
}

// TestInviteAgentRejectsWhenDelegationDisabled covers OA-05 kabul #2's
// delegation_enabled=false case - but only once the caller has actually
// configured a delegation policy (here via a positive MaxDepth with
// Enabled left false), never for the zero-value default (see the
// unconfigured test above).
func TestInviteAgentRejectsWhenDelegationDisabled(t *testing.T) {
	store := newRoomStore(t)
	tbl := agents.New()
	_ = tbl.Add(agents.Agent{ID: "pilot", Name: "pilot", Brand: "claude", Delegation: agents.Delegation{MaxDepth: 3}})
	_ = tbl.Add(agents.Agent{ID: "coder", Name: "coder", Brand: "claude"})
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "coder", "task": "bir şey yap"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
		t.Fatalf("res = %+v, want invalid_input when delegation.enabled=false is explicit policy", res)
	}
}

// TestInviteAgentEnforcesAllowedAgentsAllowlist covers OA-05 kabul #2's
// "allowlist dışı hedef" case in both directions: a target outside
// AllowedAgents is refused, and one inside it is let through - proving the
// allowlist is a real boundary, not merely descriptive metadata.
func TestInviteAgentEnforcesAllowedAgentsAllowlist(t *testing.T) {
	store := newRoomStore(t)
	tbl := agents.New()
	_ = tbl.Add(agents.Agent{
		ID: "pilot", Name: "pilot", Brand: "claude",
		Delegation: agents.Delegation{Enabled: true, AllowedAgents: []string{"coder"}},
	})
	_ = tbl.Add(agents.Agent{ID: "coder", Name: "coder", Brand: "claude"})
	_ = tbl.Add(agents.Agent{ID: "outsider", Name: "outsider", Brand: "claude"})
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	if res := call(t, tool, map[string]string{"agent_id": "outsider", "task": "x"}); !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput) {
		t.Fatalf("outsider: res = %+v, want invalid_input (not in AllowedAgents)", res)
	}
	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "x"}); res.IsError {
		t.Fatalf("coder: res = %+v, want success (listed in AllowedAgents)", res)
	}
}

func TestInviteAgentCreatesARoomOnFirstCall(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder")
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "coder", "task": "backendi yaz"})
	if res.IsError {
		t.Fatalf("Execute: %+v", res)
	}

	roomID, found, err := store.RoomForSession(context.Background(), "sess-pilot")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("inviter's own session should now belong to a room")
	}

	rm, err := store.Get(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if rm.WorkDir != "wd" {
		t.Fatalf("room work_dir = %q, want the inviter's own workdir", rm.WorkDir)
	}

	participants, err := store.Participants(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if len(participants) != 2 {
		t.Fatalf("participants = %+v, want pilot + coder", participants)
	}

	msgs, _ := store.Messages(context.Background(), roomID, 0, 0)
	if len(msgs) != 1 || msgs[0].Content != "backendi yaz" || msgs[0].Type != room.MessageTypeInvite {
		t.Fatalf("messages = %+v, want one invite message with the task text", msgs)
	}
}

func TestInviteAgentReusesTheExistingRoomOnSecondCall(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder", "qa")
	tool := NewInviteAgent(store, &fakeDispatcher{}, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "backendi yaz"}); res.IsError {
		t.Fatalf("first invite: %+v", res)
	}
	firstRoomID, _, _ := store.RoomForSession(context.Background(), "sess-pilot")

	if res := call(t, tool, map[string]string{"agent_id": "qa", "task": "test et"}); res.IsError {
		t.Fatalf("second invite: %+v", res)
	}
	secondRoomID, _, _ := store.RoomForSession(context.Background(), "sess-pilot")

	if firstRoomID != secondRoomID {
		t.Fatalf("second invite opened a NEW room (%s), want the same room (%s)", secondRoomID, firstRoomID)
	}
	participants, _ := store.Participants(context.Background(), firstRoomID)
	if len(participants) != 3 {
		t.Fatalf("participants = %+v, want pilot + coder + qa", participants)
	}
}

func TestInviteAgentDoesNotRecreateDeletedRoomsForAnOldSession(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseRoom(ctx, "r1", room.CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteRoom(ctx, "r1"); err != nil {
		t.Fatal(err)
	}

	tool := NewInviteAgent(store, &fakeDispatcher{}, fixtureAgents(t, "pilot", "coder"), "pilot", "sess-pilot", "wd", 40, 3.0, nil)
	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "silinmiş odaya devam et"}); !res.IsError {
		t.Fatalf("deleted room invite = %+v, want a terminal-room error", res)
	}
	rooms, err := store.ListRooms(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 0 {
		t.Fatalf("ListRooms after deleted session invite = %+v, want no replacement room", rooms)
	}
}

func TestInviteAgentDispatchesTheInviteesFirstTurn(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder")
	disp := &fakeDispatcher{}
	tool := NewInviteAgent(store, disp, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "backendi yaz"}); res.IsError {
		t.Fatalf("Execute: %+v", res)
	}

	roomID, _, _ := store.RoomForSession(context.Background(), "sess-pilot")
	disp.mu.Lock()
	defer disp.mu.Unlock()
	if len(disp.calls) != 1 {
		t.Fatalf("dispatch calls = %+v, want exactly 1", disp.calls)
	}
	got := disp.calls[0]
	wantSession := room.SessionIDFor(roomID, "coder")
	wantPrompt := fmt.Sprintf("[pilot] seni bu odaya davet etti: backendi yaz%s", roomReplyInstruction)
	if got.agentID != "coder" || got.sessionID != wantSession || got.workDir != "wd" || got.prompt != wantPrompt {
		t.Fatalf("dispatch call = %+v, want agent=coder session=%s workdir=wd prompt containing the task", got, wantSession)
	}
}

func TestInviteAgentIncludesBoundedSharedHistoryOnlyInGroupRooms(t *testing.T) {
	ctx := context.Background()
	store := newRoomStore(t)
	if _, err := store.CreateRoomWithKind(ctx, "group-invite-history", "pilot", "sess-pilot", "wd",
		40, 3.0, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InviteUser(ctx, "group-invite-history", "reviewer", room.SessionIDFor("group-invite-history", "reviewer")); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < room.GroupHistoryMaxMessages+5; index++ {
		if _, err := store.Post(ctx, "group-invite-history", "reviewer", fmt.Sprintf("ortak geçmiş %02d", index), nil); err != nil {
			t.Fatal(err)
		}
	}

	dispatcher := &fakeDispatcher{}
	tool := NewInviteAgent(store, dispatcher, fixtureAgents(t, "pilot", "coder"), "pilot", "sess-pilot", "wd", 40, 3.0, nil)
	const inviteTask = "Yeni katılımcı için görev"
	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": inviteTask}); res.IsError {
		t.Fatalf("group invite: %+v", res)
	}
	if len(dispatcher.calls) != 1 {
		t.Fatalf("dispatch calls = %+v, want one group invite dispatch", dispatcher.calls)
	}
	groupPrompt := dispatcher.calls[0].prompt
	for _, want := range []string{"Mevcut grup geçmişi (en eskiden yeniye):", "(Önceki mesajların bir kısmı bağlam sınırında gösterilmiyor.)", "ortak geçmiş 05", "ortak geçmiş 24", inviteTask} {
		if !strings.Contains(groupPrompt, want) {
			t.Errorf("group invite prompt omitted %q: %q", want, groupPrompt)
		}
	}
	if strings.Contains(groupPrompt, "ortak geçmiş 04") || strings.Count(groupPrompt, inviteTask) != 1 {
		t.Errorf("group invite prompt should omit truncated history and include the trigger once: %q", groupPrompt)
	}

	if _, err := store.CreateRoom(ctx, "subagent-invite-history", "pilot", "sess-subagent", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Post(ctx, "subagent-invite-history", "pilot", "alt oda geçmişi", nil); err != nil {
		t.Fatal(err)
	}
	subagentDispatcher := &fakeDispatcher{}
	subagentTool := NewInviteAgent(store, subagentDispatcher, fixtureAgents(t, "pilot", "coder"), "pilot", "sess-subagent", "wd", 40, 3.0, nil)
	if res := call(t, subagentTool, map[string]string{"agent_id": "coder", "task": "alt ajan görevi"}); res.IsError {
		t.Fatalf("subagent invite: %+v", res)
	}
	wantSubagentPrompt := fmt.Sprintf("[pilot] seni bu odaya davet etti: alt ajan görevi%s", roomReplyInstruction)
	if len(subagentDispatcher.calls) != 1 || subagentDispatcher.calls[0].prompt != wantSubagentPrompt {
		t.Fatalf("subagent invite prompt = %+v, want unchanged prompt %q", subagentDispatcher.calls, wantSubagentPrompt)
	}
}

// TestInviteAgentForwardsCarriablePreApprovedGrantsExcludingBash covers
// OA-07 (2026-09-13 audit): a night/unattended task's own pre-approved
// grants used to have nowhere to go once it called InviteAgent - the
// invited agent's first turn always started with an empty PreApproved list,
// pausing on its very first bash/write call despite the task having been
// pre-approved for exactly that. bash: is excluded per carriableRoomGrants'
// own doc (same risk internal/httpapi's rememberSessionGrants already
// refuses to carry between an agent's own turns, worse for a DIFFERENT
// agent); a non-bash grant is forwarded through unchanged.
func TestInviteAgentForwardsCarriablePreApprovedGrantsExcludingBash(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder")
	disp := &fakeDispatcher{}
	tool := NewInviteAgent(store, disp, tbl, "pilot", "sess-pilot", "wd", 40, 3.0,
		[]string{"Write:*", "Bash:npm test"})

	if res := call(t, tool, map[string]string{"agent_id": "coder", "task": "backendi yaz"}); res.IsError {
		t.Fatalf("Execute: %+v", res)
	}

	disp.mu.Lock()
	defer disp.mu.Unlock()
	if len(disp.calls) != 1 {
		t.Fatalf("dispatch calls = %+v, want exactly 1", disp.calls)
	}
	got := disp.calls[0].preApproved
	if len(got) != 1 || got[0] != "Write:*" {
		t.Fatalf("preApproved = %v, want only [Write:*] (bash: excluded)", got)
	}
}

func TestInviteAgentReportsDispatchFailure(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "pilot", "coder")
	disp := &fakeDispatcher{err: fmt.Errorf("kuyruk dolu")}
	tool := NewInviteAgent(store, disp, tbl, "pilot", "sess-pilot", "wd", 40, 3.0, nil)

	res := call(t, tool, map[string]string{"agent_id": "coder", "task": "backendi yaz"})
	if !res.IsError || !strings.Contains(res.Output, "zamanlanamadı") {
		t.Fatalf("res = %+v, want an error surfacing the dispatch failure", res)
	}
	// The invite itself is not undone - it already happened and is visible.
	participants, _ := store.Participants(context.Background(), mustRoomID(t, store, "sess-pilot"))
	if len(participants) != 2 {
		t.Fatalf("participants = %+v, want the invite to have gone through despite the dispatch failure", participants)
	}
}

// --- SendMessage ---

func TestPostToRoomFailsOutsideARoom(t *testing.T) {
	store := newRoomStore(t)
	tool := NewPostToRoom(store, &fakeDispatcher{}, "pilot", "sess-pilot", "wd")

	res := call(t, tool, map[string]string{"message": "merhaba"})
	if !res.IsError {
		t.Fatal("posting from a session with no room should fail")
	}
}

func TestPostToRoomSucceedsAndReturnsSeq(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r1", "coder", room.SessionIDFor("r1", "coder"), "task"); err != nil {
		t.Fatal(err)
	}
	tool := NewPostToRoom(store, &fakeDispatcher{}, "pilot", "sess-pilot", "wd")

	res := call(t, tool, map[string]string{"message": "@coder durum nedir?"})
	if res.IsError || !strings.Contains(res.Output, "seq 2") {
		t.Fatalf("res = %+v, want a successful post reporting seq 2 (seq 1 is coder's own invite message)", res)
	}
}

// TestPostToRoomWarnsWhenNoOneIsMentioned is OA-11's own regression test
// (2026-09-13 audit, live incident: a user posted "onayı nasıl verebilirim"
// into a room with no @mention, nobody was ever dispatched, and the API
// still returned a bare success - a silent no-op the user waited on). The
// message still posts (mentioning no one is not an error on its own), but
// the result now says so instead of reporting a clean, silent success.
func TestPostToRoomWarnsWhenNoOneIsMentioned(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	tool := NewPostToRoom(store, &fakeDispatcher{}, "pilot", "sess-pilot", "wd")

	res := call(t, tool, map[string]string{"message": "durum nedir?"})
	if !res.IsError || !strings.Contains(res.Output, "seq 1") || !strings.Contains(res.Output, "@agent_id") {
		t.Fatalf("res = %+v, want a warning that no agent was mentioned", res)
	}

	msgs, err := store.Messages(ctx, "r1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "durum nedir?" {
		t.Fatalf("messages = %+v, want the message posted despite the warning", msgs)
	}
}

func TestPostToRoomSelfMentionStartsNoTurnForTheAuthor(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coder", "brand:codex"} {
		if _, err := store.Invite(ctx, "r1", id, room.SessionIDFor("r1", id), "yaz"); err != nil {
			t.Fatal(err)
		}
	}
	disp := &fakeDispatcher{}
	coder := NewPostToRoom(store, disp, "coder", room.SessionIDFor("r1", "coder"), "wd")

	res := call(t, coder, map[string]string{"message": "@coder olarak bitirdim"})
	if !res.IsError || !strings.Contains(res.Output, "yalnız kendini") {
		t.Fatalf("res = %+v, want to be told that only itself was named", res)
	}
	if len(disp.calls) != 0 {
		t.Fatalf("dispatch calls = %+v, want none for a self mention", disp.calls)
	}

	// Its short brand name is the same participant; the other one still wakes.
	codex := NewPostToRoom(store, disp, "brand:codex", room.SessionIDFor("r1", "brand:codex"), "wd")
	if res := call(t, codex, map[string]string{"message": "@codex bitti, sıra @coder"}); res.IsError {
		t.Fatalf("res = %+v, want success", res)
	}
	if len(disp.calls) != 1 || disp.calls[0].agentID != "coder" {
		t.Fatalf("dispatch calls = %+v, want only coder", disp.calls)
	}
	msgs, err := store.Messages(ctx, "r1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last := msgs[len(msgs)-1]; !reflect.DeepEqual(last.Mentions, []string{"coder"}) || !strings.Contains(last.Content, "@codex") {
		t.Fatalf("last message = %+v, want the text kept and only coder addressed", last)
	}
}

func TestPostToRoomFlagsMentionOfSomeoneNeverInvited(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	disp := &fakeDispatcher{}
	tool := NewPostToRoom(store, disp, "pilot", "sess-pilot", "wd")

	res := call(t, tool, map[string]string{"message": "@coder bakar mısın"})
	if !res.IsError || !strings.Contains(res.Output, "coder") {
		t.Fatalf("res = %+v, want an error naming the never-invited mention", res)
	}

	// Amadeus#21 Acceptance Criteria #10: the message itself is not swallowed.
	msgs, _ := store.Messages(ctx, "r1", 0, 0)
	if len(msgs) != 1 || msgs[0].Content != "@coder bakar mısın" {
		t.Fatalf("messages = %+v, want the message still stored", msgs)
	}
	if len(disp.calls) != 0 {
		t.Fatalf("dispatch calls = %+v, want none for an unknown mention", disp.calls)
	}
}

func TestPostToRoomMentionRejoinsADepartedParticipantAndDispatches(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r1", "coder", room.SessionIDFor("r1", "coder"), "yaz"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Leave(ctx, "r1", "coder", "bitti"); err != nil {
		t.Fatal(err)
	}

	disp := &fakeDispatcher{}
	tool := NewPostToRoom(store, disp, "pilot", "sess-pilot", "wd")
	res := call(t, tool, map[string]string{"message": "@coder tekrar bakar mısın"})
	if res.IsError {
		t.Fatalf("res = %+v, want mentioning a departed participant to succeed (auto-rejoin)", res)
	}

	participants, _ := store.Participants(ctx, "r1")
	for _, p := range participants {
		if p.AgentID == "coder" && p.LeftAt != nil {
			t.Fatal("coder should be active again after being mentioned")
		}
	}
	if len(disp.calls) != 1 || disp.calls[0].agentID != "coder" {
		t.Fatalf("dispatch calls = %+v, want exactly one for coder", disp.calls)
	}
}

func TestPostToRoomDispatchesEveryDistinctMention(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coder", "qa"} {
		if _, err := store.Invite(ctx, "r1", id, room.SessionIDFor("r1", id), "task"); err != nil {
			t.Fatal(err)
		}
	}

	disp := &fakeDispatcher{}
	tool := NewPostToRoom(store, disp, "pilot", "sess-pilot", "wd")
	if res := call(t, tool, map[string]string{"message": "@coder ve @qa ikiniz de bakın"}); res.IsError {
		t.Fatalf("Execute: %+v", res)
	}

	if len(disp.calls) != 2 {
		t.Fatalf("dispatch calls = %+v, want exactly 2 (coder, qa)", disp.calls)
	}
	// OA-07 kabul #2: a mention re-dispatch is NOT a fresh invite - it must
	// never carry preApproved. That participant's own turn-to-turn grants
	// flow through HarnessDeps.carriedSessionGrants instead (a separate,
	// pre-existing mechanism this test's fakeDispatcher does not model).
	for _, c := range disp.calls {
		if c.preApproved != nil {
			t.Fatalf("dispatch call %+v: preApproved = %v, want nil for a mention re-dispatch", c, c.preApproved)
		}
	}
}

func TestPostToRoomDispatchesSharedHistoryOnlyInGroupRooms(t *testing.T) {
	ctx := context.Background()
	store := newRoomStore(t)
	if _, err := store.CreateRoomWithKind(ctx, "group-history", "a", "group-history.a", "wd", 40, 3, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InviteUser(ctx, "group-history", "c", room.SessionIDFor("group-history", "c")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InviteWithActor(ctx, "group-history", "a", "b", room.SessionIDFor("group-history", "b"), "B için inceleme görevi"); err != nil {
		t.Fatal(err)
	}
	for _, post := range []struct{ author, content string }{
		{"a", "A'nın ortak notu"},
		{"b", "B'nin ortak notu"},
	} {
		if _, err := store.Post(ctx, "group-history", post.author, post.content, nil); err != nil {
			t.Fatal(err)
		}
	}

	dispatcher := &fakeDispatcher{}
	trigger := "@c yalnızca bir kez görünen tetikleyici"
	if _, err := PostToRoomAndDispatch(ctx, store, dispatcher, nil, "group-history", "a", "wd", trigger); err != nil {
		t.Fatal(err)
	}
	if len(dispatcher.calls) != 1 || dispatcher.calls[0].agentID != "c" {
		t.Fatalf("group dispatch calls = %+v, want one dispatch to c", dispatcher.calls)
	}
	groupPrompt := dispatcher.calls[0].prompt
	for _, want := range []string{"[a] A'nın ortak notu", "[b] B'nin ortak notu", "a, b'yi davet etti: B için inceleme görevi", trigger} {
		if !strings.Contains(groupPrompt, want) {
			t.Errorf("group prompt omitted %q: %q", want, groupPrompt)
		}
	}
	if strings.Count(groupPrompt, trigger) != 1 {
		t.Errorf("trigger appears %d times in group prompt, want once: %q", strings.Count(groupPrompt, trigger), groupPrompt)
	}

	if _, err := store.CreateRoom(ctx, "subagent-history", "a", "subagent-history.a", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "subagent-history", "c", room.SessionIDFor("subagent-history", "c"), "subagent task"); err != nil {
		t.Fatal(err)
	}
	for _, post := range []struct{ author, content string }{
		{"a", "alt oda A notu"},
		{"c", "alt oda C notu"},
	} {
		if _, err := store.Post(ctx, "subagent-history", post.author, post.content, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := PostToRoomAndDispatch(ctx, store, dispatcher, nil, "subagent-history", "a", "wd", "@c alt oda tetikleyicisi"); err != nil {
		t.Fatal(err)
	}
	if len(dispatcher.calls) != 2 {
		t.Fatalf("dispatch calls = %+v, want one group and one subagent dispatch", dispatcher.calls)
	}
	subagentPrompt := dispatcher.calls[1].prompt
	wantSubagentPrompt := fmt.Sprintf("[a] @c alt oda tetikleyicisi%s", roomReplyInstruction)
	if subagentPrompt != wantSubagentPrompt {
		t.Errorf("subagent prompt = %q, want unchanged prompt %q", subagentPrompt, wantSubagentPrompt)
	}
}

func TestPostToRoomDeliversChatRootWithoutDispatchAndUsesStoredParticipantSession(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "room-chat", "creator", "chat-root", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	reviewerSession := room.SessionIDFor("room-chat", "reviewer")
	if _, err := store.Invite(ctx, "room-chat", "reviewer", reviewerSession, "incele"); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{}

	toRoot, err := PostToRoomAndDispatch(ctx, store, dispatcher, nil, "room-chat", "reviewer", "wd", "@creator sonucu incele")
	if err != nil {
		t.Fatal(err)
	}
	if len(toRoot.DeliveredToChat) != 1 || toRoot.DeliveredToChat[0] != "creator" || len(toRoot.DispatchFailed) != 0 {
		t.Fatalf("root mention result = %+v, want creator queued for client delivery without an error", toRoot)
	}
	rootPost := NewPostToRoom(store, dispatcher, "reviewer", reviewerSession, "wd")
	rootResult := call(t, rootPost, map[string]string{"message": "@creator sonucu incele"})
	if rootResult.IsError || !strings.Contains(rootResult.Output, "creator ana sohbete iletilecek") {
		t.Fatalf("root mention tool result = %+v, want successful client delivery notice", rootResult)
	}
	dispatcher.mu.Lock()
	if len(dispatcher.calls) != 0 {
		dispatcher.mu.Unlock()
		t.Fatalf("root mention dispatches = %+v, want none", dispatcher.calls)
	}
	dispatcher.mu.Unlock()

	toReviewer, err := PostToRoomAndDispatch(ctx, store, dispatcher, nil, "room-chat", "creator", "wd", "@reviewer devam et")
	if err != nil {
		t.Fatal(err)
	}
	if len(toReviewer.DeliveredToChat) != 0 {
		t.Fatalf("normal participant result = %+v, want no chat delivery", toReviewer)
	}
	dispatcher.mu.Lock()
	defer dispatcher.mu.Unlock()
	if len(dispatcher.calls) != 1 || dispatcher.calls[0].sessionID != reviewerSession {
		t.Fatalf("normal participant dispatch = %+v, want stored session %q", dispatcher.calls, reviewerSession)
	}
}

// --- LeaveRoom ---

func TestLeaveRoomFailsOutsideARoom(t *testing.T) {
	store := newRoomStore(t)
	tool := NewLeaveRoom(store, "pilot", "sess-pilot")

	if res := call(t, tool, map[string]string{"summary": "bitti"}); !res.IsError {
		t.Fatal("leaving from a session with no room should fail")
	}
}

func TestLeaveRoomLastParticipantClosesTheRoom(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	tool := NewLeaveRoom(store, "pilot", "sess-pilot")

	res := call(t, tool, map[string]string{"summary": "tek başımaydım, bitti"})
	if res.IsError || !strings.Contains(res.Output, "tamamen kapandı") {
		t.Fatalf("res = %+v, want it to report the room fully closed", res)
	}
	rm, _ := store.Get(ctx, "r1")
	if rm.Status != room.StatusHardClosed || rm.CloseReason != room.CloseReasonAllLeft {
		t.Fatalf("room = %+v, want hard_closed/all_left", rm)
	}
}

// --- CloseRoom ---

func TestCloseRoomFailsOutsideARoom(t *testing.T) {
	store := newRoomStore(t)
	tool := NewCloseRoom(store, "pilot", "sess-pilot")

	if res := call(t, tool, map[string]string{"summary": "bitti"}); !res.IsError {
		t.Fatal("closing from a session with no room should fail")
	}
}

func TestCloseRoomRejectsNonCreator(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	coderSession := room.SessionIDFor("r1", "coder")
	if _, err := store.Invite(ctx, "r1", "coder", coderSession, "yaz"); err != nil {
		t.Fatal(err)
	}

	tool := NewCloseRoom(store, "coder", coderSession)
	res := call(t, tool, map[string]string{"summary": "ben bitirdim say"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassDenied) {
		t.Fatalf("res = %+v, want denied - coder did not create this room", res)
	}
}

func TestCloseRoomByCreatorRecordsSummary(t *testing.T) {
	store := newRoomStore(t)
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r1", "pilot", "sess-pilot", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	tool := NewCloseRoom(store, "pilot", "sess-pilot")

	res := call(t, tool, map[string]string{"summary": "görev tamamlandı"})
	if res.IsError {
		t.Fatalf("Execute: %+v", res)
	}
	rm, _ := store.Get(ctx, "r1")
	if rm.Status != room.StatusHardClosed || rm.CloseReason != room.CloseReasonManual {
		t.Fatalf("room = %+v, want hard_closed/manual", rm)
	}
	msgs, _ := store.Messages(ctx, "r1", 0, 0)
	if last := msgs[len(msgs)-1]; last.Content != "görev tamamlandı" {
		t.Fatalf("last message = %+v, want the summary recorded", last)
	}
}

// --- helpers ---

func mustRoomID(t *testing.T, store *room.Store, sessionID string) string {
	t.Helper()
	roomID, found, err := store.RoomForSession(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("session %s has no room", sessionID)
	}
	return roomID
}

func TestM10105InviteIsIdempotentAndRejoinsLeftParticipant(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "root", "helper")
	d := &fakeDispatcher{}
	tool := NewInviteAgent(store, d, tbl, "root", "chat-root", "wd", 40, 3, nil)
	input := map[string]string{"agent_id": "helper", "task": "work"}
	for i := 0; i < 2; i++ {
		if r := call(t, tool, input); r.IsError {
			t.Fatal(r.Output)
		}
	}
	if len(d.calls) != 1 {
		t.Fatalf("dispatches=%d, want 1", len(d.calls))
	}
	id, _, _ := store.RoomForSession(context.Background(), "chat-root")
	if _, err := store.Leave(context.Background(), id, "helper", "done"); err != nil {
		t.Fatal(err)
	}
	if r := call(t, tool, input); r.IsError {
		t.Fatal(r.Output)
	}
	ps, _ := store.Participants(context.Background(), id)
	for _, p := range ps {
		if p.AgentID == "helper" && p.LeftAt != nil {
			t.Fatal("reinvite left participant left")
		}
	}
	if len(d.calls) != 2 {
		t.Fatalf("rejoin dispatches=%d, want 2", len(d.calls))
	}
}
func TestM10105ReinviteChatRootNeverDispatchesSyntheticSession(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "root", "helper")
	d := &fakeDispatcher{}
	// A group room: in a sub-agent room a guest may not invite at all (H6.1a),
	// so the re-invite of the chat root is only reachable in a group.
	if _, err := store.CreateRoomWithKind(context.Background(), "r", "root", "chat-root", "wd", 40, 3, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(context.Background(), "r", "helper", "helper-session", "work"); err != nil {
		t.Fatal(err)
	}
	tool := NewInviteAgent(store, d, tbl, "helper", "helper-session", "wd", 40, 3, nil)
	if r := call(t, tool, map[string]string{"agent_id": "root", "task": "work"}); r.IsError {
		t.Fatal(r.Output)
	}
	if len(d.calls) != 0 {
		t.Fatalf("root dispatched: %+v", d.calls)
	}
}

func TestM10105ExplicitDelegationOffBlocksInvite(t *testing.T) {
	var policy agents.Delegation
	// Decode the additive policy field so this regression also compiles before the fix.
	if err := json.Unmarshal([]byte(`{"Configured":true,"Enabled":false}`), &policy); err != nil {
		t.Fatal(err)
	}
	if err := checkDelegationAllowed(policy, "helper"); err == nil {
		t.Fatal("explicit off admitted delegation")
	}
	if err := checkDelegationAllowed(agents.Delegation{}, "helper"); err != nil {
		t.Fatalf("legacy policy rejected: %v", err)
	}
}

func TestM10105ReinviteClearsLeftBeforeDispatch(t *testing.T) {
	store := newRoomStore(t)
	tbl := fixtureAgents(t, "root", "helper")
	d := &fakeDispatcher{}
	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "r", "root", "root-s", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, "r", "helper", "stored-session", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Leave(ctx, "r", "helper", "done"); err != nil {
		t.Fatal(err)
	}
	tool := NewInviteAgent(store, d, tbl, "root", "root-s", "wd", 40, 3, nil)
	if r := call(t, tool, map[string]string{"agent_id": "helper", "task": "work"}); r.IsError {
		t.Fatal(r.Output)
	}
	ps, _ := store.Participants(ctx, "r")
	for _, p := range ps {
		if p.AgentID == "helper" && p.LeftAt != nil {
			t.Fatal("dispatched participant still left")
		}
	}
	if len(d.calls) != 1 || d.calls[0].sessionID != "stored-session" {
		t.Fatalf("dispatch=%+v", d.calls)
	}
}

type fix1InviteDispatcher struct {
	fakeDispatcher
	keys       []string
	dispatched map[string]bool
}

func (d *fix1InviteDispatcher) DispatchOnce(ctx context.Context, key, agentID, sessionID, workDir, prompt string, preApproved []string) (bool, error) {
	if d.dispatched[key] {
		return false, nil
	}
	d.keys = append(d.keys, key)
	if err := d.Dispatch(ctx, agentID, sessionID, workDir, prompt, preApproved); err != nil {
		return false, err
	}
	if d.dispatched == nil {
		d.dispatched = make(map[string]bool)
	}
	d.dispatched[key] = true
	return true, nil
}

func TestM10105Fix1ReopenedRoomStartsNewInviteGeneration(t *testing.T) {
	for _, mode := range []string{"active", "explicit-reopen", "left"} {
		for _, task := range []string{"first task", "second task"} {
			t.Run(mode+"/"+task, func(t *testing.T) {
				store := newRoomStore(t)
				d := &fix1InviteDispatcher{}
				tool := NewInviteAgent(store, d, fixtureAgents(t, "root", "helper"), "root", "root-session", "wd", 0, 0, nil)
				first := map[string]string{"agent_id": "helper", "task": "first task"}
				for i := 0; i < 2; i++ {
					if res := call(t, tool, first); res.IsError {
						t.Fatal(res.Output)
					}
				}
				if len(d.calls) != 1 {
					t.Fatalf("first generation dispatches=%d, want 1", len(d.calls))
				}
				ctx := context.Background()
				id := mustRoomID(t, store, "root-session")
				if mode == "left" {
					if _, err := store.Leave(ctx, id, "helper", "done"); err != nil {
						t.Fatal(err)
					}
				}
				if err := store.CloseRoom(ctx, id, "root", ""); err != nil {
					t.Fatal(err)
				}
				if mode == "explicit-reopen" {
					if reopened, err := store.ReopenRoom(ctx, id, "root"); err != nil || !reopened {
						t.Fatalf("reopen=%v err=%v", reopened, err)
					}
				}
				for i := 0; i < 2; i++ {
					if res := call(t, tool, map[string]string{"agent_id": "helper", "task": task}); res.IsError {
						t.Fatal(res.Output)
					}
				}
				if len(d.calls) != 2 {
					t.Fatalf("two generations dispatches=%d, want 2", len(d.calls))
				}
				if d.keys[0] == d.keys[1] {
					t.Fatal("new generation reused durable invite key")
				}
				if d.calls[0].sessionID != d.calls[1].sessionID || !strings.Contains(d.calls[1].prompt, task) {
					t.Fatalf("new task must use stored session: %+v", d.calls)
				}
				participants, err := store.Participants(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range participants {
					if p.AgentID == "helper" && p.LeftAt != nil {
						t.Fatal("reinvited participant is still left")
					}
				}
			})
		}
	}
}

func TestM10105Fix2InviteRetriesMissingDispatch(t *testing.T) {
	store := newRoomStore(t)
	d := &fix1InviteDispatcher{}
	d.err = fmt.Errorf("queue unavailable")
	tool := NewInviteAgent(store, d, fixtureAgents(t, "root", "helper"), "root", "root-session", "wd", 0, 0, nil)
	input := map[string]string{"agent_id": "helper", "task": "work"}
	if res := call(t, tool, input); !res.IsError {
		t.Fatal("first dispatch must fail")
	}
	id := mustRoomID(t, store, "root-session")
	ps, err := store.Participants(context.Background(), id)
	if err != nil || len(ps) != 2 {
		t.Fatalf("membership must survive failed dispatch: participants=%+v err=%v", ps, err)
	}
	d.err = nil
	if res := call(t, tool, input); res.IsError {
		t.Fatal(res.Output)
	}
	if len(d.calls) != 2 || len(d.keys) != 2 || d.keys[0] != d.keys[1] {
		t.Fatalf("retry must dispatch the same generation: attempts=%d keys=%v", len(d.calls), d.keys)
	}
	if res := call(t, tool, input); res.IsError {
		t.Fatal(res.Output)
	}
	if len(d.calls) != 2 {
		t.Fatalf("successful generation dispatched again: attempts=%d", len(d.calls))
	}
}

// An InviteAgent that has no dispatcher cannot start the invitee's turn. It
// used to commit the membership and answer ok anyway; now it refuses before
// anything is written (H6.1e).
func TestInviteAgentWithoutADispatcherFailsAndWritesNothing(t *testing.T) {
	store := newRoomStore(t)
	invite := NewInviteAgent(store, nil, fixtureAgents(t, "boss", "worker"), "boss", "boss-session", "wd", 0, 0, nil)
	in, _ := json.Marshal(map[string]any{"agent_id": "worker", "task": "do it"})
	res := invite.Execute(context.Background(), in)
	if !res.IsError || !strings.Contains(res.Output, "dağıtıcı") {
		t.Fatalf("result = %+v, want an explicit error", res)
	}
	if _, found, err := store.RoomForSession(context.Background(), "boss-session"); err != nil || found {
		t.Fatalf("a room was opened anyway (found=%v err=%v)", found, err)
	}
}
