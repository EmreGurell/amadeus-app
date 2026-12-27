package sourcesummary

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/router"
)

type ModelCatalog interface {
	List(context.Context, accounts.Account) ([]modelcatalog.Model, error)
}

type SettingsStore interface {
	LoadSummaryModel() (*agents.SourceSummaryModel, error)
	SaveSummaryModel(*agents.SourceSummaryModel) error
}

type Target struct {
	AccountID string `json:"account_id"`
	Model     string `json:"model"`
	Source    string `json:"source"`
	Error     string `json:"error,omitempty"`
	Brand     string `json:"-"`
}

func (t Target) MarshalJSON() ([]byte, error) {
	if t.Source == "unavailable" {
		return json.Marshal(struct {
			Source string `json:"source"`
			Error  string `json:"error"`
		}{Source: t.Source, Error: t.Error})
	}
	type targetJSON Target
	return json.Marshal(targetJSON(t))
}

type Selection struct {
	Configured *agents.SourceSummaryModel `json:"configured"`
	Effective  Target                     `json:"effective"`
}

type Selector struct {
	Accounts *accounts.Table
	Catalog  ModelCatalog
	Store    SettingsStore
	mu       sync.RWMutex
	excluded map[excludedModel]struct{}
}

type excludedModel struct{ brand, accountID, model string }

var (
	ErrInvalidAccount     = errors.New("Hesap bulunamadı veya etkin değil.")
	ErrInvalidModel       = errors.New("Model bu hesabın kataloğunda bulunamadı veya sohbet için uygun değil.")
	ErrUnsafeAccount      = errors.New("Bu hesap için araçsız özetleme desteklenmiyor.")
	ErrIncompleteSetting  = errors.New("Hesap ve model birlikte belirtilmeli.")
	ErrCatalogUnavailable = errors.New("Model kataloğuna ulaşılamıyor")
)

func (s *Selector) Resolve(ctx context.Context) (Selection, error) {
	selection := Selection{Effective: Target{Source: "none"}}
	if s.Store != nil {
		configured, err := s.Store.LoadSummaryModel()
		if err != nil {
			return selection, err
		}
		selection.Configured = configured
	}
	if selection.Configured != nil {
		target, err := s.validate(ctx, *selection.Configured)
		if err == nil {
			target.Source = "configured"
			selection.Effective = target
			return selection, nil
		}
		if errors.Is(err, ErrCatalogUnavailable) {
			selection.Effective = catalogUnavailableTarget()
			return selection, nil
		}
	}
	selection.Effective = s.automatic(ctx)
	return selection, nil
}

func (s *Selector) Configure(ctx context.Context, setting agents.SourceSummaryModel) error {
	setting.AccountID = strings.TrimSpace(setting.AccountID)
	setting.Model = strings.TrimSpace(setting.Model)
	if s.Store == nil {
		return errors.New("Özet modeli ayar deposu yapılandırılmadı.")
	}
	if setting.AccountID == "" && setting.Model == "" {
		return s.Store.SaveSummaryModel(nil)
	}
	if _, err := s.validate(ctx, setting); err != nil {
		return err
	}
	return s.Store.SaveSummaryModel(&setting)
}

func (s *Selector) validate(ctx context.Context, setting agents.SourceSummaryModel) (Target, error) {
	if setting.AccountID == "" || setting.Model == "" {
		return Target{}, ErrIncompleteSetting
	}
	if s.Accounts == nil {
		return Target{}, ErrInvalidAccount
	}
	account, ok := s.Accounts.Resolve(setting.AccountID)
	if !ok || !account.Active {
		return Target{}, ErrInvalidAccount
	}
	if !router.SupportsToollessAccount(account) {
		return Target{}, ErrUnsafeAccount
	}
	if s.Catalog == nil {
		return Target{}, ErrCatalogUnavailable
	}
	models, err := s.Catalog.List(ctx, account)
	if err != nil {
		return Target{}, ErrCatalogUnavailable
	}
	for _, model := range models {
		if model.ID == setting.Model && s.eligible(account, model) {
			return target(account, model.ID), nil
		}
	}
	return Target{}, ErrInvalidModel
}

func (s *Selector) automatic(ctx context.Context) Target {
	if s.Accounts == nil || s.Catalog == nil {
		return Target{Source: "none"}
	}
	active := s.Accounts.Active()
	catalogFailed := false
	for _, account := range active {
		if account.Brand != "ollama" || !router.SupportsToollessAccount(account) {
			continue
		}
		models, err := s.Catalog.List(ctx, account)
		if err != nil {
			catalogFailed = true
			continue
		}
		for _, model := range models {
			if s.eligible(account, model) {
				return target(account, model.ID)
			}
		}
	}
	selected := s.cheapestHaiku(ctx, active)
	if selected.Source == "none" && catalogFailed {
		return catalogUnavailableTarget()
	}
	return selected
}

