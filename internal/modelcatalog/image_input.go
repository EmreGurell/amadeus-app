package modelcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/boundedmap"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/localprobe"
)

// Image input (H2.9a-2): whether a model takes images. The native loop gives
// a model an image only when this says yes; an unknown model is treated as
// not seeing, because an image sent to a text-only model fails the request
// (or is silently ignored while the model answers as if it had seen it).
//
// The catalog itself is not a hand-kept list (Claude's comes from the
// Models API, Codex's from `codex debug models`, Ollama's from the local
// server), so the knowledge comes from three places:
//
//   - Codex: the catalog entry's own input_modalities when it has one
//     (codexModelEntry; the Codex CLI's model list carries it).
//   - Claude and OpenAI model names: the embedded model table
//     (harness/modelcaps), from the vendors' documentation.
//   - Ollama: the server's /api/show capabilities ("vision"), per model
//     (OllamaImageInput).
//
// The order they are asked in is modelcaps.Resolver's; capability_source.go
// makes the live ones its sources.

// KnownImageInput reports whether model is known to take image input from
// its name alone. false means unknown, not "known not to": for an Ollama
// model ask OllamaImageInput, for a Codex model the catalog
// (Catalog.ImageInput).
func KnownImageInput(model string) bool {
	return modelcaps.Lookup(modelcaps.Query{Model: model}).ImageInput == modelcaps.Yes
}

// ImageInput is what the catalog itself states about model's image input
// for account: non-nil only when the provider's own list says so. Only a
// list whose entries state it themselves is asked (listers: Codex's carries
// input_modalities, codexImageInput); Claude's list is the name table again,
// and an Ollama model is asked directly (CachedOllamaImageInput). The
// registry gives this source to the adapter whose list that is (H3.1d). Uses
// List, so the answer is cached for CacheTTL; a list that cannot be read is
// nil (unknown).
func (c *Catalog) ImageInput(ctx context.Context, account accounts.Account, model string) *bool {
	if c == nil || !listStatesImageInput(account) || strings.TrimSpace(model) == "" {
		return nil
	}
	models, err := c.List(ctx, account)
	if err != nil {
		return nil
	}
	for _, m := range models {
		if m.ID == model {
			return m.ImageInput
		}
	}
	return nil
}

// CapabilityVision is the Ollama /api/show capability of a model that takes
// images.
const CapabilityVision = "vision"

func hasVision(capabilities []string) bool {
	for _, c := range capabilities {
		if c == CapabilityVision {
			return true
		}
	}
	return false
}

// ollamaImageInputTTL: how long a confirmed /api/show answer is reused. The
// native engine asks once per turn; a model's capabilities change only when
// it is pulled again.
const ollamaImageInputTTL = 10 * time.Minute

type ollamaImageInputEntry struct {
	vision  bool
	expires time.Time
}

// ollamaImageInputKey is a cache key. detected tells whose question it
// answered: a detected server's answer (the local-address restriction held)
// does not answer for a native account's, nor the reverse.
type ollamaImageInputKey struct {
	baseURL, model string
	detected       bool
}

// ollamaImageInputCacheSize bounds the cache; the oldest entry goes.
const ollamaImageInputCacheSize = 256

var ollamaImageInputCache = boundedmap.New[ollamaImageInputKey, ollamaImageInputEntry](ollamaImageInputCacheSize)

// OllamaImageInput asks the native Ollama account's own server at baseURL
// (OllamaBaseURL when empty) whether model has the "vision" capability, every
// time. The attachment capability endpoint uses it as is: right after a pull
// it must see the new model. The host is one the user named as Ollama, and
// chat requests already go there, so it is asked at any address, through
// client (nil is http.DefaultClient) without following a redirect. For a
// server not known to be Ollama (an OpenAI compatible endpoint) the question
// is asked by OllamaAwareSource, which keeps to local addresses.
func OllamaImageInput(ctx context.Context, client *http.Client, baseURL, model string) (bool, error) {
	return ollamaImageInput(ctx, client, baseURL, model, false)
}

func ollamaImageInput(ctx context.Context, client *http.Client, baseURL, model string, detected bool) (bool, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = OllamaBaseURL
	}
	return requestOllamaVision(ctx, client, strings.TrimRight(baseURL, "/"), model, detected)
}

// CachedOllamaImageInput is OllamaImageInput with a successful answer reused
// for ollamaImageInputTTL, for the native engine, which asks on every turn.
// An error is never cached.
func CachedOllamaImageInput(ctx context.Context, client *http.Client, baseURL, model string) (bool, error) {
	return cachedOllamaImageInput(ctx, client, baseURL, model, false)
}

func cachedOllamaImageInput(ctx context.Context, client *http.Client, baseURL, model string, detected bool) (bool, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = OllamaBaseURL
	}
	key := ollamaImageInputKey{baseURL: strings.TrimRight(baseURL, "/"), model: model, detected: detected}
	if e, ok := ollamaImageInputCache.Get(key); ok {
		if time.Now().Before(e.expires) {
			return e.vision, nil
		}
		ollamaImageInputCache.Delete(key)
	}
	vision, err := ollamaImageInput(ctx, client, baseURL, model, detected)
	if err != nil {
		return false, err
	}
	ollamaImageInputCache.Put(key, ollamaImageInputEntry{vision: vision, expires: time.Now().Add(ollamaImageInputTTL)})
	return vision, nil
}

// requestOllamaVision asks /api/show; no redirect is followed (a 3xx cannot
// be read) and no credential in baseURL goes with it. The request carries no
// credential header of its own.
//
// detected: the server is not known to be Ollama (an OpenAI compatible
// account found to be one), so it goes through localprobe.Client, whose
// connection is made only to a local address. Not detected: a native Ollama
// account's own host, through localprobe.ConfiguredClient, the account's
// transport as it is.
//
// An answer without a capabilities field (an Ollama older than the field) is
// an error, unknown: it says nothing about images.
func requestOllamaVision(ctx context.Context, client *http.Client, baseURL, model string, detected bool) (bool, error) {
	requestBody, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return false, fmt.Errorf("Ollama model bilgisi hazırlanamadı: %w", err)
	}
	target, err := localprobe.URL(baseURL, "/api/show")
	if err != nil {
		return false, fmt.Errorf("Ollama model bilgisi alınamadı: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(requestBody))
	if err != nil {
		return false, fmt.Errorf("Ollama model bilgisi alınamadı: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	probe := localprobe.ConfiguredClient
	if detected {
		probe = localprobe.Client
	}
	resp, err := probe(client).Do(req)
	if err != nil {
		return false, fmt.Errorf("Ollama model yetenekleri doğrulanamadı (%s): %w", model, harness.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("Ollama model yetenekleri doğrulanamadı (%s): HTTP %d", model, resp.StatusCode)
	}
	var result struct {
		Capabilities *[]string `json:"capabilities"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return false, fmt.Errorf("Ollama model yetenekleri okunamadı (%s): %w", model, err)
	}
	if result.Capabilities == nil {
		return false, fmt.Errorf("Ollama model yetenekleri bildirilmedi (%s): sunucu capabilities alanını vermiyor", model)
	}
	return hasVision(*result.Capabilities), nil
}

// resetOllamaImageInputCache is for tests.
func resetOllamaImageInputCache() {
	ollamaImageInputCache = boundedmap.New[ollamaImageInputKey, ollamaImageInputEntry](ollamaImageInputCacheSize)
}
