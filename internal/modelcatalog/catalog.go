package modelcatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agyacp"
	"amadeus/internal/envfilter"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/openaicompat/preset"
)

const (
	CacheTTL             = 10 * time.Minute
	codexTimeout         = 15 * time.Second
	claudeTimeout        = 10 * time.Second
	codexExecutable      = "codex"
	claudeModelsEndpoint = "/v1/models"
	maxResponseBytes     = 2 << 20
	keychainService      = "Claude Code-credentials"
)

var codexEnvironmentAllowlist = envfilter.BaseNames()

var (
	ErrClaudeLoginRequired = errors.New("claude account login required")
	ErrUnsupportedPlatform = errors.New("claude keychain is only available on macOS")
	ErrUnsupportedBrand    = errors.New("model catalog has no source for this brand")
	errCodexCatalogParse   = errors.New("codex model kataloğu ayrıştırılamadı")
)

type Model struct {
	ID                     string   `json:"id"`
	Label                  string   `json:"label"`
	ReasoningEfforts       []string `json:"reasoning_efforts,omitempty"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort"`
	FastSupported          bool     `json:"fast_supported"`
	FastDescription        string   `json:"fast_description,omitempty"`
	Capabilities           []string `json:"capabilities,omitempty"`
	// ImageInput says the model takes images (H2.9a-2, image_input.go):
	// true when known to, false when the source says it does not, nil when
	// unknown. Kept apart from Capabilities, whose presence the desktop
	// reads as Ollama's authoritative list.
	ImageInput *bool `json:"image_input,omitempty"`
	// ContextWindow is what an OpenAI compatible provider's own list states;
	// 0 when it states none, and for the other brands.
	ContextWindow int `json:"context_window,omitempty"`
}

func (m Model) MarshalJSON() ([]byte, error) {
	type wireModel Model
	if m.Capabilities == nil {
		return json.Marshal(wireModel(m))
	}
	// An explicit empty capability list is authoritative. Keep it distinct
	// from the absent field older catalogs use for a name-based estimate.
	return json.Marshal(struct {
		wireModel
		Capabilities []string `json:"capabilities"`
	}{wireModel: wireModel(m), Capabilities: m.Capabilities})
}

type codexReasoningLevel struct {
	Effort string `json:"effort"`
}

type codexServiceTier struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

type codexModelEntry struct {
	Slug                     string                `json:"slug"`
	DisplayName              string                `json:"display_name"`
	Visibility               string                `json:"visibility"`
	SupportedReasoningLevels []codexReasoningLevel `json:"supported_reasoning_levels"`
	DefaultReasoningLevel    string                `json:"default_reasoning_level"`
	ServiceTiers             []codexServiceTier    `json:"service_tiers"`
	// InputModalities is the Codex model list's own statement ("text",
	// "image"); absent on older lists.
	InputModalities *[]string `json:"input_modalities"`
}

type ExecFunc func(context.Context, string, []string, []string) ([]byte, error)
type KeychainReader func(context.Context, string) (string, error)
type ConfigDirResolver func(accounts.Account) (accounts.ConfigDir, error)

type Dependencies struct {
	LookPath         func(string) (string, error)
	Exec             ExecFunc
	HTTPClient       *http.Client
	AnthropicURL     string
	ReadKeychain     KeychainReader
	ResolveConfigDir ConfigDirResolver
	ConfigBaseDir    string
	// SecretsDir is where an account's secret_ref names a file; it holds the
	// keys of the OpenAI compatible accounts.
	SecretsDir string
	Now        func() time.Time
}

type cacheEntry struct {
	models    []Model
	expiresAt time.Time
}

type cacheKey struct {
	brand     string
	accountID string
}

type Catalog struct {
	lookPath         func(string) (string, error)
	exec             ExecFunc
	httpClient       *http.Client
	anthropicURL     string
	keychain         KeychainReader
	fileLogin        bool // the CLI has no keychain here: readClaudeFile
	resolveConfigDir ConfigDirResolver
	secretsDir       string
	now              func() time.Time

	mu                      sync.Mutex
	cache                   map[cacheKey]cacheEntry
	ollamaCapabilitiesCache map[ollamaModelKey]ollamaCapabilitiesEntry
	ollamaShowSlots         chan struct{}
}

