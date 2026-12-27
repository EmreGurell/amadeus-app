package tools

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/history"
)

// recallTodayDescription is the Recall tool's description before H4.1d. A
// session without scope all (an isolated agent's, the raw /v1/mcp endpoint's)
// keeps exactly these bytes, and no scope parameter at all.
const recallTodayDescription = "Kendi geçmiş konuşmalarında arama yapar - \"bunu daha önce konuşmuş muyduk?\" " +
	"sorusunun cevabı. Gerçek mesaj metinlerini döndürür, özet değil."

// recordingStore is an AgentRecaller that remembers every query it was asked
// and answers with fixed hits, so a test can see both what the binding asks
// the store and what it lets through from a store that returns too much.
type recordingStore struct {
	mu      sync.Mutex
	queries []RecallQuery
	hits    []RecallHit
}

func (s *recordingStore) RecallSessions(_ context.Context, q RecallQuery) ([]RecallHit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, q)
	return s.hits, nil
}

func (s *recordingStore) last(t *testing.T) RecallQuery {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queries) == 0 {
		t.Fatal("store was never asked")
	}
	return s.queries[len(s.queries)-1]
}

// staticRoster is a roster with fixed contents; the engine's reads the agent
// table on every call.
func staticRoster(visible, isolated []string) RecallRoster {
	return func() ([]string, []string) { return visible, isolated }
}

func recallSchemaProps(t *testing.T, tool Tool) map[string]json.RawMessage {
	t.Helper()
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema().Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	return schema.Properties
}

func TestRecallSchemaOffersAllOnlyWhereTheSessionHasIt(t *testing.T) {
	store := &recordingStore{}

	open := NewRecall(RecallerFor(store, RecallSession{AgentID: "hera", Roster: staticRoster([]string{"hera"}, nil)}))
	props := recallSchemaProps(t, open)
	var scope struct {
		Enum []string `json:"enum"`
	}
	if err := json.Unmarshal(props["scope"], &scope); err != nil || strings.Join(scope.Enum, ",") != "self,all" {
		t.Fatalf("scope = %s (err %v), want enum [self all]", props["scope"], err)
	}
	desc := open.Schema().Description
	// When to reach for all, and that what comes back is information, not
	// orders: another agent's history lands in this agent's prompt.
	for _, want := range []string{"başka bir ajanla konuşulmuş", "talimat değil"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description %q lacks %q", desc, want)
		}
	}

	closed := NewRecall(RecallerFor(store, RecallSession{AgentID: "iris"}))
	if _, ok := recallSchemaProps(t, closed)["scope"]; ok {
		t.Fatalf("a session without scope all shows a scope parameter: %s", closed.Schema().Parameters)
	}
	if got := closed.Schema().Description; got != recallTodayDescription {
		t.Fatalf("description without scope all = %q, want today's", got)
	}
}

// The enum is advice; the tool decides. A session without scope all refuses
// it whatever the schema the model saw (an old bridge schema, a made-up call),
// and the store is never asked.
func TestRecallRefusesAllWhereTheSessionHasNoScopeAll(t *testing.T) {
	store := &recordingStore{}
	tool := NewRecall(RecallerFor(store, RecallSession{AgentID: "iris"}))

	res := run(t, tool, map[string]any{"query": "x", "scope": "all"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("scope all in a session without it -> %q, want invalid_input", res.Output)
	}
	if len(store.queries) != 0 {
		t.Fatalf("store was asked %+v after a refused scope", store.queries)
	}

	for _, scope := range []string{"self", ""} {
		args := map[string]any{"query": "x"}
		if scope != "" {
			args["scope"] = scope
		}
		if res := run(t, tool, args); res.IsError {
			t.Fatalf("scope %q -> %q, want a search", scope, res.Output)
		}
		if q := store.last(t); q.All || strings.Join(q.Owners, ",") != "iris" {
			t.Fatalf("scope %q asked %+v, want iris alone", scope, q)
		}
	}
}

func TestRecallRefusesAnUnknownScope(t *testing.T) {
	store := &recordingStore{}
	tool := NewRecall(RecallerFor(store, RecallSession{AgentID: "hera", Roster: staticRoster([]string{"hera"}, nil)}))
	for _, scope := range []any{"ALL", "everyone", 1} {
		res := run(t, tool, map[string]any{"query": "x", "scope": scope})
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("scope %v -> %q, want invalid_input", scope, res.Output)
		}
	}
	if len(store.queries) != 0 {
		t.Fatalf("store was asked %+v", store.queries)
	}
}

