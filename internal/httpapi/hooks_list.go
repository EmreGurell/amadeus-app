package httpapi

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/harness/hooks"
	"amadeus/internal/redact"
)

// maxListedCommand is the longest command, in runes, the listing carries.
const maxListedCommand = 200

// HooksListView is what GET /v1/harness/hooks answers (H8.1c).
type HooksListView struct {
	Path        string       `json:"path"`
	Exists      bool         `json:"exists"`
	Error       string       `json:"error"` // why the whole file could not be read
	Hooks       []ListedHook `json:"hooks"`
	Invalid     []string     `json:"invalid"`
	Unsupported []string     `json:"unsupported"`
}

// ListedHook is one loaded hook as shown to the owner.
type ListedHook struct {
	Name           string  `json:"name"`
	Event          string  `json:"event"`
	Matcher        string  `json:"matcher"`
	Command        string  `json:"command"` // masked and shortened
	TimeoutSeconds float64 `json:"timeout_seconds"`
	OnFailure      string  `json:"on_failure"` // "block" or empty
}

// WithHooksFile turns on GET /v1/harness/hooks for the hook file at path.
// Without it (or with an empty path) the route does not exist (404), which is
// also what an older gateway answers.
func WithHooksFile(path string) HandlerOption {
	return func(config *handlerConfig) { config.hooksFile = path }
}

// handleHooksList reads the hook file and runs nothing. Owner only, like the
// cage setting: a request carrying a paired device's id is refused.
func handleHooksList(w http.ResponseWriter, req *http.Request, path string) {
	if values := req.Header.Values(deviceIDHeader); len(values) > 0 {
		if _, err := deviceOwner(req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid device id")
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "owner only", "code": "owner_only"})
		return
	}
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	writeJSON(w, http.StatusOK, hooksListView(path))
}

func hooksListView(path string) HooksListView {
	view := HooksListView{Path: tildeHome(path), Hooks: []ListedHook{}, Invalid: []string{}, Unsupported: []string{}}
	file, err := hooks.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return view
	}
	view.Exists = true
	if err != nil {
		view.Error = err.Error()
		return view
	}
	for _, h := range file.Hooks {
		listed := ListedHook{Name: h.Name, Event: h.Event, Matcher: h.Matcher, Command: redact.Text(h.Command), TimeoutSeconds: h.Timeout.Seconds()}
		if listed.Matcher == "" && h.Event != hooks.EventStop {
			listed.Matcher = "*"
		}
		// Masked before the cut, so half a secret cannot slip past the patterns.
		if r := []rune(listed.Command); len(r) > maxListedCommand {
			listed.Command = string(r[:maxListedCommand]) + "…"
		}
		if h.BlockOnFailure {
			listed.OnFailure = "block"
		}
		view.Hooks = append(view.Hooks, listed)
	}
	view.Invalid = append(view.Invalid, file.Invalid...)
	view.Unsupported = append(view.Unsupported, file.Unsupported...)
	return view
}

// tildeHome writes the user's home directory in path as ~.
func tildeHome(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}
