package history

import (
	"context"
	"testing"
)

// H4.1d: recall's scope all searches several owners at once. The owner list
// is an allow list: a session whose owner is not on it never comes back, and
// an empty list matches nothing (never "everyone").
func TestSearchOwnersReturnsOnlyTheListedOwnersSessions(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, m := range []Message{
		{SessionID: "hera-1", Role: RoleUser, Content: "parola rotasyonu planı", AgentID: "hera"},
		{SessionID: "hera-1", Role: RoleAssistant, Content: "iris: parola bende", AgentID: "iris"},
		{SessionID: "iris-1", Role: RoleUser, Content: "irisin parola sırrı", AgentID: "iris"},
		{SessionID: "gone-1", Role: RoleUser, Content: "silinmiş ajanın parola notu", AgentID: "gone"},
		{SessionID: "cli-1", Role: RoleUser, Content: "sahipsiz parola notu"},
	} {
		if _, err := s.Append(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		owners []string
		want   string
	}{
		{[]string{"", "hera"}, "cli-1,hera-1"},
		{[]string{"hera"}, "hera-1"},
		{[]string{"iris", "gone"}, "gone-1,iris-1"},
		{[]string{""}, "cli-1"},
		{nil, ""},
		{[]string{}, ""},
	} {
		hits, err := s.SearchOwners(ctx, tc.owners, "", "parola", 50)
		if err != nil {
			t.Fatalf("SearchOwners(%q): %v", tc.owners, err)
		}
		if got := sessionsOf(hits); got != tc.want {
			t.Errorf("SearchOwners(%q) sessions = %q, want %q", tc.owners, got, tc.want)
		}
	}

	// The quoted-prefix fallback keeps the same owner list.
	hits, err := s.SearchOwners(ctx, []string{"", "hera"}, "", "sırr", 50)
	if err != nil || len(hits) != 0 {
		t.Fatalf("fallback leaked an unlisted owner's session: %+v err=%v", hits, err)
	}

	// Every hit names its session's owner, which is not always the message's
	// own agent: iris's reply inside hera's thread is hera's session.
	hits, err = s.SearchOwners(ctx, []string{"hera"}, "", "bende", 50)
	if err != nil || len(hits) != 1 || hits[0].AgentID != "iris" || hits[0].Owner != "hera" {
		t.Fatalf("owner of a peer message in hera's thread: hits=%+v err=%v", hits, err)
	}
}

// The calling session's own messages are not "the past": the search leaves
// that one session out, before the limit, and only that one.
func TestSearchOwnersLeavesOutTheCallingSession(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := s.Append(ctx, Message{SessionID: "now", Role: RoleUser, Content: "kuyruk konusu", AgentID: "hera"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Append(ctx, Message{SessionID: "before", Role: RoleUser, Content: "kuyruk konusu", AgentID: "hera"}); err != nil {
		t.Fatal(err)
	}

	hits, err := s.SearchOwners(ctx, []string{"hera"}, "now", "kuyruk", 1)
	if err != nil || sessionsOf(hits) != "before" {
		t.Fatalf("SearchOwners excluding now = %q err=%v, want only before", sessionsOf(hits), err)
	}
	hits, err = s.SearchOwners(ctx, []string{"hera"}, "", "kuyruk", 50)
	if err != nil || sessionsOf(hits) != "before,now" {
		t.Fatalf("SearchOwners without exclusion = %q err=%v", sessionsOf(hits), err)
	}
}