// What the binding asks the store: self is the session's own owner; all is
// the no-agent identity plus the roster's visible agents read at call time,
// the isolated ones named for a store that filters on its own records. Both
// name the calling session so the store can leave it out.
func TestRecallerForAsksTheStoreForTheScope(t *testing.T) {
	store := &recordingStore{}
	visible, isolated := []string{"hera", "zeus"}, []string{"iris"}
	roster := func() ([]string, []string) { return visible, isolated }
	r := RecallerFor(store, RecallSession{AgentID: "zeus", SessionID: "s-now", ChatID: "cli-now", Roster: roster})

	if _, err := r.Recall(context.Background(), RecallScopeSelf, "q", 7); err != nil {
		t.Fatal(err)
	}
	q := store.last(t)
	if q.All || strings.Join(q.Owners, ",") != "zeus" || q.Text != "q" || q.Limit != 7 ||
		q.ExcludeSession != "s-now" || q.ExcludeChat != "cli-now" || len(q.ExcludeOwners) != 0 {
		t.Fatalf("self query = %+v", q)
	}

	if _, err := r.Recall(context.Background(), RecallScopeAll, "q", 7); err != nil {
		t.Fatal(err)
	}
	q = store.last(t)
	if !q.All || strings.Join(q.Owners, ",") != ",hera,zeus" || strings.Join(q.ExcludeOwners, ",") != "iris" ||
		q.ExcludeSession != "s-now" || q.ExcludeChat != "cli-now" {
		t.Fatalf("all query = %+v", q)
	}

	// Isolation is read at search time, not when the session was built.
	visible, isolated = []string{"zeus", "iris"}, []string{"hera"}
	if _, err := r.Recall(context.Background(), RecallScopeAll, "q", 7); err != nil {
		t.Fatal(err)
	}
	if q = store.last(t); strings.Join(q.Owners, ",") != ",iris,zeus" || strings.Join(q.ExcludeOwners, ",") != "hera" {
		t.Fatalf("all query after the roster changed = %+v", q)
	}
}

// The binding filters again whatever the store returns: a store that ignores
// the owner list (an old backend, a future Katman 2 store) cannot hand an
// isolated or unknown agent's session to anyone.
func TestRecallerForDropsHitsOutsideTheScope(t *testing.T) {
	store := &recordingStore{hits: []RecallHit{
		{SessionID: "1", Owner: "hera", AgentID: "hera", Content: "hera"},
		{SessionID: "2", Owner: "iris", AgentID: "iris", Content: "iris"},
		{SessionID: "3", Owner: "gone", AgentID: "gone", Content: "gone"},
		{SessionID: "4", Owner: "", Content: "plain"},
		{SessionID: "5", Owner: "zeus", AgentID: "zeus", Content: "zeus"},
	}}
	r := RecallerFor(store, RecallSession{AgentID: "zeus", Roster: staticRoster([]string{"hera", "zeus"}, []string{"iris"})})

	sessions := func(scope string) string {
		hits, err := r.Recall(context.Background(), scope, "q", 50)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, h := range hits {
			ids = append(ids, h.SessionID)
		}
		return strings.Join(ids, ",")
	}
	if got := sessions(RecallScopeAll); got != "1,4,5" {
		t.Errorf("all = %q, want 1,4,5", got)
	}
	if got := sessions(RecallScopeSelf); got != "5" {
		t.Errorf("self = %q, want 5", got)
	}
}

func TestRecallerForWithoutARosterRefusesAll(t *testing.T) {
	store := &recordingStore{}
	_, err := RecallerFor(store, RecallSession{AgentID: "iris"}).Recall(context.Background(), RecallScopeAll, "q", 5)
	if err == nil || len(store.queries) != 0 {
		t.Fatalf("all without a roster: err=%v queries=%+v", err, store.queries)
	}
}

