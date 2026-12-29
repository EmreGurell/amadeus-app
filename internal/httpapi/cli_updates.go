package httpapi

import (
	"context"
	"encoding/json"
	"net/http"

	"amadeus/internal/cliupdate"
)

// CLIUpdater is what the CLI update endpoints need of the updater.
type CLIUpdater interface {
	Status() []cliupdate.Status
	CheckNow(ctx context.Context) []cliupdate.Status
	Install(ctx context.Context, tool string) ([]cliupdate.Status, error)
}

// WithCLIUpdater turns on GET /v1/cli-updates and POST /v1/cli-updates/check.
// Without it the first reports the feature off and the second answers 409.
func WithCLIUpdater(updater CLIUpdater) HandlerOption {
	return func(config *handlerConfig) { config.cliUpdater = updater }
}

type cliUpdatesResponse struct {
	Enabled bool               `json:"enabled"`
	Tools   []cliupdate.Status `json:"tools"`
}

func cliUpdatesBody(enabled bool, tools []cliupdate.Status) cliUpdatesResponse {
	if tools == nil {
		tools = []cliupdate.Status{}
	}
	return cliUpdatesResponse{Enabled: enabled, Tools: tools}
}

func handleCLIUpdates(w http.ResponseWriter, req *http.Request, updater CLIUpdater) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if updater == nil {
		writeJSON(w, http.StatusOK, cliUpdatesBody(false, nil))
		return
	}
	writeJSON(w, http.StatusOK, cliUpdatesBody(true, updater.Status()))
}

func handleCLIUpdatesCheck(w http.ResponseWriter, req *http.Request, updater CLIUpdater) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if updater == nil {
		writeError(w, http.StatusConflict, "otomatik CLI güncellemesi kapalı")
		return
	}
	writeJSON(w, http.StatusOK, cliUpdatesBody(true, updater.CheckNow(req.Context())))
}

// handleCLIUpdatesInstall runs the vendor's installer for one tool. The request
// names the tool and never a command.
func handleCLIUpdatesInstall(w http.ResponseWriter, req *http.Request, updater CLIUpdater) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if updater == nil {
		writeError(w, http.StatusConflict, "otomatik CLI güncellemesi kapalı")
		return
	}
	var body struct {
		Tool string `json:"tool"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	tools, err := updater.Install(req.Context(), body.Tool)
	if err != nil {
		writeError(w, http.StatusConflict, "Bu program buradan güncellenemiyor")
		return
	}
	writeJSON(w, http.StatusOK, cliUpdatesBody(true, tools))
}
