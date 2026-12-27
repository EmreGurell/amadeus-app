// Package accounts holds Amadeus's CLI-agnostic account pool: any CLI that
// isolates its auth via an env-var-scoped config directory (CLAUDE_CONFIG_DIR,
// CODEX_HOME, ...) can be registered here without gateway code changes.
// ConfigEnv/ConfigPath are optional (Amadeus#14) for CLIs with no login to
// isolate, e.g. a local model server.
package accounts

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"amadeus/internal/harness/provider/openaicompat/preset"
)

// AuthMode says how an account authenticates, which in turn decides whether it
// can drive the harness's own tool loop at all (Amadeus#20).
//
// The distinction is not cosmetic, it is the constraint the whole engine
// choice rests on. Measured 2026-09-02: Anthropic's subscription OAuth path
// rejects any request carrying a `tools` parameter (hermes-agent#15080 -
// tools absent HTTP 200, tools present HTTP 400), and Claude Pro cannot use
// that path at all. So a subscription-cli account can only run through the
// CLI; only a real API key or a Max-tier OAuth token can be driven natively.
type AuthMode string

const (
	// AuthSubscriptionCLI means the credential lives inside the CLI's own
	// config dir (ConfigEnv/ConfigPath) and is only usable by running that
	// CLI. The default, and what every account created before Amadeus#20 is.
	AuthSubscriptionCLI AuthMode = "subscription-cli"
	// AuthOAuthToken is a long-lived subscription token, e.g. from
	// `claude setup-token`. Requires Pro/Max/Team/Enterprise; on Anthropic
	// this only reaches tool-use on Max WITH purchased extra credits.
	AuthOAuthToken AuthMode = "oauth-token"
	// AuthAPIKey is a normal pay-per-token API key.
	AuthAPIKey AuthMode = "api-key"
)

// Account is one CLI identity in the failover pool.
type Account struct {
	ID         string `yaml:"id"`
	Brand      string `yaml:"brand"`                 // e.g. "claude", "codex", "ollama"
	ConfigEnv  string `yaml:"config_env,omitempty"`  // env var the CLI reads for its config dir, e.g. "CLAUDE_CONFIG_DIR" - optional, omit for CLIs with no login to isolate
	ConfigPath string `yaml:"config_path,omitempty"` // value to set ConfigEnv to - paired with ConfigEnv
	Command    string `yaml:"command"`               // executable, e.g. "claude", "codex", "ollama"
	Active     bool   `yaml:"active"`
	// Auth selects the credential kind (Amadeus#20). Empty means
	// AuthSubscriptionCLI, which keeps every pre-existing accounts.yaml and
	// every stored row working unchanged.
	Auth AuthMode `yaml:"auth,omitempty"`
	// SecretRef names a file under the secrets directory (.secrets/), never
	// the secret itself. The value is deliberately kept out of config and out
	// of the database, reusing the pattern Amadeus#13 established for MCP
	// secrets - so a leaked accounts.yaml or a dumped table leaks names, not
	// keys.
	SecretRef string `yaml:"secret_ref,omitempty"`
	// BaseURL overrides the provider's default endpoint - a proxy, a gateway,
	// or a local server. Empty means the adapter's own default.
	BaseURL string `yaml:"base_url,omitempty"`
	// Model is a brand-specific model selector, e.g. "qwen3:8b" for brand
	// "ollama" (Amadeus#14). Unused by claude/codex, whose model is chosen
	// via ExtraArgs (agents.Agent.ExtraArgs) instead.
	Model string `yaml:"model,omitempty"`
	// Local marks an account that runs entirely on this machine - no login,
	// no rate limit (Amadeus#14). Router.candidates gates Local accounts out
	// of the generic any-active-brand fallback tier unless the requesting
	// agent has AllowLocalFallback set; an agent whose own Brand IS a local
	// brand (direct target, not fallback) is unaffected by this gate.
	Local bool `yaml:"local,omitempty"`
}

// ErrDuplicateID is returned by Add when an account with the given id
// already exists - callers (POST /v1/accounts) map this to HTTP 409.
var ErrDuplicateID = errors.New("accounts: id already exists")

// ErrNotFound is returned by Update/Remove when no account has the given id -
// callers (PUT/DELETE /v1/accounts/:id) map this to HTTP 404.
var ErrNotFound = errors.New("accounts: id not found")

