// Package providers is the compiled-in catalog of brands Amadeus knows
// about (Amadeus#27 1d). Login argv, config env, and "coming soon" vs
// executable kinds live here so AccountsPage / RealCommand / Nest
// CLOUD_BRANDS do not each keep a private list. Adding a live provider
// still needs a CLI parser and an executor branch; this package is the
// metadata + login-spawn slice, not a fourth working brand.
package providers

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed catalog.json
var catalogJSON []byte

// Kind is how a catalog entry is allowed to run.
type Kind string

const (
	// KindCloudCLI is a subscription CLI with a real login flow
	// (claude auth login, codex login --device-auth).
	KindCloudCLI Kind = "cloud_cli"
	// KindLocal has no login (today: ollama).
	KindLocal Kind = "local"
	// KindAPI is an HTTP API with no CLI at all (the OpenAI compatible
	// providers, H3.1c): an API key, or none where KeyRequired is false. Its
	// accounts run on the native engine only.
	KindAPI Kind = "api"
	// KindComingSoon is listed in the UI with a "yakında" badge and
	// must not be executable or creatable.
	KindComingSoon Kind = "coming_soon"
)

// Provider is one catalog row. LoginArgs/ConfigEnv/Command are empty
// for coming_soon entries.
type Provider struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Unit      string   `json:"unit"`
	Kind      Kind     `json:"kind"`
	ConfigEnv string   `json:"config_env,omitempty"`
	Command   string   `json:"command,omitempty"`
	LoginArgs []string `json:"login_args,omitempty"`
	LoginHint string   `json:"login_hint,omitempty"`
	// BaseURL, KeyRequired and OnDevice are for KindAPI. The first two repeat
	// the preset table (TestAPIRowsAreThePresetTable), so a client can show
	// them without a gateway. BaseURL empty: the user has to write one.
	// OnDevice: the server runs on this machine even when it asks for a key.
	BaseURL     string `json:"base_url,omitempty"`
	KeyRequired bool   `json:"key_required,omitempty"`
	OnDevice    bool   `json:"on_device,omitempty"`
	// SingleLogin: the CLI keeps one login for the whole computer (agy, in the
	// system keychain), so a second account of the brand would be the first
	// one again.
	SingleLogin bool   `json:"single_login,omitempty"`
	LogoID      string `json:"logo_id"`
}

type catalogFile struct {
	Providers []Provider `json:"providers"`
}

var (
	loadOnce sync.Once
	loaded   []Provider
	byID     map[string]Provider
	loadErr  error
)

func load() {
	loadOnce.Do(func() {
		var f catalogFile
		if err := json.Unmarshal(catalogJSON, &f); err != nil {
			loadErr = fmt.Errorf("providers: catalog.json: %w", err)
			return
		}
		if len(f.Providers) == 0 {
			loadErr = fmt.Errorf("providers: catalog.json has no providers")
			return
		}
		byID = make(map[string]Provider, len(f.Providers))
		for _, p := range f.Providers {
			if p.ID == "" {
				loadErr = fmt.Errorf("providers: empty id")
				return
			}
			if p.Kind != KindCloudCLI && p.Kind != KindLocal && p.Kind != KindAPI && p.Kind != KindComingSoon {
				loadErr = fmt.Errorf("providers: %q has unknown kind %q", p.ID, p.Kind)
				return
			}
			if p.Kind == KindCloudCLI && (p.Command == "" || p.ConfigEnv == "" || len(p.LoginArgs) == 0) {
				loadErr = fmt.Errorf("providers: cloud_cli %q needs command, config_env and login_args", p.ID)
				return
			}
			if p.Kind == KindAPI && (p.Command != "" || p.ConfigEnv != "" || len(p.LoginArgs) != 0) {
				loadErr = fmt.Errorf("providers: api %q cannot have a CLI", p.ID)
				return
			}
			if _, dup := byID[p.ID]; dup {
				loadErr = fmt.Errorf("providers: duplicate id %q", p.ID)
				return
			}
			byID[p.ID] = p
			loaded = append(loaded, p)
		}
	})
}

// Err returns a catalog parse error, or nil.
func Err() error {
	load()
	return loadErr
}

// List returns catalog entries in file order. Panics if the embedded
// JSON is invalid - that is a build defect, not a runtime condition.
func List() []Provider {
	load()
	if loadErr != nil {
		panic(loadErr)
	}
	out := make([]Provider, len(loaded))
	copy(out, loaded)
	return out
}

// Lookup returns the catalog row for id.
func Lookup(id string) (Provider, bool) {
	load()
	if loadErr != nil {
		panic(loadErr)
	}
	p, ok := byID[id]
	return p, ok
}

// RequiresLogin is true for cloud_cli brands (Nest's former CLOUD_BRANDS).
func RequiresLogin(id string) bool {
	p, ok := Lookup(id)
	return ok && p.Kind == KindCloudCLI
}
