package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"amadeus/internal/vaultsearch"
)

const (
	vaultSearchMaxQueryRunes = 500
	vaultSearchDefaultLimit  = 10
	vaultSearchMaxLimit      = 50
	vaultSearchMaxBodyBytes  = 8 << 10
)

// WithVaultSearch serves POST /v1/vault/search with semantic matching; without
// it the same endpoint answers with keyword matching only.
func WithVaultSearch(service *vaultsearch.Service) HandlerOption {
	return func(c *handlerConfig) { c.vaultSearch = service }
}

type vaultSearchRequest struct {
	Q     string `json:"q"`
	Limit *int   `json:"limit"`
	Scope string `json:"scope"`
}

func handleVaultSearch(w http.ResponseWriter, req *http.Request, service *vaultsearch.Service) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body vaultSearchRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, vaultSearchMaxBodyBytes))
	if err := decoder.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid vault search request")
		return
	}
	query := strings.TrimSpace(body.Q)
	if query == "" || utf8.RuneCountInString(query) > vaultSearchMaxQueryRunes {
		writeError(w, http.StatusBadRequest, "q must be 1 to 500 characters")
		return
	}
	limit := vaultSearchDefaultLimit
	if body.Limit != nil {
		limit = *body.Limit
	}
	if limit < 1 || limit > vaultSearchMaxLimit {
		writeError(w, http.StatusBadRequest, "limit must be between 1 and 50")
		return
	}
	response, err := service.Search(req.Context(), vaultsearch.Request{Q: query, Limit: limit, Scope: body.Scope})
	switch {
	case errors.Is(err, vaultsearch.ErrInvalidScope):
		writeError(w, http.StatusBadRequest, "scope must be a vault folder or note")
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "vault_search_unavailable")
	default:
		writeJSON(w, http.StatusOK, response)
	}
}

func handleVaultSearchStatus(w http.ResponseWriter, req *http.Request, service *vaultsearch.Service) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	writeJSON(w, http.StatusOK, service.Status())
}
