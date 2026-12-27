package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var errDashboardUnauthorized = errors.New("dashboard source unauthorized")

// dashboardAgentView mirrors the JSON shape of the dashboard-backend's
// GET /agents response (apps/dashboard/backend/src/agents/agents.service.ts's
// AgentView) field for field - every field Agent itself has. Unused fields
// (gateway_synced, created_at, updated_at) are decoded and discarded.
//
// OA-04 (2026-09-13 audit): this struct used to decode only 7 of Agent's
// fields (id/name/persona/task/brand/extra_args/skill_ids), so every restart
// silently reset every other field - engine, disabled, filesystem_access,
// account_id, timeout_seconds/max_turns among them - to its zero value in
// both the live Table and the cache SaveCache then wrote right after. The
// gateway's own PUT/POST /v1/agents handlers (internal/httpapi/httpapi.go)
// already decoded every field correctly - only this restart/bootstrap path
// had drifted. A JSON `null` for any field here unmarshals to that field's
// Go zero value without error (the stdlib's normal null-into-non-pointer
// behavior), so a nullable TS field needs no pointer type on this side.
type dashboardAgentView struct {
	ID                      string   `json:"id"`
	Name                    string   `json:"name"`
	Persona                 string   `json:"persona"`
	Task                    string   `json:"task"`
	Brand                   string   `json:"brand"`
	AccountID               string   `json:"account_id"`
	ExtraArgs               []string `json:"extra_args"`
	AllowLocalFallback      bool     `json:"allow_local_fallback"`
	Engine                  string   `json:"engine"`
	ApprovalMode            string   `json:"approval_mode"`
	SkillIDs                []string `json:"skill_ids"`
	AgentType               string   `json:"agent_type"`
	FilesystemAccess        string   `json:"filesystem_access"`
	WorkspaceMode           string   `json:"workspace_mode"`
	DelegationConfigured    bool     `json:"delegation_configured"`
	DelegationEnabled       bool     `json:"delegation_enabled"`
	DelegationAllowedAgents []string `json:"delegation_allowed_agents"`
	MemoryReadScopes        []string `json:"memory_read_scopes"`
	MemoryWritePolicy       string   `json:"memory_write_policy"`
	// MemoryIsolated (H4.1c): an older backend does not send it, which
	// decodes as false.
	MemoryIsolated     bool     `json:"memory_isolated"`
	SecretIDs          []string `json:"secret_ids"`
	Disabled           bool     `json:"disabled"`
	Model              string   `json:"model"`
	DelegationMaxDepth int      `json:"delegation_max_depth"`
	TimeoutSeconds     int      `json:"timeout_seconds"`
	MaxTurns           int      `json:"max_turns"`
}

// toAgent maps one dashboard row to the Table's own Agent shape - the single
// place both FetchFromDashboard's Table build and its round-trip test share,
// so the two can never drift the way bootstrap.go's mapping and its (former)
// absence of one did.
func (a dashboardAgentView) toAgent() Agent {
	return Agent{
		ID: a.ID, Name: a.Name, Persona: a.Persona, Task: a.Task, Brand: a.Brand,
		AccountID:          a.AccountID,
		ExtraArgs:          a.ExtraArgs,
		AllowLocalFallback: a.AllowLocalFallback,
		SkillIDs:           a.SkillIDs,
		Engine:             EngineMode(a.Engine),
		ApprovalMode:       ApprovalMode(a.ApprovalMode),
		Type:               AgentType(a.AgentType),
		FilesystemAccess:   FilesystemAccess(a.FilesystemAccess),
		WorkspaceMode:      WorkspaceMode(a.WorkspaceMode),
		Delegation: Delegation{
			Configured:    a.DelegationConfigured,
			Enabled:       a.DelegationEnabled,
			AllowedAgents: a.DelegationAllowedAgents,
			MaxDepth:      a.DelegationMaxDepth,
		},
		Memory: Memory{
			ReadScopes:  a.MemoryReadScopes,
			WritePolicy: MemoryWritePolicy(a.MemoryWritePolicy),
			Isolated:    a.MemoryIsolated,
		},
		SecretIDs:      a.SecretIDs,
		Disabled:       a.Disabled,
		Model:          a.Model,
		TimeoutSeconds: a.TimeoutSeconds,
		MaxTurns:       a.MaxTurns,
	}
}

