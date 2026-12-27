package httpapi

import (
	"context"
	"net/http"

	"amadeus/internal/cliupdate"
)

// CLIUpdater is what the CLI update endpoints need of the updater.
type CLIUpdater interface {
	Status() []cliupdate.Status
	CheckNow(ctx context.Context) []cliupdate.Status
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
