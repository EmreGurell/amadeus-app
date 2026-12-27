package requestlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness"
)

func openMem(t *testing.T) *Store {
	t.Helper()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func record(t *testing.T, s *Store, session string, turn int, req harness.ProviderRequest) string {
	t.Helper()
	id, err := s.RecordRequest(context.Background(), harness.RequestRecord{
		SessionID: session, AgentID: "hera", AccountID: "acc-1", TurnSeq: turn, Request: req,
	})
	if err != nil {
		t.Fatalf("RecordRequest: %v", err)
	}
	return id
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// assertExact compares field by field: reflect.DeepEqual (which also tells
// nil from empty) and, separately, the raw bytes of every string and raw JSON
// field, so a passing test cannot hide a re-encoding.
func assertExact(t *testing.T, label string, got, want harness.ProviderRequest) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: DeepEqual farklı\n got: %#v\nwant: %#v", label, got, want)
	}
	if !bytes.Equal([]byte(got.System), []byte(want.System)) || got.Model != want.Model || got.MaxTokens != want.MaxTokens {
		t.Fatalf("%s: System/Model/MaxTokens farklı", label)
	}
	if len(got.Messages) != len(want.Messages) || len(got.Tools) != len(want.Tools) || len(got.Images) != len(want.Images) {
		t.Fatalf("%s: uzunluklar farklı", label)
	}
	for i := range want.Messages {
		g, w := got.Messages[i], want.Messages[i]
		if !bytes.Equal([]byte(g.Content), []byte(w.Content)) || g.Role != w.Role || g.ToolCallID != w.ToolCallID || g.ToolName != w.ToolName || g.IsError != w.IsError {
			t.Fatalf("%s: mesaj %d farklı", label, i)
		}
		for j := range w.ToolCalls {
			if !bytes.Equal(g.ToolCalls[j].Input, w.ToolCalls[j].Input) || g.ToolCalls[j].ID != w.ToolCalls[j].ID || g.ToolCalls[j].Name != w.ToolCalls[j].Name {
				t.Fatalf("%s: mesaj %d çağrı %d farklı", label, i, j)
			}
		}
	}
	for i := range want.Tools {
		g, w := got.Tools[i], want.Tools[i]
		if g.Name != w.Name || g.Description != w.Description || !bytes.Equal(g.Parameters, w.Parameters) {
			t.Fatalf("%s: araç %d farklı", label, i)
		}
	}
	for i := range want.Images {
		if got.Images[i] != want.Images[i] {
			t.Fatalf("%s: görsel %d farklı", label, i)
		}
	}
}

// Tools whose parameters carry whitespace and HTML-escapable characters that
// encoding/json would rewrite.
func testTools() []harness.ToolSchema {
	return []harness.ToolSchema{
		{Name: "Read", Description: "dosya oku <yol>", Parameters: json.RawMessage("{\n  \"type\": \"object\",\n  \"properties\": {\"path\": {\"type\": \"string\", \"description\": \"a<b & c>d\"}}\n}")},
		{Name: "Bash", Description: "komut", Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "NoParams", Description: "", Parameters: nil},
	}
}

// conversation builds a growing conversation; turn i appends an assistant
// tool call and its result, the way the loop does.
func conversation(turns int) []harness.Message {
	msgs := []harness.Message{{Role: harness.RoleUser, Content: "görevi yap"}}
	for i := 0; i < turns; i++ {
		id := fmt.Sprintf("call-%d", i)
		msgs = append(msgs,
			harness.Message{Role: harness.RoleAssistant, Content: fmt.Sprintf("adım %d", i), ToolCalls: []harness.ToolCall{
				{ID: id, Name: "Read", Input: json.RawMessage(fmt.Sprintf("{ \"path\" : \"f%d.go\" }", i))},
			}},
			harness.Message{Role: harness.RoleTool, Content: fmt.Sprintf("satır %d\n<çıktı & devam>", i), ToolCallID: id, ToolName: "Read"},
		)
	}
	return msgs
}

func baseRequest(messages []harness.Message) harness.ProviderRequest {
	return harness.ProviderRequest{
		System:    "Sen Amadeus'sun.\n\n## Bellek\n- not",
		Messages:  messages,
		Tools:     testTools(),
		Model:     "claude-opus-5-5",
		MaxTokens: 8192,
	}
}