func New(deps Dependencies) *Catalog {
	if deps.ConfigBaseDir == "" {
		deps.ConfigBaseDir = accounts.DefaultConfigBaseDir
	}
	if deps.ResolveConfigDir == nil {
		baseDir := deps.ConfigBaseDir
		deps.ResolveConfigDir = func(account accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ResolveConfigDir(baseDir, account)
		}
	}
	if deps.LookPath == nil {
		deps.LookPath = exec.LookPath
	}
	if deps.Exec == nil {
		deps.Exec = runCommand
	}
	if deps.HTTPClient == nil {
		deps.HTTPClient = &http.Client{}
	}
	if deps.AnthropicURL == "" {
		deps.AnthropicURL = "https://api.anthropic.com"
	}
	fileLogin := deps.ReadKeychain == nil && runtime.GOOS != "darwin"
	if deps.ReadKeychain == nil {
		deps.ReadKeychain = readClaudeKeychain
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Catalog{
		lookPath: deps.LookPath, exec: deps.Exec, httpClient: deps.HTTPClient,
		anthropicURL: strings.TrimRight(deps.AnthropicURL, "/"),
		keychain:     deps.ReadKeychain, resolveConfigDir: deps.ResolveConfigDir,
		fileLogin: fileLogin, secretsDir: deps.SecretsDir,
		now: deps.Now, cache: make(map[cacheKey]cacheEntry),
		ollamaCapabilitiesCache: make(map[ollamaModelKey]ollamaCapabilitiesEntry),
		ollamaShowSlots:         make(chan struct{}, ollamaCapabilitiesParallelism),
	}
}

func (c *Catalog) List(ctx context.Context, account accounts.Account) ([]Model, error) {
	// The local inventory is cheap to read and may change between polls.
	if account.Brand == "ollama" {
		return c.listOllama(ctx, account)
	}
	// Cached by the list itself, which the engine's capability source shares
	// and which follows a changed base URL.
	if list, ok := ChatModelListFor(account, c.secretsDir); ok {
		p, _ := preset.Named(account.Brand)
		return c.listChat(ctx, list, p.EffortStyle != preset.EffortNone)
	}
	key := cacheKey{brand: account.Brand, accountID: account.ID}
	if models, ok := c.cached(key); ok {
		return models, nil
	}
	models, err := c.fetch(ctx, account)
	if err != nil {
		return nil, err
	}
	c.store(key, models)
	return cloneModels(models), nil
}

func (c *Catalog) cached(key cacheKey) ([]Model, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.cache[key]
	if !ok || !c.now().Before(entry.expiresAt) {
		delete(c.cache, key)
		return nil, false
	}
	return cloneModels(entry.models), true
}

// InvalidateBrand drops every cached list of a brand, so a CLI that was just
// updated shows its new models without waiting out CacheTTL.
func (c *Catalog) InvalidateBrand(brand string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.cache {
		if key.brand == brand {
			delete(c.cache, key)
		}
	}
}

func (c *Catalog) store(key cacheKey, models []Model) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache[key] = cacheEntry{models: cloneModels(models), expiresAt: c.now().Add(CacheTTL)}
}

// listers is how a brand's model list is read when it is neither Ollama's nor
// an OpenAI compatible endpoint's (List). imageInput: the list's entries state
// a model's image input themselves (the Codex CLI's input_modalities,
// codexImageInput), so Catalog.ImageInput asks it; Claude's entries are the
// name table again (knownImageInputPtr), and asking would only add a request.
var listers = map[string]struct {
	list       func(*Catalog, context.Context, accounts.Account) ([]Model, error)
	imageInput bool
}{
	"codex":      {(*Catalog).listCodex, true},
	"claude":     {(*Catalog).listClaude, false},
	agyacp.Brand: {(*Catalog).listAntigravity, true},
}

