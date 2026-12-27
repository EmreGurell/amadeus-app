package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/history"
)

// fakeRecaller stands in for a Katman 2 backend (gbrain, mem0) that is not
// installed - the tool must work against any Recaller, not just the local store.
type fakeRecaller struct {
	gotScope string
	gotQuery string
	gotLimit int
	hits     []RecallHit
	err      error
}

func (f *fakeRecaller) Recall(_ context.Context, scope, query string, limit int) ([]RecallHit, error) {
	f.gotScope, f.gotQuery, f.gotLimit = scope, query, limit
	return f.hits, f.err
}

func TestRecallReturnsRealMessageText(t *testing.T) {
	f := &fakeRecaller{hits: []RecallHit{{
		SessionID: "s1", Seq: 4, Role: "user", AgentID: "hera",
		Content:   "onay kapısı kara listeyi always ile atlayamamalı",
		CreatedAt: time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC),
	}}}

	res := run(t, NewRecall(f), map[string]any{"query": "kara liste"})

	if res.IsError {
		t.Fatalf("recall failed: %s", res.Output)
	}
	// Verbatim text is the point of this layer - a summary would cost tokens
	// and could drift from what was actually said.
	if !strings.Contains(res.Output, "onay kapısı kara listeyi always ile atlayamamalı") {
		t.Fatalf("Output = %q, want the message verbatim", res.Output)
	}
	// A hit with no way back to its conversation is half an answer.
	if !strings.Contains(res.Output, "s1#4") {
		t.Fatalf("Output = %q, want the session and seq", res.Output)
	}
	if !strings.Contains(res.Output, "2026-08-30") || !strings.Contains(res.Output, "hera") {
		t.Fatalf("Output = %q, want date and agent", res.Output)
	}
}

// TestRecallNoResultsIsNotAnError: "we never discussed this" is a real answer,
// and treating it as a failure would push the model to retry pointlessly.
func TestRecallNoResultsIsNotAnError(t *testing.T) {
	res := run(t, NewRecall(&fakeRecaller{}), map[string]any{"query": "hiç konuşulmadı"})

	if res.IsError {
		t.Fatalf("empty result reported as error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "bulunamadı") {
		t.Fatalf("Output = %q, want a clear no-results message", res.Output)
	}
}

func TestRecallPassesQueryAndLimitThrough(t *testing.T) {
	f := &fakeRecaller{}

	run(t, NewRecall(f), map[string]any{"query": "harness", "limit": 5})

	// No scope is self (H4.1d): today's behavior.
	if f.gotScope != RecallScopeSelf || f.gotQuery != "harness" || f.gotLimit != 5 {
		t.Fatalf("recaller got (%q, %q, %d), want (self, harness, 5)", f.gotScope, f.gotQuery, f.gotLimit)
	}
}

func TestRecallDefaultLimit(t *testing.T) {
	f := &fakeRecaller{}

	run(t, NewRecall(f), map[string]any{"query": "x"})

	if f.gotLimit != recallDefaultLimit {
		t.Fatalf("limit = %d, want the default %d", f.gotLimit, recallDefaultLimit)
	}
}

func TestRecallValidatesInput(t *testing.T) {
	tool := NewRecall(&fakeRecaller{})

	for _, args := range []map[string]any{
		{"query": "   "},
		{"query": "x", "limit": 500},
		{"query": "x", "search": "y"},
	} {
		res := run(t, tool, args)
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Fatalf("args %v -> %q, want invalid_input", args, res.Output)
		}
	}
}

func TestRecallBackendErrorIsRecoverable(t *testing.T) {
	f := &fakeRecaller{err: errors.New("bağlantı yok")}

	res := run(t, NewRecall(f), map[string]any{"query": "x"})

	// A dead memory backend must not kill the turn - the model can carry on
	// without recall.
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Fatalf("Output = %q, want a recoverable error Result", res.Output)
	}
	if !strings.Contains(res.Output, "bağlantı yok") {
		t.Fatalf("Output = %q, want the backend's message", res.Output)
	}
}

// TestRecallOverRealStore wires the tool to the actual FTS5 store, so the
// adapter is covered end to end and not just against a fake.
func TestRecallOverRealStore(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	for _, m := range []history.Message{
		{SessionID: "s1", Role: history.RoleUser, Content: "worktree kalıcı mı yoksa siliniyor mu", AgentID: "hera"},
		{SessionID: "s1", Role: history.RoleAssistant, Content: "Amadeus#8'den beri kalıcı, silinmiyor"},
		{SessionID: "s2", Role: history.RoleUser, Content: "tamamen alakasız bir konu"},
	} {
		if _, err := store.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	res := run(t, NewRecall(RecallerFor(NewHistoryRecaller(store), RecallSession{AgentID: "hera"})), map[string]any{"query": "worktree"})

	if res.IsError {
		t.Fatalf("recall over the real store failed: %s", res.Output)
	}
	if !strings.Contains(res.Output, "worktree kalıcı mı") {
		t.Fatalf("Output = %q, want the matching message", res.Output)
	}
	if strings.Contains(res.Output, "alakasız") {
		t.Fatalf("Output = %q, returned a non-matching message", res.Output)
	}
}

// TestRecallFindsTurkishSuffixedFormsThroughTheTool: the prefix fallback lives
// in the store, but this is the path a model actually takes - a search for
// "worktree" has to find "worktree'ler".
func TestRecallFindsTurkishSuffixedForms(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.Append(context.Background(), history.Message{
		SessionID: "s1", Role: history.RoleAssistant, Content: "worktreeler kalıcı tutuluyor",
	}); err != nil {
		t.Fatal(err)
	}

	res := run(t, NewRecall(RecallerFor(NewHistoryRecaller(store), RecallSession{})), map[string]any{"query": "worktree"})

	if res.IsError || strings.Contains(res.Output, "bulunamadı") {
		t.Fatalf("Output = %q, want the suffixed form found", res.Output)
	}
}

// T12/P1: a chat opened without an agent recalls as "brand:claude" or
// "brand:codex". The local store keeps agent-less history under the empty
// identity (Loop.record stamps req.AgentID, which is "" for such a session;
// a brand never runs natively), so the brand caller must land there - and
// still not on another agent's sessions.
func TestRecallerForMapsBrandChatsToTheNoAgentHistory(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, m := range []history.Message{
		{SessionID: "plain-1", Role: history.RoleUser, Content: "markasız sohbet notu"},
		{SessionID: "hera-1", Role: history.RoleUser, Content: "hera sohbet notu", AgentID: "hera"},
	} {
		if _, err := store.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ agent, want string }{
		{"brand:claude", "plain-1"},
		{"brand:codex", "plain-1"},
		{"", "plain-1"},
		{"hera", "hera-1"},
	} {
		hits, err := RecallerFor(NewHistoryRecaller(store), RecallSession{AgentID: tc.agent}).Recall(ctx, RecallScopeSelf, "sohbet", 10)
		if err != nil {
			t.Fatalf("Recall as %q: %v", tc.agent, err)
		}
		if len(hits) != 1 || hits[0].SessionID != tc.want {
			t.Errorf("Recall as %q = %+v, want only %s", tc.agent, hits, tc.want)
		}
	}
}

func TestRecallOwner(t *testing.T) {
	for in, want := range map[string]string{"brand:claude": "", "brand:codex": "", "": "", "hera": "hera"} {
		if got := RecallOwner(in); got != want {
			t.Errorf("RecallOwner(%q) = %q, want %q", in, got, want)
		}
	}
}