// (a) Every request of a multi-request session comes back exactly as written,
// including the awkward cases: invalid UTF-8 in a tool result, raw JSON with
// whitespace, nil vs empty tool calls, an empty (non-nil) input, images.
func TestReconstructReturnsEveryRequestExactly(t *testing.T) {
	s := openMem(t)
	var written []harness.ProviderRequest
	for turn := 0; turn < 6; turn++ {
		msgs := conversation(turn)
		if turn >= 2 {
			msgs = append(msgs,
				harness.Message{Role: harness.RoleTool, Content: "ikili \xff\xfe çıktı", ToolCallID: "x", IsError: true},
				harness.Message{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{}},
				harness.Message{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "e", Name: "Bash", Input: json.RawMessage{}}}},
			)
		}
		req := baseRequest(msgs)
		if turn == 3 {
			req.Images = []string{"aGVsbG8=", "d29ybGQ="}
		}
		written = append(written, req)
		record(t, s, "s1", turn+1, req)
	}
	for i, want := range written {
		got, err := s.Reconstruct(context.Background(), "s1", int64(i+1))
		if err != nil {
			t.Fatalf("Reconstruct %d: %v", i+1, err)
		}
		assertExact(t, fmt.Sprintf("seq %d", i+1), got, want)
	}
}

// Nil and empty are both kept as they were sent, for every slice field.
func TestNilAndEmptySlicesArePreserved(t *testing.T) {
	s := openMem(t)
	cases := []harness.ProviderRequest{
		{Messages: nil, Tools: nil, Images: nil},
		{Messages: []harness.Message{}, Tools: []harness.ToolSchema{}, Images: []string{}},
		{Messages: []harness.Message{{Role: harness.RoleUser}}, Tools: []harness.ToolSchema{{Name: "t", Parameters: json.RawMessage{}}}},
	}
	for i, want := range cases {
		session := fmt.Sprintf("nil-%d", i)
		record(t, s, session, 1, want)
		got, err := s.Reconstruct(context.Background(), session, 1)
		if err != nil {
			t.Fatalf("Reconstruct: %v", err)
		}
		assertExact(t, session, got, want)
		if (got.Messages == nil) != (want.Messages == nil) || (got.Tools == nil) != (want.Tools == nil) || (got.Images == nil) != (want.Images == nil) {
			t.Fatalf("%s: nil/boş ayrımı kayboldu", session)
		}
	}
}

// Prefix extension is stored as a delta; the row says so.
func TestExtensionIsStoredAsDelta(t *testing.T) {
	s := openMem(t)
	record(t, s, "s1", 1, baseRequest(conversation(1)))
	record(t, s, "s1", 2, baseRequest(conversation(2)))
	var parent string
	var prefix int
	var appended []byte
	if err := s.db.QueryRow(`SELECT parent_id, prefix_len, appended FROM requests WHERE session_id='s1' AND seq=2`).Scan(&parent, &prefix, &appended); err != nil {
		t.Fatal(err)
	}
	if parent == "" || prefix != 3 {
		t.Fatalf("parent=%q prefix=%d, want parent set and prefix 3", parent, prefix)
	}
	msgs, err := decodeMessages(appended)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("appended = %d mesaj (%v), want 2", len(msgs), err)
	}
}

