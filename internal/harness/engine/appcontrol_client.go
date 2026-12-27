package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/harness/tools"
)

const (
	appControlTimeout = 5 * time.Second
	appControlMaxBody = 4 << 20
)

// DashboardAppControl is the dashboard-backend client behind the D11
// app-control tools. It decodes into the whitelisted tools.AppChat /
// tools.AppProject shapes, so fields the tools must not expose (message text,
// CLI session ids, project instructions, repo paths) are dropped here and
// never reach a tool result.
type DashboardAppControl struct {
	baseURL     string
	bearerToken string
	client      *http.Client
}

// NewDashboardAppControl returns a bounded HTTP client for the dashboard.
func NewDashboardAppControl(baseURL, bearerToken string) *DashboardAppControl {
	return &DashboardAppControl{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), bearerToken: bearerToken, client: http.DefaultClient}
}

var errAppControlUnavailable = errors.New("dashboard erişilemiyor")

func (c *DashboardAppControl) do(ctx context.Context, method, path string, body any, out any) error {
	if c == nil || c.baseURL == "" {
		return errAppControlUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, appControlTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return errAppControlUnavailable
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return errAppControlUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		// A little of the body, for the one caller that reads a refusal's code.
		body, _ := io.ReadAll(io.LimitReader(res.Body, appControlErrBody))
		return &appControlStatusError{status: res.StatusCode, body: body}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, appControlMaxBody)).Decode(out)
}

// appControlErrBody bounds how much of an error answer is kept.
const appControlErrBody = 8 << 10

// appControlStatusError is a non-2xx answer; its text is the status alone, so
// nothing of the body reaches a log line or a result by accident.
type appControlStatusError struct {
	status int
	body   []byte
}

func (e *appControlStatusError) Error() string { return fmt.Sprintf("dashboard HTTP %d", e.status) }

// ListChats implements tools.AppControlBackend.
func (c *DashboardAppControl) ListChats(ctx context.Context) ([]tools.AppChat, error) {
	var rows []tools.AppChat
	if err := c.do(ctx, http.MethodGet, "/chat/sessions", nil, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListProjects implements tools.AppControlBackend.
func (c *DashboardAppControl) ListProjects(ctx context.Context) ([]tools.AppProject, error) {
	var rows []tools.AppProject
	if err := c.do(ctx, http.MethodGet, "/chat-projects", nil, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// MoveChatToProject sends exactly one field. approval_mode and every other
// session setting are out of reach of this client.
func (c *DashboardAppControl) MoveChatToProject(ctx context.Context, chatID int, projectID *int) (tools.AppChat, error) {
	var row tools.AppChat
	body := map[string]any{"chat_project_id": projectID}
	if err := c.do(ctx, http.MethodPatch, "/chat/sessions/"+strconv.Itoa(chatID), body, &row); err != nil {
		return tools.AppChat{}, err
	}
	return row, nil
}

// ListRules implements tools.AutomationBackend (H7.2a): GET /rules, decoded
// into the whitelisted tools.AutomationRule, so a rule's prompt, sources and
// pre-approvals are dropped here and never reach CronList.
func (c *DashboardAppControl) ListRules(ctx context.Context) ([]tools.AutomationRule, error) {
	var rows []tools.AutomationRule
	if err := c.do(ctx, http.MethodGet, "/rules", nil, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// CreateRule implements tools.AutomationBackend (H7.2b): POST /rules. A 4xx
// is the service refusing the request: a *tools.AutomationRefusal with the
// body's limit code (empty when it gave none). Only the code and the raw body
// for logs are kept; a 5xx or a network failure stays a plain error, so the
// model is told apart "refused" from "unreachable".
func (c *DashboardAppControl) CreateRule(ctx context.Context, n tools.NewAutomation) (tools.AutomationRule, error) {
	var row tools.AutomationRule
	err := c.do(ctx, http.MethodPost, "/rules", n, &row)
	var status *appControlStatusError
	if errors.As(err, &status) && status.status >= 400 && status.status < 500 {
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(status.body, &body)
		return tools.AutomationRule{}, &tools.AutomationRefusal{Code: body.Code, Raw: string(status.body)}
	}
	if err != nil {
		return tools.AutomationRule{}, err
	}
	return row, nil
}

// GetRule implements tools.AutomationBackend: GET /rules/:id, decoded into the
// whitelisted shape; a missing rule is tools.ErrAutomationNotFound.
func (c *DashboardAppControl) GetRule(ctx context.Context, id int) (tools.AutomationRule, error) {
	if id < 1 {
		return tools.AutomationRule{}, tools.ErrAutomationNotFound
	}
	var row tools.AutomationRule
	if err := c.do(ctx, http.MethodGet, "/rules/"+strconv.Itoa(id), nil, &row); err != nil {
		return tools.AutomationRule{}, notFoundOr(err)
	}
	return row, nil
}

// DeleteRule implements tools.AutomationBackend: DELETE /rules/:id.
func (c *DashboardAppControl) DeleteRule(ctx context.Context, id int) error {
	if id < 1 {
		return errors.New("geçersiz otomasyon kimliği")
	}
	return notFoundOr(c.do(ctx, http.MethodDelete, "/rules/"+strconv.Itoa(id), nil, nil))
}

// ListPlugins implements tools.PluginBackend (H8.2-4): GET /plugins, decoded
// into the whitelisted tools.InstalledPlugin, so a plugin's description,
// version and counts are dropped here and never reach the tool.
func (c *DashboardAppControl) ListPlugins(ctx context.Context) ([]tools.InstalledPlugin, error) {
	var rows []tools.InstalledPlugin
	if err := c.do(ctx, http.MethodGet, "/plugins", nil, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// PluginSummary implements tools.PluginBackend: GET /plugins/:id/summary, names
// and ids only. The id is path-escaped; a missing plugin is
// tools.ErrPluginNotFound.
func (c *DashboardAppControl) PluginSummary(ctx context.Context, id string) (tools.PluginSummary, error) {
	var sum tools.PluginSummary
	err := c.do(ctx, http.MethodGet, "/plugins/"+url.PathEscape(id)+"/summary", nil, &sum)
	var status *appControlStatusError
	if errors.As(err, &status) && status.status == http.StatusNotFound {
		return tools.PluginSummary{}, tools.ErrPluginNotFound
	}
	if err != nil {
		return tools.PluginSummary{}, err
	}
	return sum, nil
}

// ListMarketplaces implements tools.PluginBackend (H8.2-5b): GET
// /plugins/marketplaces, the saved snapshot of the plugin lists, decoded into
// the whitelisted tools.ListedMarketplace (nothing is refreshed by reading it).
func (c *DashboardAppControl) ListMarketplaces(ctx context.Context) ([]tools.ListedMarketplace, error) {
	var rows []tools.ListedMarketplace
	if err := c.do(ctx, http.MethodGet, "/plugins/marketplaces", nil, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func notFoundOr(err error) error {
	var status *appControlStatusError
	if errors.As(err, &status) && status.status == http.StatusNotFound {
		return tools.ErrAutomationNotFound
	}
	return err
}