// Table is the full set of configured accounts. Safe for concurrent read and
// write (Amadeus#16: the dashboard adds/updates/removes accounts live,
// without a gateway restart) - mirrors agents.Table's mutex pattern exactly.
// The zero value is not usable; construct with New or Load.
type Table struct {
	// writes makes a write of an account and its key one step (keywrite.go).
	// Every write of the table holds it, taken before mu.
	writes sync.Mutex
	// last is the table's last write while it can be taken back; whatever
	// writes after it drops it. Guarded by writes.
	last *accountChange
	// changes numbers the writes kept in last. Guarded by writes.
	changes uint64

	mu   sync.RWMutex
	byID map[string]Account
	// order preserves insertion order for List/ByBrand/Active, since map
	// iteration order is random and callers (router.candidates, config
	// order semantics) expect a stable, predictable ordering.
	order []string
}

// New builds an empty, mutable Table - used when no accounts.yaml is
// configured but the HTTP write endpoints must still work (Amadeus#16, same
// reasoning as agents.New for Amadeus#9).
func New() *Table {
	return &Table{byID: make(map[string]Account)}
}

// Load reads and validates an account table from path, returning a mutable
// Table ready for concurrent use (further Add/Update/Remove calls, e.g. via
// the HTTP API, are independent of what was loaded from disk).
func Load(path string) (*Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("accounts: read %s: %w", path, err)
	}

	var raw struct {
		Accounts []Account `yaml:"accounts"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("accounts: parse %s: %w", path, err)
	}

	t := New()
	for i, a := range raw.Accounts {
		if err := validate(a); err != nil {
			return nil, fmt.Errorf("accounts: entry %d: %w", i, err)
		}
		if _, dup := t.byID[a.ID]; dup {
			return nil, fmt.Errorf("accounts: duplicate id %q", a.ID)
		}
		t.byID[a.ID] = a
		t.order = append(t.order, a.ID)
	}
	return t, nil
}

func validate(a Account) error {
	if a.ID == "" {
		return errors.New("id is required")
	}
	if a.Brand == "" {
		return fmt.Errorf("%s: brand is required", a.ID)
	}

	if p, ok := preset.Named(a.Brand); ok {
		if err := validatePreset(a, p); err != nil {
			return fmt.Errorf("%s: %w", a.ID, err)
		}
		if a.EffectiveAuth() == AuthSubscriptionCLI {
			return nil // keyless local: no command, no secret
		}
	}

	// Antigravity is only reachable through its own program: there is no
	// adapter that could present a key.
	if a.Brand == "antigravity" && a.EffectiveAuth() != AuthSubscriptionCLI {
		return fmt.Errorf("%s: Antigravity hesabı yalnız kendi girişiyle çalışır (auth: subscription-cli)", a.ID)
	}

	switch a.EffectiveAuth() {
	case AuthSubscriptionCLI:
		// Unchanged rule: this credential is only reachable by running the
		// CLI, so there has to be one to run.
		if a.Command == "" {
			return fmt.Errorf("%s: command is required", a.ID)
		}
	case AuthOAuthToken, AuthAPIKey:
		// No CLI is involved - the harness talks HTTP directly - so Command
		// is not required here. The secret is, or the account is unusable in
		// a way that would only surface on the first real request.
		if a.SecretRef == "" {
			return fmt.Errorf("%s: auth %q için secret_ref zorunlu", a.ID, a.Auth)
		}
		if err := validateSecretRef(a.SecretRef); err != nil {
			return fmt.Errorf("%s: %w", a.ID, err)
		}
	default:
		return fmt.Errorf("%s: bilinmeyen auth %q (subscription-cli, oauth-token veya api-key)", a.ID, a.Auth)
	}
	return nil
}

// validatePreset is the extra rule of a brand served only over HTTP (H3.1b):
// there is no CLI whose login it could borrow, so it needs an API key, or a
// local server that asks for none. Local accounts carry AuthSubscriptionCLI as
// the zero value (SupportsNativeEngine), which is why it is accepted there.
func validatePreset(a Account, p preset.Preset) error {
	switch auth := a.EffectiveAuth(); {
	case auth == AuthAPIKey:
	case auth == AuthSubscriptionCLI && a.Local && !p.KeyRequired:
	case p.KeyRequired:
		return fmt.Errorf("%s hesabı yalnız API anahtarıyla çalışır (auth: api-key ve secret_ref)", p.Name)
	default:
		return fmt.Errorf("%s hesabı API anahtarıyla (auth: api-key ve secret_ref) ya da anahtarsız yerel uçla (local: true) çalışır", p.Name)
	}
	endpoint := p.Endpoint(a.BaseURL)
	if endpoint == "" {
		return fmt.Errorf("%s hesabı için base_url zorunlu", p.Name)
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" {
		// The value is left out: whatever is wrong with it may be a credential.
		return fmt.Errorf("%s hesabının base_url değeri geçersiz: http(s)://sunucu/yol biçiminde, kimlik ve sorgu içermeden yazılmalı", p.Name)
	}
	return nil
}

// NativeOnlyBrand reports whether accounts of brand have no CLI at all: they
// are served by the native engine's OpenAI compatible adapter, so the CLI
// router must neither pick nor run one (H3.1b).
func NativeOnlyBrand(brand string) bool {
	_, ok := preset.Named(brand)
	return ok
}

// BridgeCLIBrand reports whether brand is a subscription CLI whose turns run on
// Amadeus's tools through the approval bridge: a chat with it keeps a session,
// it can take part in a room and its agents can be given tasks.
func BridgeCLIBrand(brand string) bool { return slices.Contains(bridgeCLIBrands, brand) }

var bridgeCLIBrands = []string{"claude", "codex", "antigravity"}

// BridgeCLIBrands lists them.
func BridgeCLIBrands() []string { return slices.Clone(bridgeCLIBrands) }

// LocalServerBrand reports whether brand is a model server on the user's own
// machine or network (Ollama): one account is one of its models. The CLI
// router can run such an account too, but without a tool; the native engine
// serves it with every one, so its main chats run there (H3.6o).
func LocalServerBrand(brand string) bool { return slices.Contains(localServerBrands, brand) }

var localServerBrands = []string{"ollama"}

// LocalServerBrands lists them.
func LocalServerBrands() []string { return slices.Clone(localServerBrands) }

// NativeModel is the model a native turn on this account uses when the request
// names none. The account's own, except where one account serves every model
// of its provider (an OpenAI compatible one, H3.1c): there the agent's choice
// counts first, as it always has on the CLI. Not the choice of an agent of
// another brand: the name means nothing here.
func (a Account) NativeModel(agentBrand, agentModel string) string {
	if agentModel != "" && NativeOnlyBrand(a.Brand) && strings.EqualFold(agentBrand, a.Brand) {
		return agentModel
	}
	return a.Model
}

// validateSecretRef keeps a ref to a bare file name. It is a path component,
// not a path: allowing "../../etc/passwd" would turn a config field into an
// arbitrary-file-read primitive, and allowing an absolute path would let a
// stored row point anywhere on the machine.
func validateSecretRef(ref string) error {
	if strings.ContainsAny(ref, `/\`) || strings.Contains(ref, "..") {
		return fmt.Errorf("secret_ref sadece dosya adı olabilir, yol değil: %q", ref)
	}
	return nil
}

// EffectiveAuth returns the account's auth mode, defaulting to
// AuthSubscriptionCLI when unset - which is what every account written before
// Amadeus#20 is.
func (a Account) EffectiveAuth() AuthMode {
	if a.Auth == "" {
		return AuthSubscriptionCLI
	}
	return a.Auth
}

// SupportsNativeEngine reports whether this account's credential can drive the
// harness's own tool loop.
//
// Two ways to qualify:
//
//   - A real credential (api-key or oauth-token): the harness can present it
//     over HTTP itself.
//   - A Local account: it runs on this machine and needs no credential at all
//     (Ollama's server is just an HTTP endpoint). Local accounts default to
//     AuthSubscriptionCLI purely because that is the zero value, not because a
//     subscription is involved.
//
// A remote subscription-cli account cannot, and that is a property of the
// provider's servers rather than of this code: the credential is only honored
// when the vendor's own executable presents it (measured 2026-09-02 - a
// subscription OAuth token gets HTTP 400 the moment the request carries
// `tools`). Such an account stays perfectly usable through the CLI engine, or
// serves tools to one over the MCP bridge.
func (a Account) SupportsNativeEngine() bool {
	switch a.EffectiveAuth() {
	case AuthOAuthToken, AuthAPIKey:
		return true
	default:
		return a.Local
	}
}

// CanRunCLI reports whether an active subscription-CLI account has an
// executable configured. Brand participants in rooms always use the CLI
// bridge, even when another account for the same brand can use the native
// engine.
func (a Account) CanRunCLI() bool {
	return a.Active && a.EffectiveAuth() == AuthSubscriptionCLI && strings.TrimSpace(a.Command) != ""
}

// LoadSecret reads the account's secret from secretsDir: the file secret_ref
// names, or the key the gateway keeps for the account, which it only gives out
// for the endpoint it was typed for (secretfile.go).
//
// Read at use time rather than at load time on purpose: keeping keys out of
// the in-memory Table means a panic trace, a debug dump of the account list,
// or an HTTP handler that serializes an Account cannot leak one.
func (a Account) LoadSecret(secretsDir string) (string, error) {
	if a.SecretRef == "" {
		return "", fmt.Errorf("accounts: %s: secret_ref tanımlı değil", a.ID)
	}
	if err := validateSecretRef(a.SecretRef); err != nil {
		return "", fmt.Errorf("accounts: %s: %w", a.ID, err)
	}
	if secretsDir == "" {
		return "", fmt.Errorf("accounts: %s: secrets dizini yapılandırılmamış", a.ID)
	}
	if isKeyRef(a.SecretRef) {
		key, err := loadKey(secretsDir, a)
		if err != nil {
			return "", fmt.Errorf("accounts: %s: %w", a.ID, err)
		}
		return key, nil
	}

	path := filepath.Join(secretsDir, a.SecretRef)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("accounts: %s: secret okunamadı (%s): %w", a.ID, a.SecretRef, err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("accounts: %s: secret dosyası boş (%s)", a.ID, a.SecretRef)
	}
	return secret, nil
}

// Resolve returns the account with the given id, if configured.
func (t *Table) Resolve(id string) (Account, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	a, ok := t.byID[id]
	return a, ok
}

// List returns all configured accounts in insertion order. Safe for
// concurrent use; returns a copy, so callers can't mutate the Table's
// internal state through the returned slice.
func (t *Table) List() []Account {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]Account, 0, len(t.order))
	for _, id := range t.order {
		out = append(out, t.byID[id])
	}
	return out
}

// Len returns the number of configured accounts.
func (t *Table) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.order)
}

// Add registers a new account. Returns ErrDuplicateID if an entry with this
// id already exists, or a validation error if a required field is missing.
func (t *Table) Add(a Account) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	return t.add(a)
}

// add is Add for callers that hold t.writes.
func (t *Table) add(a Account) error {
	if err := validate(a); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.byID[a.ID]; dup {
		return ErrDuplicateID
	}
	t.last = nil
	t.byID[a.ID] = a
	t.order = append(t.order, a.ID)
	return nil
}

// Update replaces the account at id with a. a.ID is forced to id - the id
// itself is immutable through Update, only reachable via Remove+Add.
// Returns ErrNotFound if id isn't configured.
func (t *Table) Update(id string, a Account) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	return t.update(id, a)
}

// update is Update for callers that hold t.writes.
func (t *Table) update(id string, a Account) error {
	a.ID = id
	if err := validate(a); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.byID[id]; !ok {
		return ErrNotFound
	}
	t.last = nil
	t.byID[id] = a
	return nil
}

// Remove deletes the account at id. Returns ErrNotFound if id isn't
// configured.
func (t *Table) Remove(id string) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	return t.remove(id)
}

// remove is Remove for callers that hold t.writes.
func (t *Table) remove(id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.byID[id]; !ok {
		return ErrNotFound
	}
	t.last = nil
	delete(t.byID, id)
	for i, oid := range t.order {
		if oid == id {
			t.order = append(t.order[:i], t.order[i+1:]...)
			break
		}
	}
	return nil
}

// ByBrand returns active accounts for brand, in config/insertion order.
func (t *Table) ByBrand(brand string) []Account {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var out []Account
	for _, id := range t.order {
		a := t.byID[id]
		if a.Active && a.Brand == brand {
			out = append(out, a)
		}
	}
	return out
}

// Active returns all active accounts, in config/insertion order.
func (t *Table) Active() []Account {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var out []Account
	for _, id := range t.order {
		a := t.byID[id]
		if a.Active {
			out = append(out, a)
		}
	}
	return out
}

// ReplaceAll swaps the whole table for items in one locked step - the
// centre-pull path (Amadeus#27 6a-2): an environment that refetched the
// roster must not expose a half-applied mix of old and new rows to a
// concurrent Resolve/List, nor keep entries the centre has since removed.
// Every item is validated and ids must be unique BEFORE anything changes,
// so an invalid roster leaves the current one untouched. Order is items'
// order, the same contract Load/Add give List.
func (t *Table) ReplaceAll(items []Account) error {
	byID := make(map[string]Account, len(items))
	order := make([]string, 0, len(items))
	for _, it := range items {
		if err := validate(it); err != nil {
			return err
		}
		if _, dup := byID[it.ID]; dup {
			return fmt.Errorf("%w: %q", ErrDuplicateID, it.ID)
		}
		byID[it.ID] = it
		order = append(order, it.ID)
	}
	t.writes.Lock()
	defer t.writes.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.last = nil
	t.byID = byID
	t.order = order
	return nil
}
