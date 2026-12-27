package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"amadeus/internal/agents"
	"amadeus/internal/sourcesummary"
)

const maxSummaryModelRequestBytes = 4 << 10

func WithSourceSummarySelector(selector *sourcesummary.Selector) HandlerOption {
	return func(config *handlerConfig) { config.sourceSummarySelector = selector }
}

func handleSourceSummaryModel(w http.ResponseWriter, req *http.Request, selector *sourcesummary.Selector) {
	if req.Method != http.MethodGet && req.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve PUT destekleniyor.")
		return
	}
	if req.Method == http.MethodPut {
		if selector.Store == nil {
			writeError(w, http.StatusServiceUnavailable, "Özet modeli ayar deposu yapılandırılmadı.")
			return
		}
		setting, err := decodeSummaryModel(w, req)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Hesap ve model geçerli metin alanları olarak birlikte belirtilmeli.")
			return
		}
		if err := selector.Configure(req.Context(), setting); err != nil {
			writeSummaryModelError(w, err)
			return
		}
	}
	selection, err := selector.Resolve(req.Context())
	if err != nil {
		writeSummaryModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, selection)
}

func decodeSummaryModel(w http.ResponseWriter, req *http.Request) (agents.SourceSummaryModel, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxSummaryModelRequestBytes))
	decoder.DisallowUnknownFields()
	var body struct {
		AccountID *string `json:"account_id"`
		Model     *string `json:"model"`
	}
	if err := decoder.Decode(&body); err != nil {
		return agents.SourceSummaryModel{}, err
	}
	if body.AccountID == nil || body.Model == nil {
		return agents.SourceSummaryModel{}, sourcesummary.ErrIncompleteSetting
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return agents.SourceSummaryModel{}, sourcesummary.ErrIncompleteSetting
	}
	return agents.SourceSummaryModel{AccountID: *body.AccountID, Model: *body.Model}, nil
}

func writeSummaryModelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sourcesummary.ErrInvalidAccount), errors.Is(err, sourcesummary.ErrInvalidModel),
		errors.Is(err, sourcesummary.ErrUnsafeAccount), errors.Is(err, sourcesummary.ErrIncompleteSetting):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, sourcesummary.ErrCatalogUnavailable):
		writeError(w, http.StatusBadGateway, sourcesummary.ErrCatalogUnavailable.Error())
	default:
		writeError(w, http.StatusInternalServerError, "Özet modeli ayarı okunamadı veya kaydedilemedi.")
	}
}
