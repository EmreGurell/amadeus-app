package modelcatalog

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/modelcaps"
)

// The live capability sources (modelcaps.Source, H3.1a). Both know image input
// only; a server that states more (a context window in /api/show) adds a field
// to Provides and Capabilities here.

const (
	ollamaSourceTimeout  = 3 * time.Second
	catalogSourceTimeout = 10 * time.Second
)

// OllamaSource asks the Ollama server at BaseURL (OllamaBaseURL when empty)
// about its model. Client nil is http.DefaultClient.
//
// By default BaseURL is a native Ollama account's own host (the user named it
// as Ollama), asked at any address. Detected is for a server not known to be
// Ollama, an OpenAI compatible endpoint found to be one (OllamaAwareSource):
// it is then asked only at a local address.
type OllamaSource struct {
	BaseURL  string
	Client   *http.Client
	Detected bool
}

func (OllamaSource) Provides() modelcaps.Field { return modelcaps.FieldImageInput }

func (s OllamaSource) Capabilities(ctx context.Context, model string) (modelcaps.Caps, error) {
	ctx, cancel := context.WithTimeout(ctx, ollamaSourceTimeout)
	defer cancel()
	vision, err := cachedOllamaImageInput(ctx, s.Client, s.BaseURL, model, s.Detected)
	if err != nil {
		return modelcaps.Caps{}, fmt.Errorf("Ollama modelinin görsel yeteneği okunamadı, bilinmiyor sayılıyor: %w", err)
	}
	return modelcaps.Caps{ImageInput: modelcaps.SupportOf(vision)}, nil
}

// ImageInputCatalog is a model list that can state a model's image input
// (Catalog).
type ImageInputCatalog interface {
	ImageInput(ctx context.Context, account accounts.Account, model string) *bool
}

// CatalogSource asks the model list of Account's provider. A list that cannot
// be read is no error here: it states nothing, and the layers below decide.
type CatalogSource struct {
	Catalog ImageInputCatalog
	Account accounts.Account
}

func (CatalogSource) Provides() modelcaps.Field { return modelcaps.FieldImageInput }

func (s CatalogSource) Capabilities(ctx context.Context, model string) (modelcaps.Caps, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogSourceTimeout)
	defer cancel()
	var caps modelcaps.Caps
	if v := s.Catalog.ImageInput(ctx, s.Account, model); v != nil {
		caps.ImageInput = modelcaps.SupportOf(*v)
	}
	return caps, nil
}
