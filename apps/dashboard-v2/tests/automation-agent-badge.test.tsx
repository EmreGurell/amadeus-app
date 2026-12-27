// @vitest-environment jsdom
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { AutomationListTableBody, type AutomationListRow } from "@/components/app/automations/automation-list-table";
import { formFromRule, patchAutomationPayload } from "@/components/app/automations/automation-form";
import type { Rule } from "@/lib/api";
import fixtures from "./fixtures/automation-review-rules.json";

// H7.2a: who set a rule up shows in the list; editing it never sends that back.

function row(extra: Partial<AutomationListRow> = {}): AutomationListRow {
  return {
    id: 7,
    name: "Sabah brifingi",
    targetIcon: createElement("span", null, "Hera"),
    targetLabel: "Hera botu",
    trigger: "Her gün 09:00",
    tools: null,
    lastRun: "az önce",
    dotTone: "bg-success",
    enabled: true,
    ...extra,
  };
}

const render = (rows: AutomationListRow[]) =>
  renderToStaticMarkup(createElement("table", null, createElement(AutomationListTableBody, { rows, onOpen: () => undefined })));

describe("the agent-created badge", () => {
  it("shows on a row an agent set up, next to its name", () => {
    const html = render([row({ agentCreated: true })]);
    expect(html).toContain("Bot kurdu");
    expect(html).toContain("Sabah brifingi");
  });

  it("is not on a row the person set up, or one with no source at all", () => {
    expect(render([row()])).not.toContain("Bot kurdu");
    expect(render([row({ agentCreated: false })])).not.toContain("Bot kurdu");
  });

  it("marks only the rows that need it", () => {
    const html = render([row({ id: 1, agentCreated: true }), row({ id: 2, name: "Başka" })]);
    expect(html.match(/Bot kurdu/g)).toHaveLength(1);
  });
});

describe("editing a rule an agent set up", () => {
  const base = (fixtures as unknown as Rule[])[0];
  const agentRule: Rule = { ...base, created_via: "agent", created_session_id: "chat-1", created_agent_id: "hera" };

  it("never puts the source in the PATCH body, whatever else changes", () => {
    const form = formFromRule(agentRule);
    const patch = patchAutomationPayload({ ...form, name: "Yeni ad", enabled: !agentRule.enabled, prompt: "başka metin" }, agentRule, "UTC");
    expect(Object.keys(patch)).toEqual(expect.arrayContaining(["name", "enabled", "prompt"]));
    for (const key of ["created_via", "created_session_id", "created_agent_id"]) {
      expect(patch).not.toHaveProperty(key);
    }
  });

  it("sends nothing at all for a form left as it was", () => {
    expect(patchAutomationPayload(formFromRule(agentRule), agentRule, agentRule.timezone)).toEqual({});
  });
});
