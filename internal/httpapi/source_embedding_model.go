package httpapi

import (
	"errors"
	"net/http"

	"amadeus/internal/agents"
	"amadeus/internal/sourceembedding"
)

func WithSourceEmbeddingService(service *sourceembedding.Service) HandlerOption {
	return func(config *handlerConfig) { config.sourceEmbeddingService = service }
}

func handleSourceEmbeddingModel(w http.ResponseWriter, req *http.Request, service *sourceembedding.Service) {
	if req.Method != http.MethodGet && req.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve PUT destekleniyor.")
		return
	}
	if req.Method == http.MethodPut {
		setting, err := decodeSummaryModel(w, req)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Hesap ve model geçerli metin alanları olarak birlikte belirtilmeli.")
			return
		}
		if err := service.Configure(req.Context(), agents.SourceEmbeddingModel{AccountID: setting.AccountID, Model: setting.Model}); err != nil {
			writeEmbeddingModelError(w, err)
			return
		}
	}
	selection, err := service.Selection(req.Context())
	if err != nil {
		writeEmbeddingModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, selection)
}

func handleSourceEmbeddingModels(w http.ResponseWriter, req *http.Request, selector *sourceembedding.Selector) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET destekleniyor.")
		return
	}
	models, err := selector.Models(req.Context())
	if err != nil {
		writeEmbeddingModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, models)
}

func writeEmbeddingModelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sourceembedding.ErrInvalidAccount), errors.Is(err, sourceembedding.ErrInvalidModel), errors.Is(err, sourceembedding.ErrIncompleteSetting):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, sourceembedding.ErrCatalogUnavailable):
		writeError(w, http.StatusBadGateway, sourceembedding.ErrCatalogUnavailable.Error())
	case errors.Is(err, sourceembedding.ErrBackendUnavailable):
		writeError(w, http.StatusBadGateway, sourceembedding.ErrBackendUnavailable.Error())
	default:
		writeError(w, http.StatusInternalServerError, sourceembedding.ErrSettingsUnavailable.Error())
	}
}