func (s *Selector) cheapestHaiku(ctx context.Context, active []accounts.Account) Target {
	selected := Target{Source: "none"}
	catalogFailed := false
	price := unknownHaikuPrice
	for _, account := range active {
		if account.Brand != "claude" || !router.SupportsToollessAccount(account) {
			continue
		}
		models, err := s.Catalog.List(ctx, account)
		if err != nil {
			catalogFailed = true
			continue
		}
		if id, cost, ok := s.cheapestHaikuOf(account, models); ok && (selected.Source == "none" || cost < price) {
			selected, price = target(account, id), cost
		}
	}
	if selected.Source == "none" && catalogFailed {
		return catalogUnavailableTarget()
	}
	return selected
}

// cheapestHaikuOf is the cheapest eligible Haiku model of models, the one
// rule the automatic choice and HaikuModel share.
func (s *Selector) cheapestHaikuOf(account accounts.Account, models []modelcatalog.Model) (string, int, bool) {
	best, price, found := "", unknownHaikuPrice, false
	for _, model := range models {
		if !s.eligible(account, model) || !strings.Contains(strings.ToLower(model.ID), "haiku") {
			continue
		}
		if cost := haikuPrice(model.ID); !found || cost < price {
			best, price, found = model.ID, cost, true
		}
	}
	return best, price, found
}

// HaikuModel is the cheapest Haiku model account's own catalog offers: the
// model a background job runs on the account of the chat it belongs to, with
// the same choice the source summary makes among accounts. ErrInvalidModel
// when the account has none; ErrCatalogUnavailable when its catalog cannot be
// read.
func (s *Selector) HaikuModel(ctx context.Context, account accounts.Account) (string, error) {
	if s == nil || s.Catalog == nil {
		return "", ErrCatalogUnavailable
	}
	models, err := s.Catalog.List(ctx, account)
	if err != nil {
		return "", ErrCatalogUnavailable
	}
	id, _, ok := s.cheapestHaikuOf(account, models)
	if !ok {
		return "", ErrInvalidModel
	}
	return id, nil
}

// CodexSmallEffort is the reasoning effort CodexSmallModel's model runs a
// background job with, the one Codex's own memory extraction uses.
const CodexSmallEffort = "low"

// CodexSmallModel is the small model a background job runs on a Codex
// subscription: the first one of the account's own catalog (its order: the
// newest first) from the "luna" line, which Codex itself uses for its memory
// extraction, else a "mini". Only a model that takes CodexSmallEffort.
// ErrInvalidModel when the account has none: never a large one instead.
func (s *Selector) CodexSmallModel(ctx context.Context, account accounts.Account) (string, error) {
	if s == nil || s.Catalog == nil {
		return "", ErrCatalogUnavailable
	}
	models, err := s.Catalog.List(ctx, account)
	if err != nil {
		return "", ErrCatalogUnavailable
	}
	for _, line := range []string{"luna", "mini"} {
		for _, model := range models {
			if slices.Contains(strings.Split(strings.ToLower(model.ID), "-"), line) &&
				slices.Contains(model.ReasoningEfforts, CodexSmallEffort) && s.eligible(account, model) {
				return model.ID, nil
			}
		}
	}
	return "", ErrInvalidModel
}

func catalogUnavailableTarget() Target {
	return Target{Source: "unavailable", Error: ErrCatalogUnavailable.Error()}
}

func (s *Selector) ExcludeModel(selected Target) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.excluded == nil {
		s.excluded = make(map[excludedModel]struct{})
	}
	s.excluded[excludedModel{brand: selected.Brand, accountID: selected.AccountID, model: selected.Model}] = struct{}{}
}

func (s *Selector) eligible(account accounts.Account, model modelcatalog.Model) bool {
	s.mu.RLock()
	_, excluded := s.excluded[excludedModel{brand: account.Brand, accountID: account.ID, model: model.ID}]
	s.mu.RUnlock()
	if excluded || strings.TrimSpace(model.ID) == "" {
		return false
	}
	if model.Capabilities != nil {
		return slices.Contains(model.Capabilities, "completion")
	}
	return chatModel(model.ID)
}

func target(account accounts.Account, model string) Target {
	return Target{AccountID: account.ID, Model: model, Source: account.Brand, Brand: account.Brand}
}

func chatModel(model string) bool {
	name := strings.ToLower(strings.TrimSpace(model))
	return name != "" && !strings.HasPrefix(name, "bge-") && !strings.Contains(name, "embed") &&
		!strings.HasPrefix(name, "nomic-") && !strings.HasPrefix(name, "all-minilm") && !strings.HasPrefix(name, "mxbai-")
}

const unknownHaikuPrice = 1001

// Input prices in cents/MTok for this short-prompt workload. Only models
// actually returned by the live catalog qualify; older families may be retired.
// https://platform.claude.com/docs/en/about-claude/pricing
func haikuPrice(model string) int {
	name := strings.ToLower(model)
	for _, family := range []struct {
		prefix string
		cents  int
	}{
		{"claude-haiku-5-5", 10}, {"claude-3-haiku", 25},
		{"claude-3-5-haiku", 80}, {"claude-haiku-4-5", 100},
	} {
		if strings.HasPrefix(name, family.prefix) {
			return family.cents
		}
	}
	return unknownHaikuPrice
}
