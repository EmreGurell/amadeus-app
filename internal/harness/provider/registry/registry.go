// Package registry turns an account into a model adapter (H2.1b).
//
// It is the one place that knows which adapters exist and which brand maps to
// which of them. Before this package that knowledge was a switch inside
// internal/harness/engine; moving it here means the engine imports no adapter
// package, and adding an adapter is an edit to the two tables below rather than
// to the engine.
//
// Plain Go on purpose: an explicit table, no init()-time self-registration, no
// reflection, no plugin framework.
package registry

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/anthropic"
	"amadeus/internal/harness/provider/ollama"
	"amadeus/internal/harness/provider/openai"
	"amadeus/internal/harness/provider/openaicompat"
	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/modelcatalog"
)

// Config is what an adapter constructor gets from an account: the data that
// does not depend on the brand, and the brand's preset where one adapter
// serves several. Credentials are resolved lazily, through the
// two functions, so a constructor that needs no credential (ollama) never
// touches the secrets directory - the same as before this package existed.
type Config struct {
	// AccountID names the account in error messages.
	AccountID string
	// Auth is the account's effective auth mode (accounts.Account.EffectiveAuth).
	Auth accounts.AuthMode
	// BaseURL overrides the adapter's default endpoint; empty keeps it.
	BaseURL string
	// Preset is the brand's row of the preset table (H3.1b); nil for a brand
	// that has an adapter to itself.
	Preset *preset.Preset
	// Secret reads the account's secret_ref file.
	Secret func() (string, error)
	// CLIConfigDir resolves the account's CLI config directory on this
	// machine (accounts.ResolveConfigDir).
	CLIConfigDir func() (accounts.ConfigDir, error)
	// Effort is the reasoning effort the conversation's requests carry
	// (H3.6d); "" is none, and is what every caller but the native main chat
	// leaves it. ConfigFor never sets it. Whether the model takes it is
	// checked before (engine.Deps.CheckEffort); what is refused here is an
	// adapter or preset with no place for one.
	Effort string
	// SideEffort is the reasoning effort of a background call that is no
	// conversation (engine.Deps.SideProviderFor): the program's own fixed
	// choice, not a person's. Only the OpenAI adapter reads it.
	SideEffort string
	// NumCtx is the user's num_ctx setting for an Ollama server's models
	// (ollama.WithNumCtx, K1); 0 automatic. ModelNumCtx is one for a model
	// alone, over it (ollama.WithModelNumCtx: the compaction model's stated
	// window, H3.2a). Every Ollama request carries a num_ctx either way;
	// other adapters ignore both.
	NumCtx      int
	ModelNumCtx map[string]int
	// Session names the conversation the provider serves: an Ollama
	// server's num_ctx and window are fixed for it on its first request
	// (ollama.WithSession); "" fixes nothing. Other adapters ignore it.
	Session string
}

// TakesEffort reports whether the adapter serving account has a place for a
// reasoning effort in its request (H3.6d): the OpenAI compatible adapter,
// with a preset whose EffortStyle is set. The other adapters' own effort
// options are not reached from here (their brands keep the CLI's effort on
// the main chat).
//
// A brand has a preset only when that adapter serves it (withPresets), so the
// preset's row alone decides.
func TakesEffort(a accounts.Account) bool {
	p := presetFor(a)
	return p != nil && p.EffortStyle != preset.EffortNone
}

// errNoEffort: the serving adapter has no place for an effort in its
// request. The level itself is not quoted: only its shape was checked.
func errNoEffort(cfg Config) error {
	return fmt.Errorf("engine: %s: bu hesabın sağlayıcısı efor seçimi almıyor", cfg.AccountID)
}

// ConfigFor builds the Config for account a. secretsDir is where secret_ref
// names a file; configBaseDir is this machine's account config root.
func ConfigFor(a accounts.Account, secretsDir, configBaseDir string) Config {
	return Config{
		AccountID: a.ID,
		Auth:      a.EffectiveAuth(),
		BaseURL:   a.BaseURL,
		Preset:    presetFor(a),
		Secret:    func() (string, error) { return a.LoadSecret(secretsDir) },
		CLIConfigDir: func() (accounts.ConfigDir, error) {
			return accounts.ResolveConfigDir(configBaseDir, a)
		},
	}
}