func (c *Catalog) fetch(ctx context.Context, account accounts.Account) ([]Model, error) {
	l, ok := listers[account.Brand]
	if !ok {
		return nil, ErrUnsupportedBrand
	}
	return l.list(c, ctx, account)
}

// listStatesImageInput reports whether account's model list states image
// input itself (listers).
func listStatesImageInput(account accounts.Account) bool {
	return listers[account.Brand].imageInput
}

func (c *Catalog) listCodex(ctx context.Context, account accounts.Account) ([]Model, error) {
	configPath, err := c.configPath(account)
	if err != nil {
		return nil, err
	}
	path, err := c.lookPath(codexExecutable)
	if err != nil {
		return nil, errors.New("codex executable is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, codexTimeout)
	defer cancel()
	output, err := c.exec(ctx, path, []string{"debug", "models"}, codexEnv(configPath))
	if err != nil {
		return nil, errors.New("codex model catalog command failed")
	}
	return parseCodexModels(output)
}

func (c *Catalog) listClaude(ctx context.Context, account accounts.Account) ([]Model, error) {
	configPath, err := c.configPath(account)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, claudeTimeout)
	defer cancel()
	token, err := c.claudeToken(ctx, configPath)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.anthropicURL+claudeModelsEndpoint, nil)
	if err != nil {
		return nil, errors.New("anthropic model catalog request failed")
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("anthropic-version", "2023-06-01")
	request.Header.Set("anthropic-beta", "oauth-2025-04-20")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, errors.New("anthropic model catalog request failed")
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return nil, ErrClaudeLoginRequired
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return nil, errors.New("anthropic model catalog request failed")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return nil, errors.New("anthropic model catalog response could not be read")
	}
	return parseClaudeModels(body)
}

func (c *Catalog) configPath(account accounts.Account) (string, error) {
	resolved, err := c.resolveConfigDir(account)
	if err != nil {
		return "", err
	}
	if resolved.Warning != "" {
		log.Print(resolved.Warning)
	}
	return resolved.Path, nil
}

func (c *Catalog) claudeToken(ctx context.Context, configPath string) (string, error) {
	read := func() (string, error) { return c.keychain(ctx, ClaudeKeychainService(configPath)) }
	if c.fileLogin {
		read = func() (string, error) { return readClaudeFile(configPath) }
	}
	token, err := read()
	if errors.Is(err, ErrUnsupportedPlatform) {
		return "", ErrUnsupportedPlatform
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}
	if err != nil || strings.TrimSpace(token) == "" {
		return "", ErrClaudeLoginRequired
	}
	return strings.TrimSpace(token), nil
}

func parseCodexModels(data []byte) ([]Model, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, errCodexCatalogParse
	}
	var entries []codexModelEntry
	switch data[0] {
	case '[':
		if err := json.Unmarshal(data, &entries); err != nil {
			return nil, errCodexCatalogParse
		}
	case '{':
		var response struct {
			Models *json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal(data, &response); err != nil || response.Models == nil {
			return nil, errCodexCatalogParse
		}
		models := bytes.TrimSpace(*response.Models)
		if len(models) == 0 || models[0] != '[' {
			return nil, errCodexCatalogParse
		}
		if err := json.Unmarshal(models, &entries); err != nil {
			return nil, errCodexCatalogParse
		}
	default:
		return nil, errCodexCatalogParse
	}
	models := make([]Model, 0, len(entries))
	for _, entry := range entries {
		if entry.Visibility != "list" || entry.Slug == "" || entry.DisplayName == "" {
			continue
		}
		fastSupported, fastDescription := codexFastTier(entry.ServiceTiers)
		models = append(models, Model{
			ID: entry.Slug, Label: entry.DisplayName,
			ReasoningEfforts:       reasoningEfforts(entry.SupportedReasoningLevels),
			DefaultReasoningEffort: entry.DefaultReasoningLevel,
			FastSupported:          fastSupported,
			FastDescription:        fastDescription,
			ImageInput:             codexImageInput(entry),
		})
	}
	return models, nil
}

