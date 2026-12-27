package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"amadeus/internal/computer"
	"amadeus/internal/redact"
)

// The owner's side of a chat's computer use (H9.1h): GET /v1/chat/computer
// says what the bot is doing in which app, POST stops it, gives the app back,
// brings the app in front, or takes the chat's permissions back.

// chatComputerCapability is GET /v1/meta's name for the route.
const chatComputerCapability = "chat.computer"

// chatComputerStepTimeout is how long stopping waits for the step under way.
const chatComputerStepTimeout = 30 * time.Second

// chatComputer is computer.Service, or a test's.
type chatComputer interface {
	Live(chat string) computer.Live
	Take(ctx context.Context, chat string) error
	Release(ctx context.Context, chat string) error
	End(ctx context.Context, chat string) error
	Show(ctx context.Context, chat string) error
}

func serveChatComputer(w http.ResponseWriter, req *http.Request, sessions *ChatStreamSessions, c chatComputer) {
	if !ownerOnly(w, req) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	const only = "Bilgisayar kullanımı yalnız sohbet oturumlarında var"
	switch req.Method {
	case http.MethodGet:
		id, ok := chatSessionParam(w, req, sessions)
		if !ok {
			return
		}
		if !browserSession(id) {
			writeError(w, http.StatusBadRequest, only)
			return
		}
		writeJSON(w, http.StatusOK, chatComputerBody(id, c.Live(id)))
	case http.MethodPost:
		var body struct {
			SessionID string `json:"session_id"`
			Action    string `json:"action"`
		}
		if err := decodeGoalRequest(req, &body); err != nil {
			writeError(w, http.StatusBadRequest, "Geçersiz bilgisayar isteği")
			return
		}
		if !browserSession(body.SessionID) {
			writeError(w, http.StatusBadRequest, only)
			return
		}
		do := map[string]func(context.Context, string) error{"take": c.Take, "release": c.Release, "end": c.End, "show": c.Show}[body.Action]
		if do == nil {
			writeError(w, http.StatusBadRequest, "action take, release, end ya da show olmalı")
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), chatComputerStepTimeout)
		defer cancel()
		if err := do(ctx, body.SessionID); err != nil {
			status, text := chatComputerFailure(err)
			writeError(w, status, text)
			return
		}
		writeJSON(w, http.StatusOK, chatComputerBody(body.SessionID, c.Live(body.SessionID)))
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve POST destekleniyor")
	}
}

func chatComputerFailure(err error) (int, string) {
	switch {
	case errors.Is(err, computer.ErrNothingYet):
		return http.StatusNotFound, "Bu sohbette kullanılan bir uygulama yok"
	case errors.Is(err, computer.ErrNotRunning):
		return http.StatusConflict, "Uygulama artık açık değil"
	case errors.Is(err, computer.ErrHeld):
		return http.StatusConflict, "Uygulama sende; önce bota geri ver"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return http.StatusGatewayTimeout, "Bot başladığı adımı henüz bitirmedi"
	}
	return http.StatusBadGateway, clipRunes(redact.Text(err.Error()), 200)
}

func chatComputerBody(id string, v computer.Live) map[string]any {
	return map[string]any{
		"session_id": id, "open": v.Open, "control": v.Control, "busy": v.Busy, "waiting": v.Waiting,
		"app": v.App, "window": clipRunes(v.Window, 200), "doing": v.Doing, "done": v.Done, "name": clipRunes(redact.Text(v.Name), 200),
	}
}
