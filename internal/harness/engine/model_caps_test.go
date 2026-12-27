package engine

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/registry"
	"amadeus/internal/router"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(out); log.SetFlags(flags) })
	return &buf
}

// An Ollama server that does not answer leaves the model unknown, with the
// same log line as before the sources became layers (H3.1a). A model name is
// a local tag there, so the vendors' name table does not answer instead, and
// neither does the model catalog.
func TestImageInputOllamaFailure(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusInternalServerError)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	account := accounts.Account{ID: "o", Brand: "ollama", BaseURL: srv.URL}
	yes := true
	d := &Deps{ModelCatalog: fakeCatalog{"claude-local": &yes, "llava-x": &yes}}
	for _, model := range []string{"llava-x", "claude-local", "gpt-5-local"} {
		buf := captureLog(t)
		if got := d.imageInput(Request{}, account, registry.OllamaAdapter, model); got != harness.ImageInputUnknown {
			t.Errorf("%s = %v, want unknown", model, got)
		}
		want := "engine: Ollama modelinin görsel yeteneği okunamadı, bilinmiyor sayılıyor: " +
			"Ollama model yetenekleri doğrulanamadı (" + model + "): HTTP 500\n"
		if buf.String() != want {
			t.Errorf("log = %q, want %q", buf.String(), want)
		}
	}
}

// A server that answers "no vision" is a no, not an unknown, whatever the
// name looks like.
func TestImageInputOllamaNoIsNotUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"capabilities":["completion","tools"]}`))
	}))
	defer srv.Close()
	account := accounts.Account{ID: "o", Brand: "ollama", BaseURL: srv.URL}
	buf := captureLog(t)
	d := &Deps{}
	if got := d.imageInput(Request{}, account, registry.OllamaAdapter, "claude-no-vision"); got != harness.ImageInputNo {
		t.Fatalf("got %v, want no", got)
	}
	if strings.TrimSpace(buf.String()) != "" {
		t.Fatalf("logged %q", buf.String())
	}
}

// The request's own answer is final without asking anyone.
func TestImageInputOverrideAsksNobody(t *testing.T) {
	var shows atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		shows.Add(1)
		w.Write([]byte(`{"capabilities":["vision"]}`))
	}))
	defer srv.Close()
	account := accounts.Account{ID: "o", Brand: "ollama", BaseURL: srv.URL}
	no := false
	d := &Deps{ImageInput: func(accounts.Account, string, string) harness.ImageInputSupport { return harness.ImageInputYes }}
	if got := d.imageInput(Request{ImageInput: &no}, account, registry.OllamaAdapter, "llava-y"); got != harness.ImageInputNo {
		t.Fatalf("request override = %v, want no", got)
	}
	if got := d.imageInput(Request{}, account, registry.OllamaAdapter, "llava-y"); got != harness.ImageInputYes {
		t.Fatalf("Deps override = %v, want yes", got)
	}
	if shows.Load() != 0 {
		t.Fatalf("/api/show asked %d times", shows.Load())
	}
}

// Request.ModelCaps is the caller's layer (H3.1a): over the catalog and the
// table, under the request's own ImageInput, and only for the fields it knows.
func TestModelCapsOverrideLayer(t *testing.T) {
	yes := true
	d := &Deps{ModelCatalog: fakeCatalog{"gpt-5.5": &yes}}
	codex := accounts.Account{Brand: "codex"}
	const adapter = "openai-responses"
	no := Request{ModelCaps: modelcaps.Caps{ImageInput: modelcaps.No}}
	if got := d.imageInput(no, codex, adapter, "gpt-5.5"); got != harness.ImageInputNo {
		t.Fatalf("override = %v, want no", got)
	}
	no.ImageInput = &yes
	if got := d.imageInput(no, codex, adapter, "gpt-5.5"); got != harness.ImageInputYes {
		t.Fatalf("request ImageInput = %v, want yes", got)
	}
	windowOnly := Request{ModelCaps: modelcaps.Caps{ContextWindow: 8_000}}
	if got := d.imageInput(windowOnly, codex, adapter, "gpt-5.5"); got != harness.ImageInputYes {
		t.Fatalf("unrelated override = %v, want the catalog's yes", got)
	}
	// The other fields resolve the same way; nothing reads them yet.
	got := d.modelCaps(windowOnly, codex, adapter, "gpt-5.5", modelcaps.FieldContextWindow|modelcaps.FieldImageCost)
	if got.ContextWindow != 8_000 || got.ImageCost.Kind != modelcaps.ImageCostPatch32 || got.ImageInput != modelcaps.Unknown {
		t.Fatalf("modelCaps = %+v", got)
	}
}

// Deps.ImageInput is a layer like the others: what it does not know the
// layers below decide.
func TestImageInputHookUnknownFallsThrough(t *testing.T) {
	d := &Deps{ImageInput: func(accounts.Account, string, string) harness.ImageInputSupport { return harness.ImageInputUnknown }}
	if got := d.imageInput(Request{}, accounts.Account{Brand: "claude"}, "anthropic-messages", "claude-opus-5-5"); got != harness.ImageInputYes {
		t.Fatalf("= %v, want the table's yes", got)
	}
}

// Build hands the override's window to the loop. Here /api/show is not
// answered, so the Ollama adapter's num_ctx is the fallback, a guess, and
// its window unknown (K1): only an override compacts before the request.
func TestModelCapsContextWindowReachesTheLoop(t *testing.T) {
	for _, tc := range []struct {
		window   int
		compacts bool
	}{{0, false}, {9_000, true}} {
		srv := fakeOllama(t, "tamam")
		account := ollamaAccount("ollama-1")
		account.BaseURL = srv.URL
		d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("hera", "ollama")})
		b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), SkipInstructionFiles: true,
			ModelCaps: modelcaps.Caps{ContextWindow: tc.window}})
		if err != nil {
			t.Fatal(err)
		}
		compacted := false
		if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "devam", Messages: compactConversation()},
			func(ev router.StreamEvent) { compacted = compacted || ev.Type == "compact" }); err != nil {
			t.Fatal(err)
		}
		if compacted != tc.compacts {
			t.Fatalf("window %d: compacted = %v, want %v", tc.window, compacted, tc.compacts)
		}
	}
}
