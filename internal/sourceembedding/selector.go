package sourceembedding

import (
	"context"
	"errors"
	"slices"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/modelcatalog"
)

type ModelCatalog interface {
	List(context.Context, accounts.Account) ([]modelcatalog.Model, error)
}
type SettingsStore interface {
	LoadEmbeddingModel() (*agents.SourceEmbeddingModel, error)
	SaveEmbeddingModel(*agents.SourceEmbeddingModel) error
}

type Target struct {
	AccountID string `json:"account_id"`
	Model     string `json:"model"`
	ModelKey  string `json:"model_key"`
	Source    string `json:"source"`
}
type Selection struct {
	Configured *agents.SourceEmbeddingModel    `json:"configured"`
	Effective  Target                          `json:"effective"`
	Progress   *agents.SourceEmbeddingProgress `json:"progress"`
	LastError  string                          `json:"last_error,omitempty"`
}
type ModelChoice struct {
	AccountID    string `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Model        string `json:"model"`
}
type Selector struct {
	Accounts *accounts.Table
	Catalog  ModelCatalog
	Store    SettingsStore
}

var (
	ErrInvalidAccount      = errors.New("Hesap etkin bir Ollama hesabı olmalı.")
	ErrInvalidModel        = errors.New("Model Ollama kataloğunda bulunamadı veya embedding desteklemiyor.")
	ErrIncompleteSetting   = errors.New("Hesap ve model birlikte belirtilmeli.")
	ErrCatalogUnavailable  = errors.New("Model kataloğuna ulaşılamıyor")
	ErrSettingsUnavailable = errors.New("Anlam araması ayarı okunamadı veya kaydedilemedi.")
	ErrBackendUnavailable  = errors.New("Kaynak indeksine şu an ulaşılamıyor.")
)

func (s *Selector) Resolve() (Selection, error) {
	selection := Selection{Effective: Target{Source: "none"}}
	if s.Store == nil {
		return selection, nil
	}
	setting, err := s.Store.LoadEmbeddingModel()
	if err != nil {
		return selection, ErrSettingsUnavailable
	}
	selection.Configured = setting
	if setting != nil {
		if _, err := s.Account(setting.AccountID); err == nil && setting.Model != "" {
			selection.Effective = Target{AccountID: setting.AccountID, Model: setting.Model, ModelKey: embeddingModelKey(*setting), Source: "configured"}
		}
	}
	return selection, nil
}

func embeddingModelKey(setting agents.SourceEmbeddingModel) string {
	return "ollama:" + setting.AccountID + ":" + setting.Model
}

func (s *Selector) Account(id string) (accounts.Account, error) {
	if s.Accounts != nil {
		if account, ok := s.Accounts.Resolve(id); ok && account.Active && account.Brand == "ollama" {
			return account, nil
		}
	}
	return accounts.Account{}, ErrInvalidAccount
}

func (s *Selector) Validate(ctx context.Context, setting agents.SourceEmbeddingModel) error {
	if setting.AccountID == "" || setting.Model == "" {
		return ErrIncompleteSetting
	}
	account, err := s.Account(setting.AccountID)
	if err != nil {
		return err
	}
	if s.Catalog == nil {
		return ErrCatalogUnavailable
	}
	models, err := s.Catalog.List(ctx, account)
	if err != nil {
		return ErrCatalogUnavailable
	}
	for _, model := range models {
		if model.ID == setting.Model && Eligible(model) {
			return nil
		}
	}
	return ErrInvalidModel
}

func (s *Selector) Models(ctx context.Context) ([]ModelChoice, error) {
	choices := make([]ModelChoice, 0)
	if s.Accounts == nil || s.Catalog == nil {
		return choices, nil
	}
	failed, succeeded := false, false
	for _, account := range s.Accounts.Active() {
		if account.Brand != "ollama" {
			continue
		}
		models, err := s.Catalog.List(ctx, account)
		if err != nil {
			failed = true
			continue
		}
		succeeded = true
		for _, model := range models {
			if Eligible(model) {
				choices = append(choices, ModelChoice{AccountID: account.ID, AccountLabel: account.ID, Model: model.ID})
			}
		}
	}
	if failed && !succeeded {
		return nil, ErrCatalogUnavailable
	}
	return choices, nil
}

func Eligible(model modelcatalog.Model) bool {
	if strings.TrimSpace(model.ID) == "" {
		return false
	}
	if model.Capabilities != nil {
		return slices.Contains(model.Capabilities, "embedding")
	}
	name := strings.ToLower(strings.TrimSpace(model.ID))
	return strings.HasPrefix(name, "bge-") || strings.Contains(name, "embed") || strings.HasPrefix(name, "nomic-") || strings.HasPrefix(name, "all-minilm") || strings.HasPrefix(name, "mxbai-") || strings.HasPrefix(name, "snowflake-arctic-embed")
}
