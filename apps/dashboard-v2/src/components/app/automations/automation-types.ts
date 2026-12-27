import type { RuleDraft } from "@/lib/api";

export type AutomationTarget =
  | { kind: "agent"; agentId: string }
  | { kind: "brand"; brand: string; model?: string; accountId?: string; effort?: string; fast?: boolean };

export interface AutomationEditorSeed {
  target: AutomationTarget | null;
  draft?: RuleDraft;
  draftText?: string;
  warning?: string;
}

export interface AutomationsRoute {
  page: "automations";
  automationId?: number | "new";
  seed?: AutomationEditorSeed;
}