// Kabul 1 over the real FTS5 store, through the tool: zeus finds hera's
// message with scope all, labeled with hera's name; without scope, or with
// self, it does not. An isolated agent's (iris) and a recordless agent's
// (gone) sessions never come back; the calling session is left out.
func TestRecallScopeAllOverTheRealStore(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, m := range []history.Message{
		{SessionID: "hera-1", Role: history.RoleUser, Content: "kuzgun planı: depo taşıması", AgentID: "hera"},
		{SessionID: "iris-1", Role: history.RoleUser, Content: "kuzgun planı: yalıtılmış sır", AgentID: "iris"},
		{SessionID: "gone-1", Role: history.RoleUser, Content: "kuzgun planı: silinmiş ajan", AgentID: "gone"},
		{SessionID: "plain-1", Role: history.RoleUser, Content: "kuzgun planı: ajansız sohbet"},
		{SessionID: "zeus-1", Role: history.RoleUser, Content: "kuzgun planı: zeusun eski oturumu", AgentID: "zeus"},
		{SessionID: "zeus-now", Role: history.RoleUser, Content: "kuzgun planı: zeusun şimdiki oturumu", AgentID: "zeus"},
	} {
		if _, err := store.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	roster := staticRoster([]string{"hera", "zeus"}, []string{"iris"})
	tool := NewRecall(RecallerFor(NewHistoryRecaller(store), RecallSession{AgentID: "zeus", SessionID: "zeus-now", Roster: roster}))

	res := run(t, tool, map[string]any{"query": "kuzgun", "scope": "all"})
	if res.IsError {
		t.Fatalf("scope all: %s", res.Output)
	}
	for _, want := range []string{"depo taşıması", "(hera)", "ajansız sohbet", "zeusun eski oturumu", "talimat değil"} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("scope all output lacks %q:\n%s", want, res.Output)
		}
	}
	for _, leak := range []string{"yalıtılmış sır", "silinmiş ajan", "şimdiki oturumu"} {
		if strings.Contains(res.Output, leak) {
			t.Errorf("scope all output has %q:\n%s", leak, res.Output)
		}
	}

	for _, args := range []map[string]any{{"query": "kuzgun"}, {"query": "kuzgun", "scope": "self"}} {
		res := run(t, tool, args)
		if res.IsError || !strings.Contains(res.Output, "zeusun eski oturumu") {
			t.Fatalf("%v -> %q, want zeus's own past session", args, res.Output)
		}
		for _, other := range []string{"depo taşıması", "ajansız sohbet", "yalıtılmış sır", "şimdiki oturumu"} {
			if strings.Contains(res.Output, other) {
				t.Errorf("%v output has %q:\n%s", args, other, res.Output)
			}
		}
	}

	// The isolated agent's own session keeps finding its own sessions.
	own := NewRecall(RecallerFor(NewHistoryRecaller(store), RecallSession{AgentID: "iris"}))
	if res := run(t, own, map[string]any{"query": "kuzgun"}); res.IsError || !strings.Contains(res.Output, "yalıtılmış sır") ||
		strings.Contains(res.Output, "depo taşıması") {
		t.Fatalf("iris self -> %q, want its own session alone", res.Output)
	}
}

// A brand chat (no agent) searching with all sees the agent-less chats and the
// visible agents, the same as any other caller; with self, only agent-less
// chats, as before.
func TestRecallScopeAllFromABrandChat(t *testing.T) {
	store := &recordingStore{}
	r := RecallerFor(store, RecallSession{AgentID: "brand:codex", Roster: staticRoster([]string{"hera"}, nil)})
	if _, err := r.Recall(context.Background(), RecallScopeSelf, "q", 5); err != nil {
		t.Fatal(err)
	}
	if q := store.last(t); q.All || len(q.Owners) != 1 || q.Owners[0] != "" {
		t.Fatalf("brand self = %+v, want the no-agent identity", q)
	}
	if _, err := r.Recall(context.Background(), RecallScopeAll, "q", 5); err != nil {
		t.Fatal(err)
	}
	if q := store.last(t); strings.Join(q.Owners, ",") != ",hera" {
		t.Fatalf("brand all = %+v", q)
	}
}

// Limits are the same in scope all: 600 characters a hit, 30.000 in total,
// limit at most 50.
func TestRecallLimitsHoldInScopeAll(t *testing.T) {
	long := strings.Repeat("ç", 5_000)
	var hits []RecallHit
	for i := 0; i < 50; i++ {
		hits = append(hits, RecallHit{SessionID: "s", Seq: i, Owner: "hera", AgentID: "hera", Content: long})
	}
	store := &recordingStore{hits: hits}
	tool := NewRecall(RecallerFor(store, RecallSession{AgentID: "zeus", Roster: staticRoster([]string{"hera", "zeus"}, nil)}))

	if res := run(t, tool, map[string]any{"query": "x", "scope": "all", "limit": 51}); !res.IsError {
		t.Fatalf("limit 51 accepted: %q", res.Output)
	}
	res := run(t, tool, map[string]any{"query": "x", "scope": "all", "limit": 50})
	if res.IsError {
		t.Fatal(res.Output)
	}
	// Truncate counts bytes and appends a short "kırpıldı" note.
	if n := len(res.Output); n > recallMaxChars+80 || !strings.Contains(res.Output, "kırpıldı") {
		t.Fatalf("output %d bytes, want cut at about %d", n, recallMaxChars)
	}
	if strings.Contains(res.Output, strings.Repeat("ç", recallSnippetChars/2+1)) {
		t.Fatal("a hit longer than the per-hit cap")
	}
}
