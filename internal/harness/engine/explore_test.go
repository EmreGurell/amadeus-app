package engine

import (
	"context"
	"errors"
	"slices"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// H6.3a: which session gets Explore, and what a search worker holds.

type noExploreDispatch struct{}

func (noExploreDispatch) DispatchExplore(context.Context, tools.ExploreDispatch) error { return nil }

func exploreOn(f *sharedTasksFixture) {
	f.d.Explore = &ExploreDeps{Gate: tools.NewExploreGate(), Dispatcher: noExploreDispatch{}}
}

func namesOf(r *tools.Registry) []string { return r.Names() }

// seatWorker puts an explore worker into the chat's sub-agent room, the way the
// tool does, and returns its request.
func (f *sharedTasksFixture) seatWorker(t *testing.T, id string) Request {
	t.Helper()
	session := room.SessionIDFor(f.chatRoom, id)
	if _, err := f.store.Invite(context.Background(), f.chatRoom, id, session, "search"); err != nil {
		t.Fatal(err)
	}
	return Request{SessionID: session, AgentID: id, WorkDir: f.wd, AccountID: "ollama-1", Model: "qwen3:8b", MaxTurns: 10,
		ExploreWorker: true, MainChat: true, Questioner: testQuestioner, PlanSwitch: true, ProjectName: "secret-project"}
}

func TestExploreOffAddsNoTool(t *testing.T) {
	f := newSharedTasksFixture(t)
	for _, k := range sharedTasksKinds() {
		if slices.Contains(namesOf(f.registryOf(t, k)), tools.ToolExplore) {
			t.Fatalf("%s: Explore with the flag off", k.name)
		}
	}
}

func TestExploreOnlyInTheMainChat(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	for _, k := range sharedTasksKinds() {
		want := k.name == "native-main" || k.name == "native-main-task-tools" || k.name == "bridge-main"
		got := slices.Contains(namesOf(f.registryOf(t, k)), tools.ToolExplore)
		if got != want {
			t.Fatalf("%s: Explore present=%v, want %v", k.name, got, want)
		}
	}
}

func TestExploreSurvivesPlanMode(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	k := kindNamed(t, "bridge-main")
	req := k.req(f)
	req.PlanMode = true
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Registry.Names(), tools.ToolExplore) {
		t.Fatal("Explore missing in plan mode")
	}
}

func TestExploreWorkerHoldsExactlyTheWorkerTools(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	req := f.seatWorker(t, "explore-aaaa111111")
	want := tools.ExploreWorkerToolNames(f.d.KnowledgeGraph != nil)
	built, err := f.d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Clone(built.Registry.Names())
	slices.Sort(got)
	w := slices.Clone(want)
	slices.Sort(w)
	if !slices.Equal(got, w) {
		t.Fatalf("native worker tools %v, want %v", got, w)
	}
	b, err := f.d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	got = slices.Clone(b.Registry.Names())
	slices.Sort(got)
	if !slices.Equal(got, w) {
		t.Fatalf("bridge worker tools %v, want %v", got, w)
	}
}

func TestExploreWorkerNeedsAnExploreOnGatewayAndTheMark(t *testing.T) {
	f := newSharedTasksFixture(t)
	req := f.seatWorker(t, "explore-bbbb222222")
	if f.d.exploreWorker(req) {
		t.Fatal("worker accepted with the flag off")
	}
	exploreOn(f)
	if !f.d.exploreWorker(req) {
		t.Fatal("marked worker refused")
	}
	// A made up id without the gateway's mark is no worker, seated or not.
	fake := req
	fake.ExploreWorker = false
	if f.d.exploreWorker(fake) {
		t.Fatal("unmarked id accepted")
	}
	// The mark on an id that is not worker shaped is refused.
	odd := req
	odd.AgentID = "coder"
	if f.d.exploreWorker(odd) {
		t.Fatal("mark on a real agent id accepted")
	}
}

func TestExploreWorkerResolvesWithoutAnAgentRecord(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	req := f.seatWorker(t, "explore-eeee555555")
	agent, account, mode, err := f.d.Resolve(req)
	if err != nil {
		t.Fatal(err)
	}
	if account.ID != "ollama-1" || mode == "" || agent.ID != req.AgentID {
		t.Fatalf("resolve = %+v %+v %s", agent, account, mode)
	}
	if _, real := f.d.Agents.Resolve(req.AgentID); real {
		t.Fatal("worker written to the agent table")
	}
	req.AccountID = ""
	if _, _, _, err := f.d.Resolve(req); err == nil {
		t.Fatal("worker resolved without a chosen account")
	}
}

// The candidate list and the resolver share one eligibility test: every account
// the list offers resolves, and the ones it leaves out are refused with the
// account error the gateway reads as the account's failure.
func TestExploreEveryCandidateResolves(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	table := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "c1", Brand: "claude", Command: "claude", Active: true},
		{ID: "k1", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "anthropic-key.txt", Active: true},
		{ID: "r1", Brand: "openai", Auth: accounts.AuthAPIKey, SecretRef: "openai-key.txt", Active: true, Model: "gpt-x"},
		{ID: "x1", Brand: "codex", Command: "codex", Active: true},
		{ID: "o1", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "qwen3:8b"},
		{ID: "o-off", Brand: "ollama", Command: "ollama", Active: false, Local: true, Model: "m"},
	} {
		if err := table.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	f.d.Accounts = table
	req := f.seatWorker(t, "explore-ffff666666")
	listed := map[string]bool{}
	for _, depth := range []string{tools.ExploreQuick, tools.ExploreMedium, tools.ExploreThorough} {
		for _, c := range tools.ExploreCandidates(depth, table, nil) {
			listed[c.AccountID] = true
			r := req
			r.AccountID, r.Model = c.AccountID, c.Model
			if _, _, _, err := f.d.Resolve(r); err != nil {
				t.Errorf("%s: aday %s/%s çözümlenmedi: %v", depth, c.AccountID, c.Model, err)
			}
		}
	}
	if !listed["c1"] || !listed["o1"] || len(listed) != 2 {
		t.Fatalf("beklenen yalnız c1 ve o1 aday: %v", listed)
	}
	for _, id := range []string{"k1", "r1", "x1", "o-off", "yok"} {
		r := req
		r.AccountID = id
		if _, _, _, err := f.d.Resolve(r); !errors.Is(err, ErrExploreAccount) {
			t.Errorf("%s çözümlendi ya da yanlış hata: %v", id, err)
		}
	}
}

// A real agent called explore-<something> is never taken for a search worker,
// even when it sits in a chat's sub-agent room.
func TestExploreRealAgentWithTheSamePrefixIsNotAWorker(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	if err := f.d.Agents.Add(nativeAgent("explore-foo", "ollama")); err != nil {
		t.Fatal(err)
	}
	req := f.seatWorker(t, "explore-foo")
	req.ExploreWorker = false // a real agent's turn carries no worker mark
	if f.d.exploreWorker(req) {
		t.Fatal("kayıtlı gerçek ajan arama işçisi sayıldı")
	}
}
