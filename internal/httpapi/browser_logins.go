package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"amadeus/internal/browser"
)

// The logins the bot's browser remembers (H9.1d), for the settings: GET
// /v1/browser/logins lists them without their contents, PUT lets a bot use one or
// no longer, and changes whether they ask, DELETE forgets one (site=…) or all (all=1). Saving
// one is POST /v1/chat/browser's "remember". The owner's alone.

const browserLoginsCapability = "browser.logins"

type browserLogins interface {
	Logins() ([]browser.Login, error)
	SetLogin(site string, ask *bool, agent string, allowed bool) error
	ForgetLogin(site string) error
}

func serveBrowserLogins(w http.ResponseWriter, req *http.Request, b browserLogins) {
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
			Ask     *bool  `json:"ask"`
			Agent   string `json:"agent"`
			Allowed *bool  `json:"allowed"`
		}
		if decodeGoalRequest(req, &body) != nil || body.Site == "" || (body.Agent == "") != (body.Allowed == nil) || (body.Ask == nil && body.Allowed == nil) ||
			len(body.Agent) > 200 || strings.TrimSpace(body.Agent) != body.Agent {
			writeError(w, http.StatusBadRequest, "Geçersiz istek")
			return
		}
		err = b.SetLogin(body.Site, body.Ask, body.Agent, body.Allowed != nil && *body.Allowed)
	case http.MethodDelete:
		site, all := req.URL.Query().Get("site"), req.URL.Query().Get("all") == "1"
		if (site == "") != all {
			writeError(w, http.StatusBadRequest, "site ya da all=1 ver")
			return
		}
		err = b.ForgetLogin(site)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET, PUT ve DELETE destekleniyor")
		return
	}
	var list []browser.Login
	if err == nil {
		list, err = b.Logins()
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"logins": list})
	case errors.Is(err, browser.ErrNoLogin):
		writeError(w, http.StatusNotFound, "Bu sitenin kayıtlı girişi yok")
	case errors.Is(err, browser.ErrLoginsLocked):
		writeError(w, http.StatusConflict, "Kayıtlı girişler açılamadı; anahtarlık kilitli olabilir")
	default:
		writeError(w, http.StatusInternalServerError, "Kaydedilemedi")
	}
}
