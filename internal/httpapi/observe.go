package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/mcpclient"
	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	observeTimeout     = 20 * time.Second
	maxObserveToolName = 200
)

type observeSession interface {
	CallTool(ctx context.Context, name string, arguments any) (*mcp.CallToolResult, error)
	Close() error
}

var observeDial = func(ctx context.Context, skillID string, connection map[string]any) (observeSession, error) {
	return mcpclient.Dial(ctx, skillID, connection)
}

type observeRequest struct {
	SkillID    string         `json:"skill_id"`
	Connection map[string]any `json:"connection"`
	Tool       string         `json:"tool"`
	Arguments  any            `json:"arguments"`
}

type observeResponse struct {
	IsError    bool            `json:"is_error"`
	Text       string          `json:"text,omitempty"`
	Structured json.RawMessage `json:"structured,omitempty"`
}

func handleSkillObserve(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	body, ok := decodeObserveRequest(w, req)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), observeTimeout)
	defer cancel()
	resp, errMsg := runObserve(ctx, body)
	if errMsg != "" {
		writeError(w, http.StatusBadGateway, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func decodeObserveRequest(w http.ResponseWriter, req *http.Request) (observeRequest, bool) {
	var body observeRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return observeRequest{}, false
	}
	if strings.TrimSpace(body.SkillID) == "" {
		writeError(w, http.StatusBadRequest, "skill_id is required")
		return observeRequest{}, false
	}
	if body.Connection == nil {
		writeError(w, http.StatusBadRequest, "connection is required")
		return observeRequest{}, false
	}
	body.Tool = strings.TrimSpace(body.Tool)
	if body.Tool == "" || len(body.Tool) > maxObserveToolName {
		writeError(w, http.StatusBadRequest, "tool is required")
		return observeRequest{}, false
	}
	return body, true
}

func runObserve(ctx context.Context, body observeRequest) (observeResponse, string) {
	sess, err := observeDial(ctx, body.SkillID, skills.RuntimeConnection(body.Connection))
	if err != nil {
		return observeResponse{}, "mcp dial failed"
	}
	defer sess.Close()
	args := body.Arguments
	if args == nil {
		args = map[string]any{}
	}
	res, err := sess.CallTool(ctx, body.Tool, args)
	if err != nil {
		return observeResponse{}, "mcp call failed"
	}
	converted, err := mcpclient.ToToolResult(res)
	if err != nil {
		return observeResponse{}, "mcp result failed"
	}
	return observeResponse{
		IsError:    converted.IsError,
		Text:       converted.Output,
		Structured: converted.StructuredContent,
	}, ""
}
