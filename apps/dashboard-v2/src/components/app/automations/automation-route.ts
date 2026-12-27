import type { RuleDraft } from "@/lib/api";
import type { AutomationTarget, AutomationsRoute } from "./automation-types";
import { t } from "@amadeus/chat-core/i18n";

export type AutomationRuleLoadState = "loading" | "ready" | "missing" | "error";

export function automationRuleLoadState(
  ruleId: number | "new",
  hasLoadedRules: boolean,
  hasRule: boolean,
  ruleError: string | null,
): AutomationRuleLoadState {
  if (ruleId === "new" || hasRule) return "ready";
  if (hasLoadedRules) return "missing";
  return ruleError === null ? "loading" : "error";
}

export function newAutomationRoute(target: AutomationTarget | null): AutomationsRoute {
  return { page: "automations", automationId: "new", seed: { target } };
}

export function draftAutomationRoute(
  target: AutomationTarget,
  draft: RuleDraft,
  draftText: string,
): AutomationsRoute {
  const brandDropsSelections = target.kind === "brand" && (draft.sources.length > 0 || draft.delivery_targets.length > 0);
  return {
    page: "automations",
    automationId: "new",
    seed: {
      target,
      draft,
      draftText,
      warning: draft.warning ?? (brandDropsSelections
        ? t("Marka hedefinde kaynak ve teslimat seçimleri desteklenmediği için bu alanlar boş bırakıldı.")
        : undefined),
    },
  };
}