// (b) A request that is not an extension of the previous one (compaction,
// branching) is written in full and still rebuilt exactly; the next request
// chains onto it.
func TestNonExtensionIsWrittenInFull(t *testing.T) {
	s := openMem(t)
	first := baseRequest(conversation(3))
	record(t, s, "s1", 1, first)

	// Same length budget, different history: a compacted conversation.
	compacted := baseRequest([]harness.Message{
		{Role: harness.RoleUser, Content: "özet: önceki 3 adım yapıldı"},
		{Role: harness.RoleAssistant, Content: "devam"},
	})
	record(t, s, "s1", 2, compacted)

	// One message changed in the middle (same count): also not an extension.
	edited := baseRequest(conversation(3))
	edited.Messages[2].Content = "değişti"
	edited.Messages = append(edited.Messages, harness.Message{Role: harness.RoleUser, Content: "sonra"})
	record(t, s, "s1", 3, edited)

	follow := edited
	follow.Messages = append(append([]harness.Message(nil), edited.Messages...), harness.Message{Role: harness.RoleAssistant, Content: "tamam"})
	record(t, s, "s1", 4, follow)

	for seq, wantParent := range map[int64]bool{2: false, 3: false, 4: true} {
		var parent string
		var prefix int
		if err := s.db.QueryRow(`SELECT parent_id, prefix_len FROM requests WHERE session_id='s1' AND seq=?`, seq).Scan(&parent, &prefix); err != nil {
			t.Fatal(err)
		}
		if (parent != "") != wantParent || (!wantParent && prefix != 0) {
			t.Fatalf("seq %d: parent=%q prefix=%d, want parent=%v", seq, parent, prefix, wantParent)
		}
	}
	for i, want := range []harness.ProviderRequest{first, compacted, edited, follow} {
		got, err := s.Reconstruct(context.Background(), "s1", int64(i+1))
		if err != nil {
			t.Fatalf("Reconstruct %d: %v", i+1, err)
		}
		assertExact(t, fmt.Sprintf("seq %d", i+1), got, want)
	}
}

// (c) Unchanged system prompt and tool schemas are one blob each, across
// requests and sessions; a change adds exactly one.
func TestBlobsAreStoredOnce(t *testing.T) {
	s := openMem(t)
	for i := 1; i <= 5; i++ {
		record(t, s, "s1", i, baseRequest(conversation(i)))
	}
	record(t, s, "s2", 1, baseRequest(conversation(1)))
	// system + tools + images(null)
	if n := countRows(t, s, `SELECT COUNT(*) FROM blobs`); n != 3 {
		t.Fatalf("blobs = %d, want 3", n)
	}
	if n := countRows(t, s, `SELECT COUNT(DISTINCT system_hash) FROM requests`); n != 1 {
		t.Fatalf("distinct system_hash = %d", n)
	}

	changed := baseRequest(conversation(6))
	changed.System += "\n- yeni not"
	record(t, s, "s1", 6, changed)
	if n := countRows(t, s, `SELECT COUNT(*) FROM blobs`); n != 4 {
		t.Fatalf("sistem değişince blobs = %d, want 4", n)
	}

	// Whitespace-only change in parameters is a change: no canonicalization.
	tools := testTools()
	tools[1].Parameters = json.RawMessage(`{ "type":"object"}`)
	reshaped := baseRequest(conversation(7))
	reshaped.System = changed.System
	reshaped.Tools = tools
	record(t, s, "s1", 7, reshaped)
	if n := countRows(t, s, `SELECT COUNT(*) FROM blobs`); n != 5 {
		t.Fatalf("şema değişince blobs = %d, want 5", n)
	}
	got, err := s.Reconstruct(context.Background(), "s1", 7)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "seq 7", got, reshaped)
}

// (d) Over 50 requests the stored messages total about one copy of the final
// conversation (linear), not the sum of every prefix (quadratic).
func TestAppendedGrowsLinearly(t *testing.T) {
	s := openMem(t)
	const n = 50
	final := conversation(n - 1)
	naive := 0
	for i := 0; i < n; i++ {
		msgs := final[:1+2*i]
		record(t, s, "s1", i+1, baseRequest(msgs))
		enc, err := encodeAll(msgs)
		if err != nil {
			t.Fatal(err)
		}
		naive += len(joinArray(enc, false))
	}
	enc, err := encodeAll(final)
	if err != nil {
		t.Fatal(err)
	}
	once := len(joinArray(enc, false))
	stored := countRows(t, s, `SELECT SUM(LENGTH(appended)) FROM requests WHERE session_id='s1'`)
	// Each row adds at most "[]" and a comma of framing over its share.
	if stored > once+3*n {
		t.Fatalf("appended toplamı %d bayt; son konuşmanın tek kopyası %d - doğrusal değil", stored, once)
	}
	if stored*10 > naive {
		t.Fatalf("appended toplamı %d, önek toplamı %d - fark beklenenden küçük", stored, naive)
	}
	t.Logf("50 istek: saklanan %d bayt, tek kopya %d, saf (karesel) %d", stored, once, naive)

	got, err := s.Reconstruct(context.Background(), "s1", n)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "seq 50", got, baseRequest(final))
}

