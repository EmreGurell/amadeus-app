package history

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func seed(t *testing.T, s *Store, sessionID string, msgs ...Message) {
	t.Helper()
	for _, m := range msgs {
		m.SessionID = sessionID
		if _, err := s.Append(context.Background(), m); err != nil {
			t.Fatalf("Append(%+v): %v", m, err)
		}
	}
}

func TestAppendAssignsSequentialSeq(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	for want := 1; want <= 3; want++ {
		got, err := s.Append(ctx, Message{SessionID: "s1", Role: RoleUser, Content: "mesaj"})
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
		if got != want {
			t.Fatalf("Append returned seq %d, want %d", got, want)
		}
	}

	// Sequences are per-session, not global.
	got, err := s.Append(ctx, Message{SessionID: "s2", Role: RoleUser, Content: "başka oturum"})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if got != 1 {
		t.Fatalf("first message of a new session got seq %d, want 1", got)
	}
}

func TestAppendValidates(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	if _, err := s.Append(ctx, Message{Role: RoleUser, Content: "x"}); err == nil {
		t.Fatal("Append without session_id = nil error")
	}
	// A typo'd role would silently change how a resumed conversation is
	// replayed to a provider, so the set is closed.
	if _, err := s.Append(ctx, Message{SessionID: "s", Role: "system", Content: "x"}); err == nil {
		t.Fatal("Append with an unknown role = nil error")
	}
}

