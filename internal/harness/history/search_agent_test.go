package history

import (
	"context"
	"sort"
	"strings"
	"testing"
)

func sessionsOf(hits []Hit) string {
	var ids []string
	seen := map[string]bool{}
	for _, h := range hits {
		if !seen[h.SessionID] {
			seen[h.SessionID] = true
			ids = append(ids, h.SessionID)
		}
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// T12: recall searches only the sessions the caller owns. Ownership is the
// session's first message; later messages from someone else in that thread
// (a room peer relayed into it) stay visible to the owner and only to it.
func TestSearchAgentReturnsOnlyTheCallersSessions(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, m := range []Message{
		{SessionID: "hera-1", Role: RoleUser, Content: "parola rotasyonu planı", AgentID: "hera"},
		{SessionID: "hera-1", Role: RoleAssistant, Content: "zeus: parola rotasyonu bende", AgentID: "zeus"},
		{SessionID: "zeus-1", Role: RoleUser, Content: "zeusun parola sırrı", AgentID: "zeus"},
		{SessionID: "zeus-1", Role: RoleAssistant, Content: "hera bu parola kaydını görmemeli", AgentID: "hera"},
		{SessionID: "cli-1", Role: RoleUser, Content: "sahipsiz parola notu"},
	} {
		if _, err := s.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct{ agent, want string }{
		{"hera", "hera-1"},
		{"zeus", "zeus-1"},
		{"", "cli-1"},
		{"athena", ""},
	} {
		hits, err := s.SearchAgent(ctx, tc.agent, "parola", 50)
		if err != nil {
			t.Fatalf("SearchAgent(%q): %v", tc.agent, err)
		}
		if got := sessionsOf(hits); got != tc.want {
			t.Errorf("SearchAgent(%q) sessions = %q, want %q", tc.agent, got, tc.want)
		}
	}

	// The owner still sees the peer's message inside its own thread.
	hits, err := s.SearchAgent(ctx, "hera", "bende", 50)
	if err != nil || len(hits) != 1 || hits[0].AgentID != "zeus" {
		t.Fatalf("own-thread peer message: hits=%+v err=%v", hits, err)
	}

	// The quoted-prefix fallback keeps the same scope.
	hits, err = s.SearchAgent(ctx, "hera", "sırr", 50)
	if err != nil || len(hits) != 0 {
		t.Fatalf("fallback leaked another agent's session: %+v err=%v", hits, err)
	}

	// The unscoped Search is unchanged.
	all, err := s.Search(ctx, "parola", 50)
	if err != nil || sessionsOf(all) != "cli-1,hera-1,zeus-1" {
		t.Fatalf("Search = %q err=%v", sessionsOf(all), err)
	}
}
