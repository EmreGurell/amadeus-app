package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
)

func TestAgentApprovalModeCRUD(t *testing.T) {
	roster := agents.New()
	create := httptest.NewRecorder()
	handleAgentCreate(create, httptest.NewRequest(http.MethodPost, "/v1/agents", strings.NewReader(`{"id":"coder","name":"Coder","brand":"claude"}`)), roster)
	if create.Code != http.StatusCreated {
		t.Fatal(create.Code)
	}
	var response agentResponse
	if err := json.Unmarshal(create.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ApprovalMode != "ask" {
		t.Fatal("create default must be ask")
	}
	for _, mode := range []string{"auto_risky", "full_auto", "ask", "invalid"} {
		body, err := json.Marshal(map[string]string{"name": "Coder", "brand": "claude", "approval_mode": mode})
		if err != nil {
			t.Fatal(err)
		}
		update := httptest.NewRecorder()
		handleAgentUpdate(update, httptest.NewRequest(http.MethodPut, "/v1/agents/coder", strings.NewReader(string(body))), roster, "coder")
		if mode == "invalid" {
			if update.Code != 400 || !strings.Contains(update.Body.String(), "geçersiz") {
				t.Fatal("unknown mode must return Turkish 400")
			}
			continue
		}
		if update.Code != 200 {
			t.Fatal(update.Code)
		}
		if err := json.Unmarshal(update.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		stored, _ := roster.Resolve("coder")
		if response.ApprovalMode != mode || string(stored.ApprovalMode) != mode {
			t.Fatal("PUT lost approval mode")
		}
	}
}

func TestAutomationModesMediateClaudeAndCodexExternalTools(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		for _, brand := range []string{"claude", "codex"} {
			roster, skills := devopsLikeAgentWithSkills(t)
			agent, _ := roster.Resolve("devops")
			agent.ApprovalMode, agent.Brand = mode, brand
			if err := roster.Update(agent.ID, agent); err != nil {
				t.Fatal(err)
			}
			deps := &engine.Deps{Agents: roster, Skills: skills, MediationAuditPath: t.TempDir() + "/audit.jsonl"}
			want := mode != agents.ApprovalModeAsk
			if modeMediationRequired(deps, agent.ID, brand) != want {
				t.Fatal("mode mediation mismatch")
			}
			skipped := mediatedSkillIDs(deps, agent.ID, brand)
			if skipped["mcp-skill"] != want || skipped["prompt-skill"] {
				t.Fatal("direct MCP source exclusions are incorrect")
			}
			if brand == "codex" {
				servers, err := codexMCPBridgeOverrides(deps, engine.Request{AgentID: agent.ID})
				if err != nil {
					t.Fatal(err)
				}
				if (len(servers) == 0) != want {
					t.Fatal("Codex retained a mediated direct server")
				}
			}
		}
	}
}

func TestAutomationMediationFailsClosedWithoutAudit(t *testing.T) {
	roster, skills := devopsLikeAgentWithSkills(t)
	agent, _ := roster.Resolve("devops")
	agent.ApprovalMode = agents.ApprovalModeFullAuto
	if err := roster.Update(agent.ID, agent); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Agents: roster, Skills: skills}
	for _, brand := range []string{"claude", "codex"} {
		if _, _, err := prepareMediation(context.Background(), deps, engine.Request{AgentID: agent.ID}, brand); err == nil {
			t.Fatal("automation exposed an unaudited MCP server")
		}
	}
	if modeMediationRequired(deps, "brand:codex", "codex") {
		t.Fatal("raw brand session inherited an agent mode")
	}
}
