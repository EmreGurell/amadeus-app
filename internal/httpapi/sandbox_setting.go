package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
)

// SandboxSettingView is what GET /v1/harness/sandbox answers (H5.2e): the Bash
// cage's mode in force, whether a cage can be built on this machine at all
// (probed once, at gateway start, whatever the mode), and where the mode came
// from.
type SandboxSettingView struct {
	Mode              string `json:"mode"`
	Available         bool   `json:"available"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
	Platform          string `json:"platform"`
	Keychain          string `json:"keychain"`
	Source            string `json:"source"`
	// Network is what commands reach on the internet while the cage is on
	// (H5.2c): "open", or "sites" for Sites and DefaultSites only.
	Network      string   `json:"network"`
	Sites        []string `json:"sites"`
	DefaultSites []string `json:"default_sites"`
}

// SandboxSettingRefusal is the setting refusing a mode for a reason the person
// can be told (409): the cage cannot be built here for strict, the gateway
// passes its whole environment to commands.
type SandboxSettingRefusal struct{ Message string }

func (e *SandboxSettingRefusal) Error() string { return e.Message }

// SandboxSettings is what the endpoint needs of the gateway's cage setting.
type SandboxSettings interface {
	View() SandboxSettingView
	// Apply saves mode and puts it in force from the next command. who is the
	// kind of caller, for the audit line.
	Apply(mode, who string) (SandboxSettingView, error)
	// ApplyNetwork limits the commands to the list ("sites") or not ("open").
	ApplyNetwork(network, who string) (SandboxSettingView, error)
	// ApplySite puts a site, as the person typed it, on the list or takes it off.
	ApplySite(site string, allowed bool, who string) (SandboxSettingView, error)
}

// WithBashSandboxSettings turns on GET and PUT /v1/harness/sandbox. Without it
// the route does not exist (404), which is also what an older gateway answers.
func WithBashSandboxSettings(s SandboxSettings) HandlerOption {
	return func(config *handlerConfig) { config.sandboxSettings = s }
}

// handleSandboxSetting serves the Bash cage's setting. Owner only, like the
// chat journal's routes: a request carrying a paired device's id (a phone) is
// refused for both methods, so a device can neither read nor switch the cage.
func handleSandboxSetting(w http.ResponseWriter, req *http.Request, s SandboxSettings) {
	if values := req.Header.Values(deviceIDHeader); len(values) > 0 {
		if _, err := deviceOwner(req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid device id")
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "owner only", "code": "owner_only"})
		return
	}
	switch req.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.View())
	case http.MethodPut:
		dec := json.NewDecoder(io.LimitReader(req.Body, 16<<10))
		dec.DisallowUnknownFields()
		var body struct {
			Mode    *string `json:"mode"`
			Network *string `json:"network"`
			Site    *string `json:"site"`
			Allowed *bool   `json:"allowed"`
		}
		var view SandboxSettingView
		err := dec.Decode(&body)
		if err == nil && dec.More() {
			err = errors.New("more than one value")
		}
		one := func(others ...bool) bool { return err == nil && !slices.Contains(others, true) }
		switch {
		case body.Mode != nil && one(body.Network != nil, body.Site != nil, body.Allowed != nil) && slices.Contains([]string{"off", "auto", "strict"}, *body.Mode):
			view, err = s.Apply(*body.Mode, "owner")
		case body.Network != nil && one(body.Mode != nil, body.Site != nil, body.Allowed != nil) && slices.Contains([]string{"open", "sites"}, *body.Network):
			view, err = s.ApplyNetwork(*body.Network, "owner")
		case body.Site != nil && body.Allowed != nil && one(body.Mode != nil, body.Network != nil):
			view, err = s.ApplySite(*body.Site, *body.Allowed, "owner")
		default:
			writeError(w, http.StatusBadRequest, `body must be {"mode": "off" | "auto" | "strict"}, {"network": "open" | "sites"} or {"site": "example.com", "allowed": true | false}`)
			return
		}
		var refusal *SandboxSettingRefusal
		switch {
		case errors.As(err, &refusal):
			writeError(w, http.StatusConflict, refusal.Message)
		case err != nil:
			writeError(w, http.StatusInternalServerError, err.Error())
		default:
			writeJSON(w, http.StatusOK, view)
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, http.StatusMethodNotAllowed, "only GET and PUT are supported")
	}
}
