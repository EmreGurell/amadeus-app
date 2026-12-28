// @vitest-environment jsdom
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { AutomationListTableBody, type AutomationListRow } from "@/components/app/automations/automation-list-table";
import { agentRuleNotes, runDetailReason } from "@/components/app/automations/automation-format";
import type { Rule } from "@/lib/api";
import fixtures from "./fixtures/automation-review-rules.json";

// H7.2b: an agent's rule says where it runs and when it closes; the person's
// own rules look as they did.

const base = (fixtures as unknown as Rule[])[0];
const rule = (extra: Partial<Rule>): Rule => ({ ...base, ...extra });

function row(extra: Partial<AutomationListRow> = {}): AutomationListRow {
  return {
    id: 7, name: "Sabah brifingi", targetIcon: createElement("span", null, "Hera"), targetLabel: "Hera botu",
    trigger: "Her gün 09:00", tools: null, lastRun: "az önce", dotTone: "bg-success", enabled: true, ...extra,
  };
}

const render = (rows: AutomationListRow[]) =>
  renderToStaticMarkup(createElement("table", null, createElement(AutomationListTableBody, { rows, onOpen: () => undefined })));

describe("agentRuleNotes", () => {
  it("says a Mac rule runs only while the Mac is open, and when it closes", () => {
    const notes = agentRuleNotes(rule({ created_via: "agent", runner: "desktop", expires_at: "2027-01-12T06:00:00.000Z" }));
    expect(notes.runsOn).toBe("Yalnız bilgisayar açıkken koşar");
    expect(notes.ends).toContain("2027");
    expect(notes.ends).toContain("kapanır");
  });

  it("says a server rule runs on the server", () => {
    expect(agentRuleNotes(rule({ created_via: "agent", runner: "server", expires_at: null })).runsOn).toBe("Sunucuda koşar");
  });

  it("has no closing note for a rule that does not close, and none for 'any' runners", () => {
    const once = agentRuleNotes(rule({ created_via: "agent", runner: "desktop", expires_at: null }));
    expect(once.ends).toBeUndefined();
    expect(agentRuleNotes(rule({ created_via: "agent", runner: "any", expires_at: null })).runsOn).toBeUndefined();
  });

  it("says an expired rule has closed", () => {
    const notes = agentRuleNotes(rule({ created_via: "agent", runner: "desktop", enabled: false, expired: true, expires_at: "2026-12-01T06:00:00.000Z" }));
    expect(notes.ends).toBe("Süresi doldu, kapandı");
  });

  it("is empty for the person's own rules, whatever their fields", () => {
    expect(agentRuleNotes(rule({ created_via: "user", runner: "desktop", expires_at: "2027-01-12T06:00:00.000Z" }))).toEqual({});
    expect(agentRuleNotes(rule({ runner: "server" }))).toEqual({});
  });
});

describe("the list row's notes", () => {
  it("shows them beside the badge on an agent's row", () => {
    const html = render([row({ agentCreated: true, agentRunsOn: "Yalnız bilgisayar açıkken koşar", agentEnds: "12 Oca 2027 tarihinde kapanır" })]);
    expect(html).toContain("Bot kurdu");
    expect(html).toContain("Yalnız bilgisayar açıkken koşar");
    expect(html).toContain("12 Oca 2027 tarihinde kapanır");
  });

  it("shows nothing of them on a row the person set up, even if the fields are passed", () => {
    const html = render([row({ agentRunsOn: "Yalnız bilgisayar açıkken koşar", agentEnds: "x tarihinde kapanır" })]);
    expect(html).not.toContain("Yalnız Mac");
    expect(html).not.toContain("kapanır");
  });

  it("shows only what is there", () => {
    const html = render([row({ agentCreated: true, agentRunsOn: "Sunucuda koşar" })]);
    expect(html).toContain("Sunucuda koşar");
    expect(html).not.toContain("kapanır");
  });
});

describe("the run history", () => {
  it("names the two reasons an agent's rule is skipped", () => {
    expect(runDetailReason({ reason: "expired" })).toBe("Süresi doldu, kapandı");
    expect(runDetailReason({ reason: "agent_rate_limited" })).toContain("saatlik");
  });
});
