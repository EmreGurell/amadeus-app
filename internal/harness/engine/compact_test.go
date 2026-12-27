package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/tools"
)

// fakeOllama answers every /api/chat request with one fixed message.
func fakeOllama(t *testing.T, content string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"` + content + `"},"done":true,"prompt_eval_count":40,"eval_count":9}` + "\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func compactConversation() []harness.Message {
	msgs := []harness.Message{{Role: harness.RoleUser, Content: "r.txt dosyasını düzelt, İŞARET-42"}}
	for i := 0; i < 6; i++ {
		id := "c" + string(rune('a'+i))
		msgs = append(msgs,
			harness.Message{Role: harness.RoleAssistant, Content: strings.Repeat("düşünce ", 50), ToolCalls: []harness.ToolCall{{ID: id, Name: tools.ToolRead, Input: []byte(`{"path":"r.txt"}`)}}},
			harness.Message{Role: harness.RoleTool, ToolCallID: id, ToolName: tools.ToolRead, Content: strings.Repeat("satır\n", 500)},
		)
	}
	return append(msgs, harness.Message{Role: harness.RoleAssistant, Content: "okudum"})
}

// Through Build's real tools (H2.7a): a compaction writes the whole
// pre-compaction conversation into the session's spill directory, the
// summary names it, the session's own Read opens it, and the session's read
// record is gone - the next Edit of a file read before gets not_read.
func TestCompactionTranscriptAndReadRecordThroughBuild(t *testing.T) {
	srv := fakeOllama(t, "ÖZET: r.txt incelendi")
	account := ollamaAccount("ollama-1")
	account.BaseURL = srv.URL
	d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Files = tools.NewFileStateManager()
	d.ContextUsage = harness.NewContextLedger()
	root, err := tools.OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d.Spill = root
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: work, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": "r.txt"}); res.IsError {
		t.Fatalf("Read = %q", res.Output)
	}

	res, err := b.Loop.Compact(context.Background(), harness.CompactRequest{SessionID: "s1", AgentID: "hera", Messages: compactConversation()}, nil)
	if err != nil || !res.Compacted || res.Stage != "summary" {
		t.Fatalf("Compact = %+v, %v", res, err)
	}
	m := regexp.MustCompile(`tam dökümü: (\S+)`).FindStringSubmatch(res.Messages[0].Content)
	if m == nil {
		t.Fatalf("summary names no transcript: %q", res.Messages[0].Content)
	}
	path := m[1]
	if filepath.Dir(path) == root.Dir() || !strings.HasPrefix(path, root.Dir()) {
		t.Fatalf("transcript %s is not in the session's spill directory under %s", path, root.Dir())
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("transcript stat = %v, %v", info, err)
	}
	read := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": path})
	if read.IsError || !strings.Contains(read.Output, "İŞARET-42") || !strings.Contains(read.Output, "araç sonucu: Read") {
		t.Fatalf("Read of the transcript = %.300q", read.Output)
	}

	if res := editCall(b.Registry, "r.txt", "bir", "iki"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("Edit after compaction = %q, want not_read", res.Output)
	}
}

// Without spill (-no-history, a read-only agent) no file is written and the
// summary names none.
func TestCompactionWithoutSpillWritesNoTranscript(t *testing.T) {
	srv := fakeOllama(t, "ÖZET")
	account := ollamaAccount("ollama-1")
	account.BaseURL = srv.URL
	d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("hera", "ollama")})
	b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Loop.Compact(context.Background(), harness.CompactRequest{SessionID: "s1", Messages: compactConversation()}, nil)
	if err != nil || !res.Compacted {
		t.Fatalf("Compact = %+v, %v", res, err)
	}
	if strings.Contains(res.Messages[0].Content, "dökümü") {
		t.Fatalf("summary names a transcript without spill: %q", res.Messages[0].Content)
	}
}

// ForgetSessionFiles is what the gateway and `amadeus chat` call on a bridge
// CLI's compact event: that session's next Edit needs a Read, others keep
// theirs.
func TestForgetSessionFilesResetsOneBridgeSession(t *testing.T) {
	d := &Deps{Files: tools.NewFileStateManager()}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.txt"), []byte("bir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	one, _ := d.BuildBridge(Request{SessionID: "b1", WorkDir: work})
	two, _ := d.BuildBridge(Request{SessionID: "b2", WorkDir: work})
	for _, b := range []Bridge{one, two} {
		if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": "r.txt"}); res.IsError {
			t.Fatal(res.Output)
		}
	}
	d.ForgetSessionFiles("b1")
	if res := editCall(one.Registry, "r.txt", "bir", "iki"); !res.IsError || !strings.HasPrefix(res.Output, tools.ClassNotRead) {
		t.Fatalf("Edit after forget = %q", res.Output)
	}
	if res := editCall(two.Registry, "r.txt", "bir", "iki"); res.IsError {
		t.Fatalf("other session's Edit = %q", res.Output)
	}
	(*Deps)(nil).ForgetSessionFiles("x")
	(&Deps{}).ForgetSessionFiles("x")
}
