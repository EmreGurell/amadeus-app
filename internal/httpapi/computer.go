package httpapi

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"

	"amadeus/internal/computer"
	"amadeus/internal/harness/engine"
)

// EnableComputer turns the Computer tools on (the gateway's -computer, H9.1g);
// macOS only. Called once at start, before any turn is built.
func (d *HarnessDeps) EnableComputer(dir string) {
	if d == nil || d.Engine == nil || runtime.GOOS != "darwin" {
		return
	}
	go computer.Sweep(dir) // drivers of a gateway that died
	d.Engine.Computer = &engine.ComputerDeps{Dir: dir, Service: computer.New(computer.Config{Dir: dir})}
}

// StopComputer ends the driver. A no-op when it is off.
func StopComputer(d *HarnessDeps) {
	if d != nil && d.Engine != nil && d.Engine.Computer != nil && d.Engine.Computer.Service != nil {
		d.Engine.Computer.Service.Close()
	}
}

// What the owner allows on this Mac: GET /v1/computer/rules, PUT with one
// change (an app's level, or a bot given the computer or not), and GET
// /v1/computer/apps, the apps there are to choose from. The owner's alone.

const computerRulesCapability = "computer.rules"

type computerRules interface {
	Rules() (computer.Rules, error)
	SetApp(ctx context.Context, bundle string, level computer.Level) error
	AllowAgent(agent string, allowed bool) error
	Installed(ctx context.Context) ([]computer.App, error)
}

type computerRulesResponse struct {
	computer.Rules
	// Problem is why the driver cannot be used; empty when it can.
	Problem string `json:"problem"`
}

func serveComputerApps(w http.ResponseWriter, req *http.Request, c computerRules) {
	if !ownerOnly(w, req) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET destekleniyor")
		return
	}
	apps, err := c.Installed(req.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Uygulamalar okunamadı")
		return
	}
	if apps == nil {
		apps = []computer.App{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

func serveComputerRules(w http.ResponseWriter, req *http.Request, c computerRules, check func(context.Context) error) {
	if !ownerOnly(w, req) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var err error
	switch req.Method {
	case http.MethodGet:
	case http.MethodPut:
		var body struct {
			App     string  `json:"app"`
			Level   *string `json:"level"`
			Agent   string  `json:"agent"`
			Allowed *bool   `json:"allowed"`
		}
		bad := decodeGoalRequest(req, &body) != nil || (body.App == "") == (body.Agent == "") || (body.App == "") != (body.Level == nil) || (body.Agent == "") != (body.Allowed == nil)
		level := computer.Ask
		if !bad && body.Level != nil && *body.Level != "ask" {
			level = computer.Level(*body.Level)
			bad = level != computer.View && level != computer.Control && level != computer.Blocked
		}
		if bad || len(body.App) > 200 || len(body.Agent) > 200 || strings.TrimSpace(body.Agent) != body.Agent {
			writeError(w, http.StatusBadRequest, "Geçersiz istek")
			return
		}
		if body.App != "" {
			err = c.SetApp(req.Context(), body.App, level)
		} else {
			err = c.AllowAgent(body.Agent, *body.Allowed)
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve PUT destekleniyor")
		return
	}
	var res computerRulesResponse
	if err == nil {
		res.Rules, err = c.Rules()
	}
	switch {
	case err == nil:
		if problem := check(req.Context()); problem != nil {
			res.Problem = problem.Error()
		}
		writeJSON(w, http.StatusOK, res)
	case errors.Is(err, computer.ErrNoApp):
		writeError(w, http.StatusNotFound, "Uygulama bulunamadı")
	case errors.Is(err, computer.ErrClosedApp):
		writeError(w, http.StatusConflict, "Bu uygulama her zaman kapalıdır")
	case errors.Is(err, computer.ErrRulesFull):
		writeError(w, http.StatusConflict, "Liste dolu")
	case errors.Is(err, computer.ErrRules):
		writeError(w, http.StatusConflict, "Bilgisayar kuralları okunamadı; bilgisayar kullanımı bu yüzden kapalı")
	default:
		writeError(w, http.StatusInternalServerError, "Kaydedilemedi")
	}
}