// (e) Concurrent writers to one session get distinct, gap-free sequences and
// every request is still rebuilt exactly as its writer sent it.
func TestConcurrentWritesDoNotCollide(t *testing.T) {
	s := openMem(t)
	const workers, each = 8, 6
	var mu sync.Mutex
	byID := map[string]harness.ProviderRequest{}
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				msgs := conversation(i)
				msgs[0].Content = fmt.Sprintf("işçi %d", w)
				req := baseRequest(msgs)
				id, err := s.RecordRequest(context.Background(), harness.RequestRecord{SessionID: "s1", TurnSeq: i + 1, Request: req})
				if err != nil {
					errs <- err
					return
				}
				mu.Lock()
				byID[id] = req
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("eşzamanlı yazım: %v", err)
	}
	list, err := s.List(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != workers*each {
		t.Fatalf("list = %d, want %d", len(list), workers*each)
	}
	for i, sm := range list {
		if sm.Seq != int64(i+1) {
			t.Fatalf("seq %d at index %d - boşluk ya da çakışma", sm.Seq, i)
		}
		got, err := s.Reconstruct(context.Background(), "s1", sm.Seq)
		if err != nil {
			t.Fatalf("Reconstruct %d: %v", sm.Seq, err)
		}
		assertExact(t, fmt.Sprintf("seq %d", sm.Seq), got, byID[sm.ID])
	}
}

// (f) Unknown session and unknown sequence are distinct, readable errors.
func TestUnknownSessionAndSeqAreClearErrors(t *testing.T) {
	s := openMem(t)
	record(t, s, "s1", 1, baseRequest(conversation(1)))
	ctx := context.Background()

	_, err := s.Reconstruct(ctx, "yok", 1)
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), `"yok" oturumuna ait istek yok`) {
		t.Fatalf("bilinmeyen oturum hatası = %v", err)
	}
	_, err = s.Reconstruct(ctx, "s1", 9)
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "9. istek yok (1-1 arası var)") {
		t.Fatalf("bilinmeyen seq hatası = %v", err)
	}
	if _, err := s.List(ctx, "yok"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("List bilinmeyen oturum = %v", err)
	}
	if _, err := s.Response(ctx, "s1", 1); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "yanıtı yok") {
		t.Fatalf("yanıtsız istek = %v", err)
	}
	if err := s.RecordResponse(ctx, "yok", harness.ResponseRecord{OK: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bilinmeyen istek kimliğine yanıt = %v", err)
	}
	if _, err := s.RecordRequest(ctx, harness.RequestRecord{}); err == nil {
		t.Fatal("oturumsuz istek kabul edildi")
	}
}

func TestResponseRoundTrip(t *testing.T) {
	s := openMem(t)
	ctx := context.Background()
	id := record(t, s, "s1", 1, baseRequest(conversation(0)))
	cost := 0.0125
	want := harness.ResponseRecord{
		OK: true,
		Result: harness.ProviderResult{
			StopReason: harness.StopToolUse, Content: "okuyorum",
			ToolCalls:   []harness.ToolCall{{ID: "c1", Name: "Read", Input: json.RawMessage(`{ "path": "a" }`)}},
			InputTokens: 10, OutputTokens: 20, CacheReadInputTokens: 30, CacheCreationInputTokens: 40, CostUSD: &cost,
		},
		Retries: 2, Duration: 1500 * time.Millisecond, CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
	}
	if err := s.RecordResponse(ctx, id, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Response(ctx, "s1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("CreatedAt %v != %v", got.CreatedAt, want.CreatedAt)
	}
	got.CreatedAt = want.CreatedAt
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("yanıt farklı\n got: %#v\nwant: %#v", got, want)
	}
	if err := s.RecordResponse(ctx, id, want); err == nil {
		t.Fatal("aynı isteğe ikinci yanıt kabul edildi")
	}

	id2 := record(t, s, "s1", 2, baseRequest(conversation(1)))
	if err := s.RecordResponse(ctx, id2, harness.ResponseRecord{Error: "HTTP 401", ErrorClass: "http_401"}); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !list[0].OK || list[0].Retries != 2 || list[0].CacheCreationInputTokens != 40 || list[0].CostUSD == nil || list[0].MessageCount != 1 {
		t.Fatalf("list[0] = %+v", list[0])
	}
	if list[1].OK || !list[1].HasResponse || list[1].ErrorClass != "http_401" || list[1].MessageCount != 3 {
		t.Fatalf("list[1] = %+v", list[1])
	}
}

