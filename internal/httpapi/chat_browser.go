package httpapi

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/browser"
	"amadeus/internal/redact"
)

// The owner's side of a chat's browser page (H9.1c): GET /v1/chat/browser says
// what is open (frame=1: with a picture of it; after=<mark of the last answer>:
// once something changed), POST takes the page over, does what the person does in
// it, gives it back or closes it. What is typed goes to the page and nowhere
// else: not into the log, not into an answer.

// chatBrowserCapability is GET /v1/meta's name for the route.
const chatBrowserCapability = "chat.browser"

// chatBrowserStepTimeout is how long a take-over waits for the bot's step.
const chatBrowserStepTimeout = 45 * time.Second

// chatBrowser is browser.Service, or a test's.
type chatBrowser interface {
	Live(ctx context.Context, chat string, picture bool) browser.Live
	Watch(ctx context.Context, chat, after string) browser.Live
	Take(ctx context.Context, chat string) error
	Release(ctx context.Context, chat string) error
	End(ctx context.Context, chat string) error
	Resize(ctx context.Context, chat string, height int) error
	Act(ctx context.Context, chat, turn string, inputs []browser.Input) error
	Remember(ctx context.Context, chat string) (string, error)
}

func browserLive(d *HarnessDeps) chatBrowser {
	if d == nil || d.Engine == nil || d.Engine.Browser == nil || d.Engine.Browser.Service == nil {
		return nil
	}
	return d.Engine.Browser.Service
}

// browserSession: a chat, or a sub-agent of one (H9.1f: "<room>.<agent>", with a
// page of its own).
func browserSession(id string) bool {
	return validChatPlanSession(id) || strings.Contains(id, ".")
}

func serveChatBrowser(w http.ResponseWriter, req *http.Request, sessions *ChatStreamSessions, b chatBrowser) {
	if !ownerOnly(w, req) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch req.Method {
	case http.MethodGet:
		id, ok := chatSessionParam(w, req, sessions)
		if !ok {
			return
		}
		if !browserSession(id) {
			writeError(w, http.StatusBadRequest, "Tarayıcı yalnız sohbet oturumlarında var")
			return
		}
		q := req.URL.Query()
		if q.Get("frame") == "1" && q.Has("after") {
			writeJSON(w, http.StatusOK, chatBrowserBody(id, b.Watch(req.Context(), id, q.Get("after"))))
			return
		}
		writeJSON(w, http.StatusOK, chatBrowserBody(id, b.Live(req.Context(), id, q.Get("frame") == "1")))
	case http.MethodPost:
		var body struct {
			SessionID string          `json:"session_id"`
			Action    string          `json:"action"`
			Turn      string          `json:"turn"`
			Height    int             `json:"height"`
			Inputs    []browser.Input `json:"inputs"`
		}
		if err := decodeGoalRequest(req, &body); err != nil {
			writeError(w, http.StatusBadRequest, "Geçersiz tarayıcı isteği")
			return
		}
		if !browserSession(body.SessionID) {
			writeError(w, http.StatusBadRequest, "Tarayıcı yalnız sohbet oturumlarında var")
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), chatBrowserStepTimeout)
		defer cancel()
		var err error
		switch body.Action {
		case "take":
			err = b.Take(ctx, body.SessionID)
		case "release":
			err = b.Release(ctx, body.SessionID)
		case "close":
			err = b.End(ctx, body.SessionID)
		case "remember": // the login of the site the page is on (H9.1d)
			_, err = b.Remember(ctx, body.SessionID)
		case "size": // fits the page to where it is watched
			err = b.Resize(ctx, body.SessionID, body.Height)
		case "input":
			err = b.Act(ctx, body.SessionID, body.Turn, body.Inputs)
		default:
			writeError(w, http.StatusBadRequest, "action take, release, close, remember, size ya da input olmalı")
			return
		}
		if err != nil {
			status, text := chatBrowserFailure(err)
			writeError(w, status, text)
			return
		}
		writeJSON(w, http.StatusOK, chatBrowserBody(body.SessionID, b.Live(ctx, body.SessionID, false)))
	default:
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve POST destekleniyor")
	}
}

func chatBrowserFailure(err error) (int, string) {
	switch {
	case errors.Is(err, browser.ErrNoPage), errors.Is(err, browser.ErrGone):
		return http.StatusNotFound, "Bu sohbette açık tarayıcı sayfası yok"
	case errors.Is(err, browser.ErrNotHuman):
		return http.StatusConflict, "Tarayıcının kontrolü sende değil"
	case errors.Is(err, browser.ErrOffLimits):
		return http.StatusConflict, "Bu siteyi Ayarlar, Güvenlik'ten botun tarayıcısına kapattın"
	case errors.Is(err, browser.ErrRules):
		return http.StatusConflict, "Tarayıcı kuralları okunamadı"
	case errors.Is(err, browser.ErrNoLogin), errors.Is(err, browser.ErrNothing), errors.Is(err, browser.ErrWindow), errors.Is(err, browser.ErrTooMany), errors.Is(err, browser.ErrLoginsLocked):
		return http.StatusConflict, err.Error()
	case errors.Is(err, browser.ErrInput), errors.Is(err, browser.ErrBadURL), errors.Is(err, browser.ErrNoHistory):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, browser.ErrLoadTimeout), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return http.StatusGatewayTimeout, "Tarayıcı zamanında yanıt vermedi"
	}
	return http.StatusBadGateway, clipRunes(redact.Text(err.Error()), 200)
}

func chatBrowserBody(id string, v browser.Live) map[string]any {
	out := map[string]any{
		"session_id": id, "open": v.Open, "control": v.Control, "turn": v.Turn, "busy": v.Busy, "url": v.URL, "title": v.Title, "window": v.Window,
		"width": v.Width, "height": v.Height, "dialog": v.Dialog,
		"site": v.Site, "saved": v.Saved, "signed_in": v.SignedIn,
	}
	if len(v.Image) > 0 {
		out["image"] = base64.StdEncoding.EncodeToString(v.Image)
	}
	if v.Mark != "" {
		out["mark"] = v.Mark
	}
	return out
}