func parseClaudeModels(data []byte) ([]Model, error) {
	var response struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, errors.New("anthropic model catalog response is invalid")
	}
	models := make([]Model, 0, len(response.Data))
	for _, entry := range response.Data {
		if entry.ID != "" && entry.DisplayName != "" {
			// The list is the Anthropic Models API, which states no effort
			// levels; the embedded table does.
			reasoning := modelcaps.Lookup(modelcaps.Query{Adapter: modelcaps.AnthropicMessages, Model: entry.ID}).Reasoning
			models = append(models, Model{
				ID: entry.ID, Label: entry.DisplayName,
				ReasoningEfforts:       reasoning.Efforts,
				DefaultReasoningEffort: reasoning.Default,
				FastSupported:          true,
				ImageInput:             knownImageInputPtr(entry.ID),
			})
		}
	}
	return models, nil
}

func codexFastTier(tiers []codexServiceTier) (bool, string) {
	for _, tier := range tiers {
		if tier.ID == "priority" {
			return true, tier.Description
		}
	}
	return false, ""
}

func reasoningEfforts(levels []codexReasoningLevel) []string {
	if len(levels) == 0 {
		return nil
	}
	efforts := make([]string, 0, len(levels))
	for _, level := range levels {
		if level.Effort != "" {
			efforts = append(efforts, level.Effort)
		}
	}
	return efforts
}

func codexEnv(configPath string) []string {
	if configPath == "" {
		return nil
	}
	env := make([]string, 0, len(codexEnvironmentAllowlist)+1)
	for _, name := range codexEnvironmentAllowlist {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, "CODEX_HOME="+configPath)
}

func ClaudeKeychainService(configPath string) string {
	if configPath == "" {
		return keychainService
	}
	digest := sha256.Sum256([]byte(configPath))
	return keychainService + "-" + hex.EncodeToString(digest[:])[:8]
}

func readClaudeKeychain(ctx context.Context, service string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", ErrUnsupportedPlatform
	}
	command := envfilter.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", service, "-w")
	output, err := command.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrClaudeLoginRequired
	}
	return claudeAccessToken(output)
}

// readClaudeFile: outside macOS the CLI keeps its login in a file of its
// config directory, in the keychain entry's format.
func readClaudeFile(configPath string) (string, error) {
	if configPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ErrClaudeLoginRequired
		}
		configPath = filepath.Join(home, ".claude")
	}
	data, err := os.ReadFile(filepath.Join(configPath, ".credentials.json"))
	if err != nil {
		return "", ErrClaudeLoginRequired
	}
	return claudeAccessToken(data)
}

func claudeAccessToken(output []byte) (string, error) {
	var credential struct {
		ClaudeAIOAuth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(output, &credential) != nil || credential.ClaudeAIOAuth.AccessToken == "" {
		return "", ErrClaudeLoginRequired
	}
	return credential.ClaudeAIOAuth.AccessToken, nil
}

func runCommand(ctx context.Context, name string, args []string, env []string) ([]byte, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Env = env
	return command.Output()
}

func cloneModels(models []Model) []Model {
	copyOf := make([]Model, len(models))
	for i, model := range models {
		copyOf[i] = model
		copyOf[i].ReasoningEfforts = append([]string(nil), model.ReasoningEfforts...)
		copyOf[i].Capabilities = cloneCapabilities(model.Capabilities)
		if model.ImageInput != nil {
			v := *model.ImageInput
			copyOf[i].ImageInput = &v
		}
	}
	return copyOf
}

// codexImageInput is the entry's own input_modalities when present, else the
// name table (nil when unknown).
func codexImageInput(entry codexModelEntry) *bool {
	if entry.InputModalities != nil {
		v := false
		for _, m := range *entry.InputModalities {
			if m == "image" {
				v = true
			}
		}
		return &v
	}
	return knownImageInputPtr(entry.Slug)
}

// knownImageInputPtr is true for a model the name table knows, nil otherwise.
func knownImageInputPtr(model string) *bool {
	if !KnownImageInput(model) {
		return nil
	}
	v := true
	return &v
}
