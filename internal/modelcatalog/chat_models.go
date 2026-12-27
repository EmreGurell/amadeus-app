package modelcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/openaicompat/preset"
)

// The model list of a Chat Completions endpoint (GET <base>/models, H3.1b).
// The standard answer is ids only; several providers add what their models
// take, each under its own names. All the names are read wherever they come
// from, so nothing here depends on which provider answered; a field nobody
// sent stays unknown. Field names, from the providers' documentation (web,
// read 2026-11-24):
//
//   - OpenRouter (openrouter.ai/docs/guides/overview/models, checked against
//     the public list): context_length, top_provider.context_length,
//     top_provider.max_completion_tokens, architecture.input_modalities,
//     supported_parameters ("tools", "reasoning", the older
//     "include_reasoning"), reasoning.supported_efforts,
//     reasoning.default_effort.
//   - DeepSeek (api-docs.deepseek.com/api/list-models): context_window,
//     max_output_tokens, input_modalities, effort.supported_levels,
//     effort.default_level.
//   - Moonshot (platform.kimi.ai/docs/api/list-models): context_length,
//     supports_image_in, supports_reasoning.
//   - LM Studio documents no fields on this endpoint, OpenAI and Ollama none
//     about capabilities.

const (
	chatModelsTimeout = 5 * time.Second
	// chatModelsMaxBytes: OpenRouter's list alone is close to a megabyte.
	chatModelsMaxBytes = 16 << 20
)

// ChatModel is one entry of the list.
type ChatModel struct {
	ID string
	// Label is the provider's display name, the id when it has none.
	Label string
	Caps  modelcaps.Caps
}

// ChatModelList reads one account's list. Client nil is http.DefaultClient.
type ChatModelList struct {
	// BaseURL is the API root, without "/models".
	BaseURL string
	// AccountID keeps two accounts' answers apart in the cache.
	AccountID string
	// Key is the API key, read only when the list is fetched; nil or "" sends
	// none.
	Key    func() (string, error)
	Client *http.Client
}

// ErrChatModelsKey: the account's API key could not be read.
var ErrChatModelsKey = errors.New("API anahtarı okunamadı")

// ChatModelsHTTPError is the endpoint's answer when it was not 200.
type ChatModelsHTTPError struct{ Status int }

func (e *ChatModelsHTTPError) Error() string {
	return fmt.Sprintf("model listesi alınamadı: HTTP %d", e.Status)
}

// ChatModelListFor is the list of account's own endpoint; ok is false for an
// account no OpenAI compatible preset serves.
func ChatModelListFor(account accounts.Account, secretsDir string) (list ChatModelList, ok bool) {
	p, ok := preset.Named(account.Brand)
	if !ok || p.Endpoint(account.BaseURL) == "" {
		return ChatModelList{}, false
	}
	return ChatModelList{
		BaseURL:   p.Endpoint(account.BaseURL),
		AccountID: account.ID,
		Key: func() (string, error) {
			if account.EffectiveAuth() != accounts.AuthAPIKey {
				return "", nil
			}
			return account.LoadSecret(secretsDir)
		},
	}, true
}

// listChat is List for an OpenAI compatible account. A model's reasoning
// efforts are listed only when efforts reaches the request (the preset has
// an EffortStyle, H3.6d), and only the levels a turn would be let through
// with (modelcaps.Reasoning.Offered, what engine.Deps.CheckEffort accepts):
// a list said to be "every level" offers none.
func (c *Catalog) listChat(ctx context.Context, list ChatModelList, efforts bool) ([]Model, error) {
	list.Client = c.httpClient
	found, err := list.Cached(ctx)
	if err != nil {
		return nil, err
	}
	models := make([]Model, 0, len(found))
	for _, m := range found {
		model := Model{
			ID: m.ID, Label: m.Label, ImageInput: supportPtr(m.Caps.ImageInput), ContextWindow: m.Caps.ContextWindow,
		}
		if efforts {
			model.ReasoningEfforts = m.Caps.Reasoning.Offered()
			model.DefaultReasoningEffort = m.Caps.Reasoning.OfferedDefault()
		}
		models = append(models, model)
	}
	return models, nil
}

func supportPtr(s modelcaps.Support) *bool {
	if s == modelcaps.Unknown {
		return nil
	}
	v := s == modelcaps.Yes
	return &v
}

type chatModelsKey struct{ baseURL, accountID string }

type chatModelsEntry struct {
	models  []ChatModel
	expires time.Time
}

var (
	chatModelsMu    sync.Mutex
	chatModelsCache = map[chatModelsKey]chatModelsEntry{}
)

// Cached is Fetch with a successful answer reused for CacheTTL. An error is
// never cached. The result is shared: callers must not change it.
func (l ChatModelList) Cached(ctx context.Context) ([]ChatModel, error) {
	key := chatModelsKey{l.BaseURL, l.AccountID}
	chatModelsMu.Lock()
	e, ok := chatModelsCache[key]
	chatModelsMu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.models, nil
	}
	models, err := l.Fetch(ctx)
	if err != nil {
		return nil, err
	}
	chatModelsMu.Lock()
	chatModelsCache[key] = chatModelsEntry{models: models, expires: time.Now().Add(CacheTTL)}
	chatModelsMu.Unlock()
	return models, nil
}