// A corrupted chain is reported, never silently answered.
func TestBrokenChainIsAnError(t *testing.T) {
	s := openMem(t)
	record(t, s, "s1", 1, baseRequest(conversation(1)))
	record(t, s, "s1", 2, baseRequest(conversation(2)))
	// Fewer messages than the child inherits.
	if _, err := s.db.Exec(`UPDATE requests SET appended = '[{"role":"user","content":"sahte"}]' WHERE seq = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconstruct(context.Background(), "s1", 2); err == nil || !strings.Contains(err.Error(), "mesaj devralıyor") {
		t.Fatalf("kısa üst kayıt = %v", err)
	}
	// Same count, different content: only the digest can tell.
	if _, err := s.db.Exec(`UPDATE requests SET appended = '[{"role":"user","content":"a"},{"role":"user","content":"b"},{"role":"user","content":"c"}]' WHERE seq = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reconstruct(context.Background(), "s1", 2); err == nil || !strings.Contains(err.Error(), "özet tutmuyor") {
		t.Fatalf("içeriği değişmiş zincir = %v", err)
	}
}

// (g) The database is 0600 (and so are its WAL/SHM files) in a 0700 directory.
func TestFilePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "harness")
	path := filepath.Join(dir, "requests.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	record(t, s, "s1", 1, baseRequest(conversation(1)))
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("dizin izni %o, want 700", info.Mode().Perm())
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) && p != path {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s izni %o, want 600", filepath.Base(p), info.Mode().Perm())
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// An existing file with looser permissions is tightened on open.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("yeniden açılışta izin %o, want 600", info.Mode().Perm())
	}
	// And the data survived the reopen.
	if _, err := s.Reconstruct(context.Background(), "s1", 1); err != nil {
		t.Fatal(err)
	}
}

// The codec lists every field by hand. A field added to one of these types
// would be dropped silently and Reconstruct would stop being exact, with no
// existing test noticing (they cannot fill a field they do not know). This
// fails first: update codec.go, its round-trip test, then the count here.
func TestCodecCoversEveryField(t *testing.T) {
	for _, tc := range []struct {
		typ  reflect.Type
		want int
	}{
		// ProviderRequest.Media (a reader, not request content) is
		// deliberately not stored; the 7th field.
		{reflect.TypeOf(harness.ProviderRequest{}), 7},
		// Message.Memory (H4.1a bookkeeping, never on a request) is
		// deliberately not stored; the 13th field.
		{reflect.TypeOf(harness.Message{}), 13},
		{reflect.TypeOf(harness.MediaRef{}), 6},
		{reflect.TypeOf(harness.ToolCall{}), 3},
		{reflect.TypeOf(harness.ToolSchema{}), 3},
		{reflect.TypeOf(harness.TurnEnd{}), 8},
	} {
		if got := tc.typ.NumField(); got != tc.want {
			t.Errorf("%s has %d fields, codec was written for %d: teach requestlog/codec.go the new field",
				tc.typ.Name(), got, tc.want)
		}
	}
}

// A turn still running while the gateway shuts down writes to a closed store:
// that must be an error, never a panic.
func TestWritesRacingCloseReturnErrors(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				// Errors are expected once Close lands; panics are the bug.
				_, _ = s.RecordRequest(context.Background(), harness.RequestRecord{
					SessionID: fmt.Sprintf("s%d", w), TurnSeq: i + 1, Request: baseRequest(conversation(1)),
				})
			}
		}(w)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if _, err := s.RecordRequest(context.Background(), harness.RequestRecord{SessionID: "s", Request: baseRequest(nil)}); err == nil {
		t.Fatal("write after Close succeeded")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
