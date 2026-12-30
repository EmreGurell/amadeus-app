package modelcatalog

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amadeus/internal/boundedmap"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/localprobe"
)

// An Ollama server behind an OpenAI compatible account (K5).
//
// Ollama's /v1/models states no modalities, so an openai-compat account on an
// Ollama server knew nothing of its models' image input and never sent one
// an image. The server itself states it in /api/show (capabilities,
// "vision"), the source the native Ollama adapter already reads; what is
// needed is knowing that the endpoint is Ollama. That is asked of the
// endpoint's root (the base URL without "/v1"): GET /api/version answers
// {"version": ...} on an Ollama server only.
//
// The question is asked only of this machine and of a private network
// (MayProbeOllama): an endpoint on the public internet is never sent a
// request it was not configured for.

const (
	// ollamaProbeTimeout bounds the /api/version request: a local server
	// answers at once.
	ollamaProbeTimeout = time.Second
	// ollamaFoundTTL: how long "Ollama" is believed; another server may take
	// the port. ollamaNotFoundTTL: how long "not Ollama" is (a refusal, or a
	// server that was not up yet).
	ollamaFoundTTL    = 10 * time.Minute
	ollamaNotFoundTTL = 5 * time.Minute
	// ollamaProbeCacheSize bounds the detection cache; the oldest root goes.
	ollamaProbeCacheSize = 256
)

type ollamaProbeEntry struct {
	ok      bool
	expires time.Time
}

var (
	ollamaProbeCache = boundedmap.New[string, ollamaProbeEntry](ollamaProbeCacheSize)
	// ollamaProbeNow is the clock the detection cache reads; tests move it.
	ollamaProbeNow = time.Now
)

// MayProbeOllama reports whether endpoint may be asked if it is an Ollama
// server: its host is a loopback or private (RFC 1918, IPv6 unique local)
// address, "localhost" or a ".local" name (localprobe.IsLocalHost). Names
// are not resolved here: any other name counts as public. This is the check
// before anything is sent; the one that holds is the probe's connection
// (localprobe.Client), which goes only to a local address whatever the name
// resolves to.
func MayProbeOllama(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return localprobe.IsLocalHost(u.Hostname())
}

// ollamaRootOf is endpoint's scheme, host and path without a trailing "/v1":
// never its userinfo, query or fragment (localprobe.URL), so no credential
// in the configured URL reaches a probe. "" when endpoint is no http(s) URL.
func ollamaRootOf(endpoint string) string {
	root, err := localprobe.URL(endpoint, "")
	if err != nil {
		return ""
	}
	root = strings.TrimRight(root, "/")
	root = strings.TrimSuffix(root, "/v1")
	return strings.TrimRight(root, "/")
}

// DetectOllama reports whether the OpenAI compatible endpoint is served by an
// Ollama server, and that server's root. Only an endpoint MayProbeOllama
// allows is asked, once (see ollamaNotFoundTTL); an error is "not Ollama".
// client nil is a client of its own.
func DetectOllama(ctx context.Context, client *http.Client, endpoint string) (root string, ok bool) {
	if !MayProbeOllama(endpoint) {
		return "", false
	}
	root = ollamaRootOf(endpoint)
	if root == "" {
		return "", false
	}
	now := ollamaProbeNow()
	if e, cached := ollamaProbeCache.Get(root); cached && now.Before(e.expires) {
		return root, e.ok
	}
	ok = probeOllamaVersion(ctx, client, root)
	ttl := ollamaNotFoundTTL
	if ok {
		ttl = ollamaFoundTTL
	}
	ollamaProbeCache.Put(root, ollamaProbeEntry{ok: ok, expires: now.Add(ttl)})
	return root, ok
}

// probeOllamaVersion asks root's /api/version through a probe client
// (localprobe.Client): no redirect is followed (a 3xx is "not Ollama") and
// the connection goes only to a local address.
func probeOllamaVersion(ctx context.Context, client *http.Client, root string) bool {
	target, err := localprobe.URL(root, "/api/version")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, ollamaProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	resp, err := localprobe.Client(client).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var v struct {
		Version string `json:"version"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&v) == nil && strings.TrimSpace(v.Version) != ""
}

// OllamaAwareSource is the capability source of an OpenAI compatible
// endpoint that may be an Ollama server (MayProbeOllama): when it is
// (DetectOllama), the server's /api/show answers for image input
// (OllamaSource, cached per model); otherwise Fallback, the endpoint's own
// model list, answers as before. Provides is Fallback's: the fields only the
// list could state stay unknown on an Ollama server, as they were (its list
// states none of them).
//
// On an Ollama server the answer settles OllamaSettled (fix 4): the embedded
// table describes the vendors' models, and a local model that carries one of
// their names ("gpt-4o") is not that model, nor is it served with that
// window. Image input is then what /api/show states or unknown (an error, an
// answer without capabilities), the window unknown: Ollama states the longest
// context a model supports, not the one it loads it with.
type OllamaAwareSource struct {
	Endpoint string
	// Client nil: the probes' own (localprobe.Client on
	// http.DefaultClient).
	Client   *http.Client
	Fallback modelcaps.Source
}

// OllamaSettled is what an OpenAI compatible endpoint found to be an Ollama
// server settles against the embedded table (OllamaAwareSource).
const OllamaSettled = modelcaps.FieldContextWindow | modelcaps.FieldImageInput

func (s OllamaAwareSource) Provides() modelcaps.Field { return s.Fallback.Provides() }

func (s OllamaAwareSource) Capabilities(ctx context.Context, model string) (modelcaps.Caps, error) {
	caps, _, err := s.CapabilitiesSettled(ctx, model)
	return caps, err
}

// CapabilitiesSettled implements modelcaps.SettlingSource.
func (s OllamaAwareSource) CapabilitiesSettled(ctx context.Context, model string) (modelcaps.Caps, modelcaps.Field, error) {
	if root, ok := DetectOllama(ctx, s.Client, s.Endpoint); ok {
		caps, err := OllamaSource{BaseURL: root, Client: s.Client, Detected: true}.Capabilities(ctx, model)
		return caps, OllamaSettled, err
	}
	caps, err := s.Fallback.Capabilities(ctx, model)
	return caps, 0, err
}

// OllamaLoadedContext is the context window (tokens) the Ollama server behind
// an OpenAI compatible endpoint has model loaded with (GET /api/ps); 0 when the
// endpoint is not one, the model is not loaded or the server does not say
// (older versions). Asked under the same guards as DetectOllama.
func OllamaLoadedContext(ctx context.Context, client *http.Client, endpoint, model string) int {
	root, ok := DetectOllama(ctx, client, endpoint)
	if !ok {
		return 0
	}
	target, err := localprobe.URL(root, "/api/ps")
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, ollamaProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0
	}
	resp, err := localprobe.Client(client).Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ps) != nil {
		return 0
	}
	// "qwen3" is served as "qwen3:latest".
	tagged := func(name string) string {
		if strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
			return name
		}
		return name + ":latest"
	}
	for _, m := range ps.Models {
		if tagged(m.Name) == tagged(model) || tagged(m.Model) == tagged(model) {
			return max(m.ContextLength, 0)
		}
	}
	return 0
}
