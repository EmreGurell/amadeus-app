package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"amadeus/internal/browser"
)

// What the owner closed to the bots' browser (H9.1d-2): GET /v1/browser/rules,
// and PUT with one change: a site closed or opened, or a bot given the browser
// or not. The owner's alone.

const browserRulesCapability = "browser.rules"

type browserRules interface {
	Rules() (browser.Rules, error)
	BlockSite(site string, blocked bool) error
	AllowAgent(agent string, allowed bool) error
}

func serveBrowserRules(w http.ResponseWriter, req *http.Request, b browserRules) {
	if !ownerOnly(w, req) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var err error
	switch req.Method {
	case http.MethodGet:
	case http.MethodPut:
		var body struct {
			Site    string `json:"site"`
			Blocked *bool  `json:"blocked"`
			Agent   string `json:"agent"`
			Allowed *bool  `json:"allowed"`
		}
		bad := decodeGoalRequest(req, &body) != nil || (body.Site == "") == (body.Agent == "") || (body.Site == "") != (body.Blocked == nil) || (body.Agent == "") != (body.Allowed == nil)
		if bad || len(body.Agent) > 200 || strings.TrimSpace(body.Agent) != body.Agent {
			writeError(w, http.StatusBadRequest, "Geçersiz istek")
			return
		}
		if body.Site != "" {
			err = b.BlockSite(body.Site, *body.Blocked)
		} else {
			err = b.AllowAgent(body.Agent, *body.Allowed)
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve PUT destekleniyor")
		return
	}
	var rules browser.Rules
	if err == nil {
		rules, err = b.Rules()
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, rules)
	case errors.Is(err, browser.ErrBadSite):
		writeError(w, http.StatusBadRequest, "Geçerli bir site yaz, örneğin ornek.com")
	case errors.Is(err, browser.ErrRulesFull):
		writeError(w, http.StatusConflict, "Liste dolu")
	case errors.Is(err, browser.ErrRules):
		writeError(w, http.StatusConflict, "Tarayıcı kuralları okunamadı; botların tarayıcısı bu yüzden kapalı")
	default:
		writeError(w, http.StatusInternalServerError, "Kaydedilemedi")
	}
}
