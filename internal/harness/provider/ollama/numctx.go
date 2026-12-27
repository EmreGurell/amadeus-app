package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/boundedmap"
	"amadeus/internal/localprobe"
)

// The context length a request asks the server to load the model with (K1).
//
// Ollama loads a model with the num_ctx of the request, else of the Modelfile,
// else its own default, which depends on the machine's VRAM and is 4096 below
// 24 GiB. A tool-carrying request does not fit in 4096: the server refused
// the first turn with HTTP 400 ("the prompt is longer than the context
// length", live-h2-9 Bulgu 1). So every request now carries num_ctx.
//
// The value is fixed per server, model and setting, never derived from the
// request's size: Ollama reloads the model whenever num_ctx changes, so two
// turns of one conversation (and its compaction summary) must ask the same.
// Within a conversation it is fixed outright on its first request
// (SessionNumCtx): a /api/show that fails and later answers, or a setting
// changed meanwhile, does not move it.
//
// /api/show goes to the account's own host, as the chat requests do, through
// localprobe.ConfiguredClient (no redirect, no credentials from the URL),
// while the chat requests keep the Provider's own client.
const (
	// MinNumCtx is the smallest num_ctx a setting may name; below it not even
	// the tool definitions fit.
	MinNumCtx = 2048
	// AutoNumCtxCap bounds the automatic value: a model that supports 128k
	// still gets 32k unless the user asks for more (the KV cache grows with
	// num_ctx). The same figure is Ollama's own default for 24-47 GiB VRAM.
	AutoNumCtxCap = 32_768
	// FallbackNumCtx is sent when the model's own length cannot be read.
	// Amadeus's own first turn (system prompt and tools) does not fit 8192
	// (measured, K1).
	FallbackNumCtx = 16_384
)

const (
	// showTimeout bounds the /api/show request made before a turn.
	showTimeout = 3 * time.Second
	// lengthCacheSize bounds the model length cache; the oldest goes.
	lengthCacheSize = 256
	// sessionPinSize bounds the sessions whose num_ctx is kept
	// (SessionNumCtx); the oldest goes, and a session dropped decides again
	// on its next turn.
	sessionPinSize = 1024
)

// ValidNumCtx checks a num_ctx setting: 0 is automatic, anything else must be
// at least MinNumCtx. An upper bound is not checked here (the model's length
// is not known yet); EffectiveNumCtx cuts a larger setting to it.
func ValidNumCtx(n int) error {
	if n == 0 || n >= MinNumCtx {
		return nil
	}
	return fmt.Errorf("ollama num_ctx %d geçersiz: 0 (otomatik) ya da en az %d olmalı", n, MinNumCtx)
}

// EffectiveNumCtx is the num_ctx requests for model on the server at baseURL
// carry (OllamaBaseURL when empty), with setting the user's (0: automatic):
//
//   - a setting, cut to the model's own context length when that is known;
//   - else min(the model's context length, AutoNumCtxCap);
//   - else, when /api/show cannot be read, FallbackNumCtx.
//
// The model's length is cached per server and model once read (at most
// lengthCacheSize of them); a failed read is not cached. Within a session
// the value is fixed by SessionNumCtx, failed read included. client nil is
// http.DefaultClient; /api/show goes out through localprobe.ConfiguredClient on it.
func EffectiveNumCtx(ctx context.Context, client *http.Client, baseURL, model string, setting int) int {
	n, _ := LoadedNumCtx(ctx, client, baseURL, model, setting)
	return n
}

// LoadedNumCtx is EffectiveNumCtx and whether it is known rather than the
// fallback: with neither a setting nor the model's length, FallbackNumCtx is
// sent but is a guess, and a guess is not a context window
// (harness.ContextWindower: 0 is unknown). A failed /api/show usually means
// the model is missing or the server is failing, and the chat request's own
// error then says so; compacting against a guessed window would hide that
// behind "the context is full".
func LoadedNumCtx(ctx context.Context, client *http.Client, baseURL, model string, setting int) (n int, known bool) {
	length := modelContextLength(ctx, client, baseURL, model)
	if setting > 0 {
		if length > 0 && setting > length {
			return length, true
		}
		return setting, true
	}
	if length > 0 {
		return min(length, AutoNumCtxCap), true
	}
	return FallbackNumCtx, false
}