func presetFor(a accounts.Account) *preset.Preset {
	if p, ok := preset.Named(a.Brand); ok {
		return &p
	}
	return nil
}

// Constructor builds one adapter from a Config.
type Constructor func(Config) (harness.Provider, error)

// SourceConfig is what a capability source is made from: the account the
// model is served by, the model catalog (nil: none), and where the account's
// key is (as in ConfigFor).
type SourceConfig struct {
	Account    accounts.Account
	Catalog    modelcatalog.ImageInputCatalog
	SecretsDir string
}

// SourceConstructor builds where an adapter's models are asked about
// themselves; nil when there is nothing to ask under cfg.
type SourceConstructor func(SourceConfig) modelcaps.Source

// Registry maps adapter names to constructors and capability sources.
type Registry struct {
	ctors   map[string]Constructor
	sources map[string]SourceConstructor
}

// New returns an empty Registry.
func New() *Registry {
	return &Registry{ctors: map[string]Constructor{}, sources: map[string]SourceConstructor{}}
}

// Register adds a constructor under name. An empty name, a nil constructor
// or a name already taken is an error: a second registration silently
// replacing the first would change which code serves an account.
func (r *Registry) Register(name string, c Constructor) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("registry: adaptör adı boş")
	}
	if c == nil {
		return fmt.Errorf("registry: %q adaptörünün kurucusu yok", name)
	}
	if _, dup := r.ctors[name]; dup {
		return fmt.Errorf("registry: %q adaptörü zaten kayıtlı", name)
	}
	r.ctors[name] = c
	return nil
}

// RegisterSource says which live source knows the models of the adapter
// registered under name (H3.1a). An adapter without one is answered by the
// embedded model table alone.
func (r *Registry) RegisterSource(name string, c SourceConstructor) error {
	if c == nil {
		return fmt.Errorf("registry: %q adaptörünün yetenek kaynağı boş", name)
	}
	if !r.Has(name) {
		return fmt.Errorf("registry: %q adında kayıtlı adaptör yok", name)
	}
	if _, dup := r.sources[name]; dup {
		return fmt.Errorf("registry: %q adaptörünün yetenek kaynağı zaten kayıtlı", name)
	}
	r.sources[name] = c
	return nil
}

// CapabilitySource is the live source for the models of the adapter
// registered under name; nil when it has none.
func (r *Registry) CapabilitySource(name string, cfg SourceConfig) modelcaps.Source {
	if c, ok := r.sources[name]; ok {
		return c(cfg)
	}
	return nil
}

// Has reports whether name is registered.
func (r *Registry) Has(name string) bool {
	_, ok := r.ctors[name]
	return ok
}