func TestSearchFindsRealMessageText(t *testing.T) {
	s := newStore(t)
	seed(t, s, "s1",
		Message{Role: RoleUser, Content: "router failover nasıl çalışıyor"},
		Message{Role: RoleAssistant, Content: "aynı marka önce denenir, sonra diğerleri"},
		Message{Role: RoleUser, Content: "onay kapısı ne zaman devreye girer"},
	)

	hits, err := s.Search(context.Background(), "failover", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	// Real message text, not a summary: that is what makes this layer cost
	// zero tokens and invent nothing.
	if hits[0].Content != "router failover nasıl çalışıyor" {
		t.Fatalf("Content = %q, want the message verbatim", hits[0].Content)
	}
	if hits[0].SessionID != "s1" || hits[0].Seq != 1 {
		t.Fatalf("hit = %+v, want it to carry session and seq", hits[0])
	}
	if !strings.Contains(hits[0].Snippet, "[failover]") {
		t.Fatalf("Snippet = %q, want the match highlighted", hits[0].Snippet)
	}
}

// TestSearchSurvivesPunctuationPhrases: a model searching for `func (` must
// not get an FTS5 syntax error - the raw query is tried first, then a quoted
// fallback.
func TestSearchSurvivesPunctuationPhrases(t *testing.T) {
	s := newStore(t)
	seed(t, s, "s1", Message{Role: RoleAssistant, Content: "func (r *Router) Route() hata döndürüyor"})

	for _, q := range []string{"func (", "Route()", "r *Router", "hata: döndürüyor"} {
		hits, err := s.Search(context.Background(), q, 10)
		if err != nil {
			t.Fatalf("Search(%q) = error %v, want the quoted fallback to save it", q, err)
		}
		if len(hits) == 0 {
			t.Fatalf("Search(%q) found nothing", q)
		}
	}
}

// TestSearchMatchesTurkishSuffixes: FTS5 has no stemmer, so without the prefix
// fallback a search for "harness" would miss "harness'ın" - which is how this
// vault and these conversations actually read.
func TestSearchMatchesTurkishSuffixes(t *testing.T) {
	s := newStore(t)
	seed(t, s, "s1", Message{Role: RoleUser, Content: "harnessin onay kapısı nasıl kurulacak"})

	hits, err := s.Search(context.Background(), "harness", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("Search(\"harness\") missed \"harnessin\" - prefix fallback did not fire")
	}
}

// TestSearchKeepsDeliberateOperators: the raw-query-first order exists so a
// model that knows FTS5 syntax keeps its operators.
func TestSearchKeepsDeliberateOperators(t *testing.T) {
	s := newStore(t)
	seed(t, s, "s1",
		Message{Role: RoleUser, Content: "onay kapısı ve makbuz"},
		Message{Role: RoleUser, Content: "sadece makbuz"},
	)

	hits, err := s.Search(context.Background(), "onay AND makbuz", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1 (AND must stay an operator)", len(hits))
	}
}

func TestSearchRespectsLimit(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 30; i++ {
		seed(t, s, "s1", Message{Role: RoleUser, Content: "tekrarlanan terim"})
	}

	hits, err := s.Search(context.Background(), "tekrarlanan", 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 5 {
		t.Fatalf("got %d hits, want 5", len(hits))
	}
}

func TestSearchEmptyQueryIsAnError(t *testing.T) {
	s := newStore(t)

	if _, err := s.Search(context.Background(), "   ", 10); err == nil {
		t.Fatal("Search(blank) = nil error")
	}
}

func TestSessionReturnsConversationInOrder(t *testing.T) {
	s := newStore(t)
	seed(t, s, "s1",
		Message{Role: RoleUser, Content: "bir"},
		Message{Role: RoleAssistant, Content: "iki"},
		Message{Role: RoleTool, Content: "üç", ToolName: "Bash"},
	)
	seed(t, s, "s2", Message{Role: RoleUser, Content: "başka"})

	msgs, err := s.Session(context.Background(), "s1", 0)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3 (other sessions must not leak in)", len(msgs))
	}
	for i, want := range []string{"bir", "iki", "üç"} {
		if msgs[i].Content != want {
			t.Fatalf("msgs[%d] = %q, want %q", i, msgs[i].Content, want)
		}
	}
	if msgs[2].ToolName != "Bash" {
		t.Fatalf("tool_name = %q, want bash", msgs[2].ToolName)
	}
}

// TestFTSStaysInSyncOnUpdateAndDelete: the triggers exist so an application
// write path cannot forget to update the index. If they are wrong, search
// silently returns stale rows - the worst failure mode this package has.
func TestFTSStaysInSyncOnUpdateAndDelete(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	seed(t, s, "s1", Message{Role: RoleUser, Content: "eskimetin burada"})

	if _, err := s.db.ExecContext(ctx,
		`UPDATE messages SET content = 'yenimetin burada' WHERE session_id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if hits, _ := s.Search(ctx, "eskimetin", 10); len(hits) != 0 {
		t.Fatalf("search still finds the pre-update text: %+v", hits)
	}
	if hits, _ := s.Search(ctx, "yenimetin", 10); len(hits) != 1 {
		t.Fatalf("search does not find the updated text: %+v", hits)
	}

	if _, err := s.db.ExecContext(ctx, `DELETE FROM messages WHERE session_id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if hits, _ := s.Search(ctx, "yenimetin", 10); len(hits) != 0 {
		t.Fatalf("search still finds a deleted message: %+v", hits)
	}
}

func TestOpenPersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alt", "history.db")
	ctx := context.Background()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.Append(ctx, Message{
		SessionID: "s1", Role: RoleUser, Content: "kalıcı mesaj", AgentID: "hera",
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopening must find the data and must not fail on the existing schema.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()

	hits, err := s2.Search(ctx, "kalıcı", 10)
	if err != nil {
		t.Fatalf("Search after reopen: %v", err)
	}
	if len(hits) != 1 || hits[0].AgentID != "hera" {
		t.Fatalf("hits = %+v, want the persisted message with its agent", hits)
	}
}

func TestUseAfterCloseIsAnError(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if _, err := s.Append(context.Background(), Message{SessionID: "s", Role: RoleUser, Content: "x"}); err != ErrClosed {
		t.Fatalf("Append after Close = %v, want ErrClosed", err)
	}
	if _, err := s.Search(context.Background(), "x", 10); err != ErrClosed {
		t.Fatalf("Search after Close = %v, want ErrClosed", err)
	}
}

func TestCount(t *testing.T) {
	s := newStore(t)
	seed(t, s, "s1", Message{Role: RoleUser, Content: "a"}, Message{Role: RoleUser, Content: "b"})

	n, err := s.Count(context.Background())
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 2 {
		t.Fatalf("Count = %d, want 2", n)
	}
}