// Fetch asks the endpoint, every time. Its errors carry no response text and
// no key.
func (l ChatModelList) Fetch(ctx context.Context) ([]ChatModel, error) {
	ctx, cancel := context.WithTimeout(ctx, chatModelsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(l.BaseURL, "/")+"/models", nil)
	if err != nil {
		return nil, errors.New("model listesi isteği hazırlanamadı")
	}
	if l.Key != nil {
		key, err := l.Key()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrChatModelsKey, err)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	client := l.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("model listesi alınamadı: %w", harness.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &ChatModelsHTTPError{Status: resp.StatusCode}
	}
	var body struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, chatModelsMaxBytes)).Decode(&body); err != nil || body.Data == nil {
		return nil, errors.New("model listesi çözümlenemedi")
	}
	models := make([]ChatModel, 0, len(body.Data))
	for _, raw := range body.Data {
		if m, ok := parseChatModel(raw); ok {
			models = append(models, m)
		}
	}
	return models, nil
}

type chatModelEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`

	ContextLength   int      `json:"context_length"`
	ContextWindow   int      `json:"context_window"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	InputModalities []string `json:"input_modalities"`
	Architecture    struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	TopProvider struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	SupportedParameters []string `json:"supported_parameters"`
	SupportsImageIn     *bool    `json:"supports_image_in"`
	SupportsReasoning   *bool    `json:"supports_reasoning"`
	Reasoning           struct {
		Efforts []string `json:"supported_efforts"`
		Default string   `json:"default_effort"`
	} `json:"reasoning"`
	Effort struct {
		Levels  []string `json:"supported_levels"`
		Default string   `json:"default_level"`
	} `json:"effort"`
}

// parseChatModel reads one entry; an entry whose extra fields have another
// shape than documented still counts, by its id alone.
func parseChatModel(raw json.RawMessage) (ChatModel, bool) {
	var e chatModelEntry
	if json.Unmarshal(raw, &e) != nil {
		var id struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &id) != nil {
			return ChatModel{}, false
		}
		e = chatModelEntry{ID: id.ID}
	}
	if e.ID == "" {
		return ChatModel{}, false
	}
	m := ChatModel{ID: e.ID, Label: e.Name, Caps: e.caps()}
	if m.Label == "" {
		m.Label = e.ID
	}
	return m, true
}

func (e chatModelEntry) caps() modelcaps.Caps {
	var c modelcaps.Caps
	// The serving provider may allow less than the model: the smallest stated
	// window is the one a request has to fit.
	for _, n := range []int{e.ContextLength, e.ContextWindow, e.TopProvider.ContextLength} {
		if n > 0 && (c.ContextWindow == 0 || n < c.ContextWindow) {
			c.ContextWindow = n
		}
	}
	// The same for the output limit.
	for _, n := range []int{e.MaxOutputTokens, e.TopProvider.MaxCompletionTokens} {
		if n > 0 && (c.MaxOutput == 0 || n < c.MaxOutput) {
			c.MaxOutput = n
		}
	}

	modalities := e.Architecture.InputModalities
	if modalities == nil {
		modalities = e.InputModalities
	}
	switch {
	case modalities != nil:
		c.ImageInput = modelcaps.SupportOf(slices.Contains(modalities, "image"))
	case e.SupportsImageIn != nil:
		c.ImageInput = modelcaps.SupportOf(*e.SupportsImageIn)
	}
	if e.SupportedParameters != nil {
		c.Tools = modelcaps.SupportOf(slices.Contains(e.SupportedParameters, "tools"))
	}

	switch {
	case e.Reasoning.Efforts != nil || e.Reasoning.Default != "":
		c.Reasoning = modelcaps.Reasoning{Efforts: e.Reasoning.Efforts, Default: e.Reasoning.Default}
	case e.Effort.Levels != nil || e.Effort.Default != "":
		c.Reasoning = modelcaps.Reasoning{Efforts: e.Effort.Levels, Default: e.Effort.Default}
	case e.SupportsReasoning != nil && !*e.SupportsReasoning,
		e.SupportedParameters != nil && !slices.Contains(e.SupportedParameters, "reasoning") &&
			!slices.Contains(e.SupportedParameters, "include_reasoning"):
		// Known to take no effort, which is not "unknown". A model that lists
		// only the older include_reasoning does reason; whether it takes an
		// effort is not said.
		c.Reasoning = modelcaps.Reasoning{Efforts: []string{}}
	}
	return c
}

// ChatModelsSource is the live capability source of the OpenAI compatible
// adapter: what the endpoint's own list says about a model. A model that is
// not on it, or an endpoint without one, is unknown here and the embedded
// table decides.
type ChatModelsSource struct{ List ChatModelList }

func (ChatModelsSource) Provides() modelcaps.Field {
	return modelcaps.FieldContextWindow | modelcaps.FieldMaxOutput | modelcaps.FieldImageInput |
		modelcaps.FieldTools | modelcaps.FieldReasoning
}

func (s ChatModelsSource) Capabilities(ctx context.Context, model string) (modelcaps.Caps, error) {
	models, err := s.List.Cached(ctx)
	if err != nil {
		return modelcaps.Caps{}, fmt.Errorf("modelin yetenekleri okunamadı, bilinmiyor sayılıyor: %w", err)
	}
	for _, m := range models {
		if m.ID == model {
			return m.Caps, nil
		}
	}
	return modelcaps.Caps{}, nil
}

// resetChatModelsCache is for tests.
func resetChatModelsCache() {
	chatModelsMu.Lock()
	chatModelsCache = map[chatModelsKey]chatModelsEntry{}
	chatModelsMu.Unlock()
}