// Names lists the registered adapters, sorted.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.ctors))
	for n := range r.ctors {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Build constructs the adapter registered under name.
func (r *Registry) Build(name string, cfg Config) (harness.Provider, error) {
	c, ok := r.ctors[name]
	if !ok {
		return nil, fmt.Errorf("registry: %q adında kayıtlı adaptör yok", name)
	}
	return c(cfg)
}

// builtins is every adapter this binary ships, and which live source knows
// its models (nil: none). Anthropic's has none: the Claude model list states
// no image input of its own (it repeats the embedded table), so the table
// answers alone (H3.1d).
var builtins = []struct {
	name   string
	ctor   Constructor
	source SourceConstructor
}{
	{ollama.AdapterName, newOllama, ollamaSource},
	{openai.AdapterName, newOpenAI, catalogSource},
	{anthropic.AdapterName, newAnthropic, nil},
	{openaicompat.AdapterName, newOpenAICompat, modelListSource},
}

// brandAdapters is the single brand -> adapter table. Keys are lower case;
// AdapterForBrand lowercases the brand before looking it up, which is the
// case-insensitivity the engine's switch had. The brands of the OpenAI
// compatible adapter are the preset table's rows.
var brandAdapters = withPresets(openaicompat.AdapterName, map[string]string{
	"ollama":    ollama.AdapterName,
	"codex":     openai.AdapterName,
	"openai":    openai.AdapterName,
	"claude":    anthropic.AdapterName,
	"anthropic": anthropic.AdapterName,
})

// withPresets adds every preset's brand to table, served by name.
func withPresets(name string, table map[string]string) map[string]string {
	for _, p := range preset.All() {
		table[p.Name] = name
	}
	return table
}

// Builtin returns a new Registry holding every shipped adapter.
func Builtin() *Registry {
	r := New()
	for _, b := range builtins {
		if err := r.Register(b.name, b.ctor); err != nil {
			// The table is a constant of this file; a duplicate is a
			// programming error that TestBuiltinRegistersEveryAdapterOnce
			// catches first.
			panic(err)
		}
		if b.source == nil {
			continue
		}
		if err := r.RegisterSource(b.name, b.source); err != nil {
			panic(err)
		}
	}
	return r
}

// ollamaSource: a local model is known to the server that runs it (H2.9a-2),
// not to a catalog.
func ollamaSource(cfg SourceConfig) modelcaps.Source {
	return modelcatalog.OllamaSource{BaseURL: cfg.Account.BaseURL}
}

// catalogSource: the provider's own model list (the Codex CLI's, whose
// entries carry input_modalities).
func catalogSource(cfg SourceConfig) modelcaps.Source {
	if cfg.Catalog == nil {
		return nil
	}
	return modelcatalog.CatalogSource{Catalog: cfg.Catalog, Account: cfg.Account}
}

// modelListSource: the endpoint's own GET /models (H3.1b); on this machine
// or a private network, when the endpoint turns out to be an Ollama server,
// its /api/show for image input instead (K5, modelcatalog.OllamaAwareSource).
// A public endpoint keeps the list alone and is never probed.
func modelListSource(cfg SourceConfig) modelcaps.Source {
	list, ok := modelcatalog.ChatModelListFor(cfg.Account, cfg.SecretsDir)
	if !ok {
		return nil
	}
	src := modelcatalog.ChatModelsSource{List: list}
	if !modelcatalog.MayProbeOllama(list.BaseURL) {
		return src
	}
	return modelcatalog.OllamaAwareSource{Endpoint: list.BaseURL, Fallback: src}
}

// OllamaContextHint is the line an openai-compat account on an Ollama server
// gets under a refusal of a prompt too long for the context (K1): that path
// takes no num_ctx, so the context is the server's own default.
const OllamaContextHint = "Bağlamı büyütmek için Ollama'yı OLLAMA_CONTEXT_LENGTH=32768 ile başlatın ya da bu hesabı Amadeus'ta yerel Ollama (ollama) sağlayıcısıyla ekleyin."

// ollamaContextHint is the WithContextHint of an openai-compat endpoint that
// may be an Ollama server (modelcatalog.MayProbeOllama, checked by the
// caller; a public one is never probed).
func ollamaContextHint(endpoint string) func(context.Context) string {
	return func(ctx context.Context) string {
		if _, ok := modelcatalog.DetectOllama(ctx, nil, endpoint); ok {
			return OllamaContextHint
		}
		return ""
	}
}

// OllamaAdapter names the local Ollama adapter.
const OllamaAdapter = ollama.AdapterName

// OpenAIAdapter names the adapter of a Codex subscription.
const OpenAIAdapter = openai.AdapterName

// DrivesNatively reports whether an adapter here can present account a's
// credential itself (H3.2a): an API key or OAuth token, a keyless local
// server, or a Codex subscription, whose token the OpenAI adapter reads from
// codex's own auth.json (openAICredential). Not a Claude subscription: its
// credential is honored only by Claude's own CLI.
func DrivesNatively(a accounts.Account) bool {
	name, ok := AdapterForBrand(a.Brand)
	if !ok {
		return false
	}
	if a.SupportsNativeEngine() {
		return true
	}
	return name == openai.AdapterName && a.EffectiveAuth() == accounts.AuthSubscriptionCLI
}

// DefaultsToThisMachine reports whether account a's adapter, with no base
// URL, talks to this machine (Ollama's localhost default).
func DefaultsToThisMachine(a accounts.Account) bool {
	name, _ := AdapterForBrand(a.Brand)
	return name == ollama.AdapterName
}

// LoadedWindow is the context window requests for model on account a are
// served with, when the adapter itself decides it rather than the model
// (K1): an Ollama server loads the model with the num_ctx each request
// carries (ollama.LoadedNumCtx with setting, the user's; 0 automatic), not
// with the longest context its model information names; n is 0 when that
// num_ctx is only the fallback guess. With session (not ""), the session's
// fixed value (ollama.SessionNumCtx), the one its requests carry. ok is false
// for every other adapter.
func LoadedWindow(ctx context.Context, a accounts.Account, model string, setting int, session string) (n int, ok bool) {
	name, _ := AdapterForBrand(a.Brand)
	if name != ollama.AdapterName {
		return 0, false
	}
	if n, known := ollama.SessionNumCtx(ctx, nil, session, a.BaseURL, model, setting); known {
		return n, true
	}
	return 0, true
}

// SameEndpoint reports whether accounts a and b are served by one adapter at
// one endpoint (the adapter's built-in default when neither names one).
func SameEndpoint(a, b accounts.Account) bool {
	first, okA := AdapterForBrand(a.Brand)
	second, okB := AdapterForBrand(b.Brand)
	return okA && okB && first == second && endpointOf(a) == endpointOf(b)
}

func endpointOf(a accounts.Account) string {
	e := strings.TrimRight(Endpoint(a), "/")
	if e == "" && DefaultsToThisMachine(a) {
		e = ollama.DefaultBaseURL
	}
	return e
}

// Endpoint is where account a's requests go: its base URL, else its preset's
// default endpoint; "" when the adapter's own built-in default applies.
func Endpoint(a accounts.Account) string {
	if p := presetFor(a); p != nil {
		return p.Endpoint(a.BaseURL)
	}
	return a.BaseURL
}

// AdapterForBrand returns the adapter name for an account brand,
// case-insensitively. ok is false for a brand with no native adapter.
func AdapterForBrand(brand string) (name string, ok bool) {
	name, ok = brandAdapters[strings.ToLower(brand)]
	return name, ok
}

// BrandAdapters returns a copy of the brand -> adapter table.
func BrandAdapters() map[string]string {
	out := make(map[string]string, len(brandAdapters))
	for k, v := range brandAdapters {
		out[k] = v
	}
	return out
}

// The constructors below keep the error texts the engine produced before
// this package existed, "engine: " prefix included, so a user sees exactly
// the message they saw before (pinned by the engine's
// TestBuildProviderPinsTodaysBehavior).

func newOllama(cfg Config) (harness.Provider, error) {
	if cfg.Effort != "" {
		return nil, errNoEffort(cfg)
	}
	opts := []ollama.Option{ollama.WithBaseURL(cfg.BaseURL), ollama.WithNumCtx(cfg.NumCtx), ollama.WithSession(cfg.Session)}
	for model, n := range cfg.ModelNumCtx {
		opts = append(opts, ollama.WithModelNumCtx(model, n))
	}
	return ollama.New(opts...), nil
}

func newOpenAI(cfg Config) (harness.Provider, error) {
	if cfg.Effort != "" {
		return nil, errNoEffort(cfg)
	}
	cred, err := openAICredential(cfg)
	if err != nil {
		return nil, err
	}
	return openai.New(cred, openai.WithBaseURL(cfg.BaseURL), openai.WithReasoningEffort(cfg.SideEffort)), nil
}

func newAnthropic(cfg Config) (harness.Provider, error) {
	if cfg.Effort != "" {
		return nil, errNoEffort(cfg)
	}
	secret, err := secret(cfg)
	if err != nil {
		return nil, err
	}
	kind := anthropic.AuthAPIKey
	if cfg.Auth == accounts.AuthOAuthToken {
		kind = anthropic.AuthOAuthToken
	}
	return anthropic.New(anthropic.Credential{Kind: kind, Secret: secret},
		anthropic.WithBaseURL(cfg.BaseURL)), nil
}

// newOpenAICompat: an api-key account presents its key, a keyless one (a local
// server) presents nothing. The account table refuses the combinations a
// preset cannot work with (accounts.validatePreset); what is checked again
// here is what a Config built without it could still get wrong.
func newOpenAICompat(cfg Config) (harness.Provider, error) {
	if cfg.Preset == nil {
		return nil, fmt.Errorf("engine: %s: hesabın markası için OpenAI uyumlu ön ayar yok", cfg.AccountID)
	}
	if cfg.Preset.Endpoint(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("engine: %s: %s hesabı için base_url zorunlu", cfg.AccountID, cfg.Preset.Name)
	}
	opts := []openaicompat.Option{openaicompat.WithBaseURL(cfg.BaseURL)}
	if endpoint := cfg.Preset.Endpoint(cfg.BaseURL); modelcatalog.MayProbeOllama(endpoint) {
		opts = append(opts,
			openaicompat.WithContextHint(ollamaContextHint(endpoint)),
			openaicompat.WithCutNotice(func(ctx context.Context, model string) int {
				return modelcatalog.OllamaLoadedContext(ctx, nil, endpoint, model)
			}),
			// Fix 4: on an Ollama server the embedded table's window is not
			// the model's: unknown.
			openaicompat.WithoutTableWindow(func(ctx context.Context) bool {
				_, ok := modelcatalog.DetectOllama(ctx, nil, endpoint)
				return ok
			}))
	}
	if cfg.Effort != "" {
		if cfg.Preset.EffortStyle == preset.EffortNone {
			return nil, errNoEffort(cfg)
		}
		if !modelcaps.EffortName(cfg.Effort) {
			return nil, fmt.Errorf("engine: %s: geçersiz efor değeri", cfg.AccountID)
		}
		opts = append(opts, openaicompat.WithEffort(cfg.Effort))
	}
	var key string
	switch {
	case cfg.Auth == accounts.AuthAPIKey:
		s, err := secret(cfg)
		if err != nil {
			return nil, err
		}
		key = s
	case cfg.Preset.KeyRequired:
		return nil, fmt.Errorf("engine: %s: %s hesabı API anahtarı ister (auth: api-key)", cfg.AccountID, cfg.Preset.Name)
	}
	return openaicompat.New(*cfg.Preset, key, opts...), nil
}

func secret(cfg Config) (string, error) {
	if cfg.Secret == nil {
		return "", fmt.Errorf("engine: %s: sır okuyucu yapılandırılmamış", cfg.AccountID)
	}
	s, err := cfg.Secret()
	if err != nil {
		return "", fmt.Errorf("engine: %w", err)
	}
	return s, nil
}

// openAICredential reads the ChatGPT subscription token from the Codex CLI's
// own auth.json rather than from a copy.
//
// `codex login` refreshes that file; a duplicate stored anywhere else would go
// stale without anyone noticing (measured in Adım 8 - the token rotates).
func openAICredential(cfg Config) (openai.Credential, error) {
	if cfg.Auth == accounts.AuthSubscriptionCLI {
		if cfg.CLIConfigDir == nil {
			return openai.Credential{}, fmt.Errorf("engine: %s: config dizini çözücüsü yapılandırılmamış", cfg.AccountID)
		}
		// The same directory the CLI engine would run this account with, so
		// the native engine reads the token `codex login` actually wrote on
		// THIS machine rather than a path the roster carried in from another
		// one (H1).
		dir, err := cfg.CLIConfigDir()
		if err != nil {
			return openai.Credential{}, fmt.Errorf(
				"engine: %s hesabının codex config dizini çözümlenemedi - abonelik token'ı codex'in auth.json'ından okunuyor: %w", cfg.AccountID, err)
		}
		if dir.Warning != "" {
			log.Print(dir.Warning)
		}
		cred, err := openai.CredentialFromCodexAuth(filepath.Join(dir.Path, "auth.json"))
		if err != nil {
			return openai.Credential{}, fmt.Errorf("engine: %w", err)
		}
		return cred, nil
	}

	s, err := secret(cfg)
	if err != nil {
		return openai.Credential{}, err
	}
	return openai.Credential{AccessToken: s}, nil
}