// SessionNumCtx is LoadedNumCtx fixed for session (fix 3): the first answer
// for the session, model and server holds for the session's lifetime, the
// fallback (unknown window) included and whatever setting is passed later,
// so a conversation's turns and its compaction summaries never ask the
// server for another length (Ollama reloads the model when it changes) and
// its compaction threshold never moves. A changed setting reaches new
// sessions. Kept in memory (at most sessionPinSize sessions, the oldest
// dropped): a restarted gateway decides again. session "" fixes nothing.
func SessionNumCtx(ctx context.Context, client *http.Client, session, baseURL, model string, setting int) (n int, known bool) {
	if session == "" {
		return LoadedNumCtx(ctx, client, baseURL, model, setting)
	}
	key := pinKey{session: session, baseURL: normalBaseURL(baseURL), model: model}
	if v, ok := sessionPins.Get(key); ok {
		return v.n, v.known
	}
	n, known = LoadedNumCtx(ctx, client, baseURL, model, setting)
	v := sessionPins.PutIfAbsent(key, pinned{n: n, known: known})
	return v.n, v.known
}

type pinKey struct{ session, baseURL, model string }

type pinned struct {
	n     int
	known bool
}

type lengthKey struct{ baseURL, model string }

var (
	lengthCache = boundedmap.New[lengthKey, int](lengthCacheSize)
	sessionPins = boundedmap.New[pinKey, pinned](sessionPinSize)
)

func normalBaseURL(baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return DefaultBaseURL
	}
	return baseURL
}

// modelContextLength is the model's context length as /api/show's model_info
// states it; 0 when it cannot be read.
func modelContextLength(ctx context.Context, client *http.Client, baseURL, model string) int {
	baseURL = normalBaseURL(baseURL)
	key := lengthKey{baseURL, model}
	if n, ok := lengthCache.Get(key); ok {
		return n
	}
	return requestShow(ctx, client, baseURL, model).length
}

// requestShow is the model as its server describes it now, remembered: the
// length for good, what it can do for capabilityTTL (a model pulled again may
// have learnt something).
func requestShow(ctx context.Context, client *http.Client, baseURL, model string) shownModel {
	shown := readShow(ctx, client, baseURL, model)
	key := lengthKey{baseURL, model}
	if shown.length > 0 {
		lengthCache.Put(key, shown.length)
	}
	ttl := capabilityTTL
	if !shown.read {
		ttl = capabilityRetry
	}
	capabilityCache.Put(key, shownCapabilities{names: shown.capabilities, expires: time.Now().Add(ttl)})
	return shown
}

// shownModel is what a turn needs of /api/show; the zero value is an answer
// that could not be read. capabilities is nil when the server states none.
type shownModel struct {
	read         bool
	length       int
	capabilities []string
}

// readShow asks /api/show of the account's own host, the one the
// user named as Ollama and the chat requests go to, so any address (the
// local-address restriction is for detection only). It goes through
// localprobe.ConfiguredClient on client (the chat requests keep theirs as it
// is): the same transport, but no redirect is followed (a 3xx cannot be read)
// and no credential in baseURL goes with it. The request carries no
// credential header of its own.
func readShow(ctx context.Context, client *http.Client, baseURL, model string) shownModel {
	target, err := localprobe.URL(baseURL, "/api/show")
	if err != nil {
		return shownModel{}
	}
	body, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return shownModel{}
	}
	ctx, cancel := context.WithTimeout(ctx, showTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return shownModel{}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := localprobe.ConfiguredClient(client).Do(req)
	if err != nil {
		return shownModel{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return shownModel{}
	}
	var show struct {
		ModelInfo    map[string]json.RawMessage `json:"model_info"`
		Capabilities []string                   `json:"capabilities"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&show) != nil {
		return shownModel{}
	}
	return shownModel{read: true, length: contextLengthOf(show.ModelInfo), capabilities: show.Capabilities}
}

// contextLengthOf reads "<architecture>.context_length" from model_info, the
// architecture named by "general.architecture"; without that name, the
// smallest "*.context_length" present.
func contextLengthOf(info map[string]json.RawMessage) int {
	var arch string
	if raw, ok := info["general.architecture"]; ok {
		_ = json.Unmarshal(raw, &arch)
	}
	if arch != "" {
		if n := positiveInt(info[arch+".context_length"]); n > 0 {
			return n
		}
	}
	best := 0
	for k, raw := range info {
		if !strings.HasSuffix(k, ".context_length") {
			continue
		}
		if n := positiveInt(raw); n > 0 && (best == 0 || n < best) {
			best = n
		}
	}
	return best
}

func positiveInt(raw json.RawMessage) int {
	var f float64
	if len(raw) == 0 || json.Unmarshal(raw, &f) != nil || f <= 0 || f > 1<<31 {
		return 0
	}
	return int(f)
}
