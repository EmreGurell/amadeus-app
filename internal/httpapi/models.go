package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
)

const (
	claudeLoginRequiredMessage         = "Claude hesabının girişi gerekli"
	accountConfigDirUnavailableMessage = "Seçili hesabın config dizini bu makinede bulunamadı"
)

type modelsResponse struct {
	Models    []modelcatalog.Model `json:"models"`
	AccountID string               `json:"account_id"`
}

func handleModels(w http.ResponseWriter, req *http.Request, table *accounts.Table, catalog *modelcatalog.Catalog) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	brand := req.URL.Query().Get("brand")
	if !accounts.BridgeCLIBrand(brand) && brand != "ollama" && !accounts.NativeOnlyBrand(brand) {
		writeError(w, http.StatusBadRequest, "brand must be claude, codex, antigravity, ollama or an OpenAI compatible provider")
		return
	}
	account, ok := selectModelAccount(table, brand, req.URL.Query().Get("account_id"))
	if !ok {
		writeError(w, http.StatusNotFound, "active account not found")
		return
	}
	models, err := catalog.List(req.Context(), account)
	if err != nil {
		writeModelCatalogError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, modelsResponse{Models: models, AccountID: account.ID})
}

func selectModelAccount(table *accounts.Table, brand, accountID string) (accounts.Account, bool) {
	if table == nil {
		return accounts.Account{}, false
	}
	if strings.TrimSpace(accountID) != "" {
		account, ok := table.Resolve(accountID)
		return account, ok && account.Active && account.Brand == brand
	}
	active := table.ByBrand(brand)
	if len(active) == 0 {
		return accounts.Account{}, false
	}
	return active[0], true
}

func writeModelCatalogError(w http.ResponseWriter, err error) {
	var refused *modelcatalog.ChatModelsHTTPError
	var unreachable net.Error
	switch {
	case errors.Is(err, modelcatalog.ErrClaudeLoginRequired):
		writeError(w, http.StatusConflict, claudeLoginRequiredMessage)
	case errors.Is(err, accounts.ErrNoConfigDir):
		writeError(w, http.StatusConflict, accountConfigDirUnavailableMessage)
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusBadGateway, "Model kataloğu zaman aşımına uğradı")
	case errors.Is(err, accounts.ErrKeyEndpoint):
		writeError(w, http.StatusBadGateway, accounts.ErrKeyEndpoint.Error())
	case errors.Is(err, modelcatalog.ErrChatModelsKey):
		writeError(w, http.StatusBadGateway, "Hesabın API anahtarı okunamadı")
	case errors.As(err, &refused) && (refused.Status == http.StatusUnauthorized || refused.Status == http.StatusForbidden):
		// Not 409: that one means a CLI login to repeat.
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Sağlayıcı API anahtarını kabul etmedi (HTTP %d)", refused.Status))
	case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
		writeError(w, http.StatusBadGateway, "Bu uç model listesi vermiyor (HTTP 404); taban URL'yi denetleyin ya da modeli elle yazın")
	case errors.As(err, &refused):
		writeError(w, http.StatusBadGateway, fmt.Sprintf("Sağlayıcı model listesini vermedi (HTTP %d)", refused.Status))
	case errors.As(err, &unreachable):
		writeError(w, http.StatusBadGateway, "Sağlayıcıya ulaşılamadı")
	default:
		writeError(w, http.StatusBadGateway, "Model kataloğu alınamadı")
	}
}
