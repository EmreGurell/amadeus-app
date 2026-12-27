package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/memory"
)

// sentMessages is one captured Ollama request: its messages, the system
// prompt first.
type sentMessages []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (s sentMessages) system() string { return s[0].Content }
func (s sentMessages) last() string   { return s[len(s)-1].Content }

// captureOllama answers every request with a plain "OK" and records its
// messages (sequential, no loopback port).
func captureOllama(t *testing.T) *[]sentMessages {
	t.Helper()
	var (
		mu   sync.Mutex
		reqs []sentMessages
	)
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = skillPromptTransport(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var body struct {
			Messages sentMessages `json:"messages"`
		}
		if err := json.Unmarshal(b, &body); err != nil {
			return nil, err
		}
		mu.Lock()
		reqs = append(reqs, body.Messages)
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"message":{"role":"assistant","content":"OK"},"done":true,"done_reason":"stop"}`)),
		}, nil
	})
	return &reqs
}

// buildAndRun builds a session (a new Build, as every gateway turn does) and
// runs one turn over msgs, returning the conversation as the session record
// stores it.
func buildAndRun(t *testing.T, d *Deps, req Request, prompt string, msgs []harness.Message) []harness.Message {
	t.Helper()
	built, err := d.Build(req)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	res, err := built.Loop.Run(context.Background(), harness.RunRequest{
		SessionID: req.SessionID, AgentID: req.AgentID, Prompt: prompt, Messages: msgs,
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	data, err := harness.MarshalMessages(res.Messages)
	if err != nil {
		t.Fatal(err)
	}
	out, err := harness.UnmarshalMessages(data)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func layeredDeps(t *testing.T) (*Deps, *memory.Store) {
	t.Helper()
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")},
		[]agents.Agent{nativeAgent("hera", "ollama"), nativeAgent("zeus", "ollama")})
	mem, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	d.Memory = mem
	return d, mem
}

// Build hands the session's view to the loop: the agent's layer by its id,
// the project's by ChatProjectID, the shared one unless MemoryIsolated.
func TestBuildPassesTheMemoryView(t *testing.T) {
	d, mem := layeredDeps(t)
	_ = mem.Write(memory.FileMemory, "ortak karar")
	hera, _ := memory.AgentScope("hera")
	_ = mem.WriteScope(hera, memory.FileMemory, "hera notu")
	p7, _ := memory.ProjectScope(7)
	_ = mem.WriteScope(p7, memory.FileMemory, "proje yedi")
	reqs := captureOllama(t)

	cases := []struct {
		req       Request
		want, not []string
	}{
		{Request{SessionID: "a", AgentID: "hera", ChatProjectID: 7}, []string{"ortak karar", "hera notu", "proje yedi"}, nil},
		{Request{SessionID: "b", AgentID: "zeus", ChatProjectID: 8}, []string{"ortak karar"}, []string{"hera notu", "proje yedi"}},
		{Request{SessionID: "c", AgentID: "hera", MemoryIsolated: true}, []string{"hera notu"}, []string{"ortak karar", "proje yedi"}},
	}
	for _, tc := range cases {
		tc.req.WorkDir = t.TempDir()
		buildAndRun(t, d, tc.req, "merhaba", nil)
		sys := (*reqs)[len(*reqs)-1].system()
		for _, w := range tc.want {
			if !strings.Contains(sys, w) {
				t.Errorf("%s: system lacks %q", tc.req.SessionID, w)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(sys, n) {
				t.Errorf("%s: system has %q", tc.req.SessionID, n)
			}
		}
	}
}

// Bridge: a CLI session writes the shared layer through the bridge's Memory
// tool (the same store); a running native session gets it as an update on its
// next turn, with its system prompt unchanged.
func TestBridgeMemoryWriteReachesANativeSessionAsAnUpdate(t *testing.T) {
	d, mem := layeredDeps(t)
	_ = mem.Write(memory.FileMemory, "ilk karar")
	reqs := captureOllama(t)
	native := Request{SessionID: "native-1", AgentID: "hera", WorkDir: t.TempDir()}
	msgs := buildAndRun(t, d, native, "bir", nil)

	bridge, err := d.BuildBridge(Request{SessionID: "cli-1", AgentID: "zeus", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := bridge.Registry.Get("Memory")
	if !ok {
		t.Fatal("bridge registry has no Memory tool")
	}
	// H4.1b: the layer is named; without it the write would go to zeus's
	// own agent layer (the fallback), not to the shared one hera sees.
	if res := tool.Execute(context.Background(), json.RawMessage(`{"action":"write","scope":"shared","file":"MEMORY","content":"köprüden gelen karar"}`)); res.IsError {
		t.Fatalf("bridge write: %s", res.Output)
	}

	buildAndRun(t, d, native, "iki", msgs)
	first, second := (*reqs)[0], (*reqs)[1]
	if first.system() != second.system() || strings.Contains(second.system(), "köprüden") {
		t.Fatalf("native system prompt moved:\n%s\n---\n%s", first.system(), second.system())
	}
	if note := second.last(); !strings.Contains(note, `<bellek_guncellemesi katman="ortak">`) || !strings.Contains(note, "köprüden gelen karar") || !strings.HasSuffix(note, "iki") {
		t.Fatalf("native turn did not get the update: %q", note)
	}
}
