//go:build !windows

package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/turnregistry"
)

// H3.6e fix 2: the chat records' directory is protected on every turn; a chat
// without a folder works in its own scratch folder and reaches nothing else
// of the directory (the records, the native conversations, another chat's
// scratch folder), in every approval mode, and no external access card is
// asked for any of it.

// scratchTurn runs one turn of a chat without a folder and returns its
// session event, every event after it and the tool results the model got.
func scratchTurn(t *testing.T, f *nativeChatFixture, extra map[string]any, calls ...llmCall) (turnregistry.Event, []turnregistry.Event, map[string]string) {
	t.Helper()
	at := f.llm.count()
	f.llm.queue(sseTools(calls...), sseText("tamam"))
	body := map[string]any{"workdir": nil, "prompt": "kayıtlar"}
	for k, v := range extra {
		body[k] = v
	}
	session, _, events := f.runTurn(t, body)
	return session, events, f.toolResults(t, at+1)
}

func TestNativeScratchChatReachesOnlyItsOwnFolder(t *testing.T) {
	// The allowed roots hold the state directory (every test directory is
	// under the temporary one): an external access grant could name any of
	// it, so only the protection keeps the rest of the directory closed.
	f := newNativeChatFixture(t, WithAllowedWorkdirRoots([]string{os.TempDir()}))
	// Another chat without a folder, with a file in its scratch folder, a
	// record and a native conversation.
	f.llm.queue(sseText("öteki"))
	otherSession, _, _ := f.runTurn(t, map[string]any{"workdir": nil, "prompt": "öteki"})
	otherDir := filepath.Join(f.sessions.workspace, otherSession.SessionID)
	otherFile := filepath.Join(otherDir, "gizli.txt")
	if err := os.WriteFile(otherFile, []byte("OTEKI-4141"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherRecord := filepath.Join(f.sessions.dir, chatAlias(otherSession.CLISessionID, "openai-compat")+".json")
	recordBefore := recordFile(t, f, otherSession.CLISessionID)
	store, err := f.sessions.nativeConversations()
	if err != nil {
		t.Fatal(err)
	}
	conversations := store.Dir()
	entries, err := os.ReadDir(conversations)
	if err != nil || len(entries) == 0 {
		t.Fatalf("native conversations: %v %v", entries, err)
	}
	conversation := filepath.Join(conversations, entries[0].Name())
	conversationBefore, _ := os.ReadFile(conversation)

	refusedCalls := []llmCall{
		readCall(t, "r_conv", conversation, nil),
		{"g_conv", "Glob", toolInput(t, map[string]any{"pattern": "*", "path": conversations})},
		{"s_conv", "Grep", toolInput(t, map[string]any{"pattern": ".", "path": conversations})},
		{"w_conv", "Write", toolInput(t, map[string]any{"path": filepath.Join(conversations, "yeni.json"), "content": "{}"})},
		readCall(t, "r_rec", otherRecord, nil),
		{"g_rec", "Glob", toolInput(t, map[string]any{"pattern": "*.json", "path": f.sessions.dir})},
		{"s_rec", "Grep", toolInput(t, map[string]any{"pattern": ".", "path": otherRecord})},
		{"w_rec", "Write", toolInput(t, map[string]any{"path": otherRecord, "content": "{}"})},
		readCall(t, "r_other", otherFile, nil),
		{"g_other", "Glob", toolInput(t, map[string]any{"pattern": "*", "path": otherDir})},
		{"s_other", "Grep", toolInput(t, map[string]any{"pattern": "OTEKI", "path": otherDir})},
		{"w_other", "Write", toolInput(t, map[string]any{"path": filepath.Join(otherDir, "yeni.txt"), "content": "x"})},
	}
	for _, mode := range []string{"ask", "auto_risky", "full_auto"} {
		t.Run(mode, func(t *testing.T) {
			calls := append([]llmCall(nil), refusedCalls...)
			own := []llmCall{{"g_own", "Glob", toolInput(t, map[string]any{"pattern": "*"})}}
			if mode == "full_auto" {
				// Writing asks a card in the other modes; full_auto runs it,
				// so the own folder's Write / Read / Edit / Glob are seen here.
				own = []llmCall{
					{"w_own", "Write", toolInput(t, map[string]any{"path": "kendi.txt", "content": "KENDI-4242"})},
					readCall(t, "r_own", "kendi.txt", nil),
					{"e_own", "Edit", toolInput(t, map[string]any{"path": "kendi.txt", "old_string": "KENDI", "new_string": "BENIM"})},
					{"g_own", "Glob", toolInput(t, map[string]any{"pattern": "*.txt"})},
				}
			}
			calls = append(own, calls...)
			session, events, results := scratchTurn(t, f, map[string]any{"approval_mode": mode}, calls...)
			if got := eventsOfTypeTurn(events, "approval_request"); len(got) != 0 {
				t.Fatalf("a card was asked: %+v", got)
			}
			for _, c := range refusedCalls {
				if !strings.Contains(results[c.id], "harness durum dizini") || strings.Contains(results[c.id], "OTEKI-4141") {
					t.Errorf("%s = %q, want refused", c.id, results[c.id])
				}
			}
			ownDir := filepath.Join(f.sessions.workspace, session.SessionID)
			if mode == "full_auto" {
				if strings.Contains(results["r_own"], "harness durum dizini") || !strings.Contains(results["r_own"], "KENDI-4242") {
					t.Errorf("own Read = %q", results["r_own"])
				}
				if !strings.Contains(results["g_own"], "kendi.txt") {
					t.Errorf("own Glob = %q", results["g_own"])
				}
				if data, _ := os.ReadFile(filepath.Join(ownDir, "kendi.txt")); string(data) != "BENIM-4242" {
					t.Errorf("own file %q (Write %q, Edit %q)", data, results["w_own"], results["e_own"])
				}
			} else if strings.Contains(results["g_own"], "harness durum dizini") {
				t.Errorf("own Glob = %q", results["g_own"])
			}
		})
	}
	if got := recordFile(t, f, otherSession.CLISessionID); got != recordBefore {
		t.Fatalf("the other chat's record changed: %s", got)
	}
	if data, _ := os.ReadFile(conversation); string(data) != string(conversationBefore) {
		t.Fatal("the other chat's conversation changed")
	}
	if data, _ := os.ReadFile(otherFile); string(data) != "OTEKI-4141" {
		t.Fatalf("the other chat's file changed: %q", data)
	}
	for _, path := range []string{filepath.Join(conversations, "yeni.json"), filepath.Join(otherDir, "yeni.txt")} {
		if _, err := os.Lstat(path); err == nil {
			t.Fatalf("%s was written", path)
		}
	}
}

// A branch runs in its parent's scratch folder: the opening holds for that
// folder (it is the branch's own workdir), the rest stays closed.
func TestNativeScratchForkWorksInTheParentsFolder(t *testing.T) {
	f := newNativeChatFixture(t, WithAllowedWorkdirRoots([]string{os.TempDir()}))
	session, first, _ := twoTurnParent(t, f, map[string]any{"workdir": nil})
	parentMeta, _ := f.sessions.chatMetadataForCLI(session.CLISessionID)
	if !f.sessions.isScratchWorkdir(parentMeta.WorkDir) {
		t.Fatalf("parent folder %s", parentMeta.WorkDir)
	}
	if err := os.WriteFile(filepath.Join(parentMeta.WorkDir, "ebeveyn.txt"), []byte("EBEVEYN-4343"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(f.sessions.dir, chatAlias(session.CLISessionID, "openai-compat")+".json")
	at := f.llm.count()
	f.llm.queue(sseTools(
		readCall(t, "r_parent", "ebeveyn.txt", nil),
		llmCall{"w_branch", "Write", toolInput(t, map[string]any{"path": "dal.txt", "content": "DAL"})},
		readCall(t, "r_rec", record, nil),
	), sseText("tamam"))
	_, _, events := f.runTurn(t, nativeForkExtra(session.CLISessionID, first.ForkAnchor, map[string]any{"workdir": nil, "approval_mode": "full_auto"}))
	if got := eventsOfTypeTurn(events, "approval_request"); len(got) != 0 {
		t.Fatalf("a card was asked: %+v", got)
	}
	results := f.toolResults(t, at+1)
	if !strings.Contains(results["r_parent"], "EBEVEYN-4343") {
		t.Errorf("branch Read = %q", results["r_parent"])
	}
	if !strings.Contains(results["r_rec"], "harness durum dizini") {
		t.Errorf("branch Read of the record = %q", results["r_rec"])
	}
	if data, err := os.ReadFile(filepath.Join(parentMeta.WorkDir, "dal.txt")); err != nil || string(data) != "DAL" {
		t.Fatalf("branch Write: %q %v (%q)", data, err, results["w_branch"])
	}
}