// FetchFromDashboard fetches the agent roster from the dashboard-backend's
// GET /agents endpoint (baseURL, e.g. "http://localhost:3100") and returns it
// as a Table. Part of Amadeus#9's bootstrap: the dashboard's DB is the source
// of truth, the gateway pulls from it at startup instead of reading
// agents.yaml directly. The bearer token is optional; an empty value leaves
// Authorization absent.
func FetchFromDashboard(ctx context.Context, baseURL, bearerToken string) (*Table, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	url := strings.TrimRight(baseURL, "/") + "/agents"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("agents: build request for %s: %w", url, err)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agents: fetch %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("agents: fetch %s: %w (status %d)", url, errDashboardUnauthorized, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agents: fetch %s: status %d", url, resp.StatusCode)
	}

	var raw []dashboardAgentView
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("agents: decode response from %s: %w", url, err)
	}

	t := New()
	for _, a := range raw {
		if err := t.Add(a.toAgent()); err != nil {
			if isReservedAgentID(a.ID) {
				log.Printf("agents: skipping invalid dashboard entry %q: %v", a.ID, err)
				continue
			}
			return nil, fmt.Errorf("agents: invalid entry from %s: %w", url, err)
		}
	}
	return t, nil
}

// SaveCache writes t to path in the same YAML shape Load reads (the
// agents.yaml schema) - a crash-safe cache the gateway can boot from if
// FetchFromDashboard fails at startup (Amadeus#9). Atomic: writes to a temp
// file in the same directory, then renames over path, so a crash mid-write
// never leaves a truncated cache.
func SaveCache(t *Table, path string) error {
	data, err := yaml.Marshal(struct {
		Agents []Agent `yaml:"agents"`
	}{Agents: t.List()})
	if err != nil {
		return fmt.Errorf("agents: marshal cache: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("agents: write cache tmp %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("agents: rename cache %s -> %s: %w", tmp, path, err)
	}
	return nil
}

// Bootstrap resolves the initial agent roster at gateway startup
// (Amadeus#9), in this order:
//
//  1. sourceURL is set and FetchFromDashboard succeeds -> use it, refresh
//     cachePath, done.
//  2. cachePath exists and loads -> use it (dashboard source unavailable,
//     falling back to the last known-good roster instead of an empty one).
//  3. fallbackPath (legacy -agents agents.yaml) exists and loads -> use it.
//  4. Nothing available -> an empty Table. Never fatal: GET /v1/agents just
//     reports an empty roster, same as the pre-Amadeus#9 behavior when
//     agents.yaml was missing.
//
// logf receives one human-readable line per attempt (success or failure),
// in the same style as log.Printf - callers typically pass log.Printf
// itself.
func Bootstrap(ctx context.Context, sourceURL, bearerToken, cachePath, fallbackPath string, logf func(format string, args ...any)) *Table {
	var sourceErr error
	if sourceURL != "" {
		logf("agents: -agents-source set (%s) - %s is only used as a final fallback if source and cache both fail", sourceURL, fallbackPath)
		if t, err := FetchFromDashboard(ctx, sourceURL, bearerToken); err != nil {
			sourceErr = err
			if errors.Is(err, errDashboardUnauthorized) {
				logf("agents: source configured but unauthorized (%s): %v", sourceURL, err)
			} else {
				logf("agents: bootstrap from %s failed: %v", sourceURL, err)
			}
		} else {
			if err := SaveCache(t, cachePath); err != nil {
				logf("agents: cache write to %s failed: %v", cachePath, err)
			}
			logf("agents: %d agents loaded from %s", t.Len(), sourceURL)
			return t
		}
	}

	if t, err := Load(cachePath); err == nil {
		reason := "dashboard source unavailable"
		if errors.Is(sourceErr, errDashboardUnauthorized) {
			reason = "dashboard source unauthorized"
		}
		logf("agents: %d agents loaded from cache %s (%s)", t.Len(), cachePath, reason)
		return t
	}

	if fallbackPath != "" {
		if t, err := Load(fallbackPath); err == nil {
			logf("agents: %d agents loaded from %s (legacy file mode)", t.Len(), fallbackPath)
			return t
		}
	}

	if errors.Is(sourceErr, errDashboardUnauthorized) {
		logf("agents: source configured but unauthorized and no cache or fallback available - starting with an empty roster")
	} else if sourceURL != "" {
		logf("agents: source configured but unavailable and no cache or fallback available - starting with an empty roster")
	} else {
		logf("agents: no source available - starting with an empty roster")
	}
	return New()
}
