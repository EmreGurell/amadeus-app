// Usage-limit recognition for the chat UI. The classification itself lives in chat-core (shared with mobile): the
// gateway's structured fields (code "usage_limit", error_class, retry_at + retry_source, limit_window, account,
// has_fallback) win; the CLI's wording is matched only for errors stored before those fields existed.

import { providerBrand } from "@/lib/provider-brands";
import { t } from "@amadeus/chat-core/i18n";

export {
  classifyUsageLimit, formatClock, formatCountdown, formatUsageReset, isTrustedRetrySource, limitKindLabel,
  usageLimitOf, USAGE_LIMIT_CODE, type UsageLimitInfo, type RetrySource,
} from "@amadeus/chat-core/usage-limit";
export {
  AUTO_RESUME_INPUT_KEY, autoResumeKindOf, cardLimitInfo, findActiveUsageLimit, isWakeupTurn, type ActiveUsageLimit,
} from "@amadeus/chat-core/usage-limit";

export function usageLimitTitle(brand?: string): string {
  const name = providerBrand(brand)?.label;
  return name ? t("{name} kullanım limiti doldu", { name }) : t("Kullanım limiti doldu");
}


// "Limit yenilenince otomatik devam et" preference: whether a limit card's switch comes on by itself. Lives in
// localStorage like the other UI preferences; on by default.
const AUTO_RESUME_KEY = "amadeus.v2.usage-limit.auto-resume";
const AUTO_RESUME_EVENT = "amadeus:usage-limit-auto-resume";

export function readAutoResumeEnabled(): boolean {
  try { return window.localStorage.getItem(AUTO_RESUME_KEY) !== "off"; } catch { return true; }
}

export function writeAutoResumeEnabled(enabled: boolean): void {
  try { window.localStorage.setItem(AUTO_RESUME_KEY, enabled ? "on" : "off"); } catch { /* Optional UI preference. */ }
  try { window.dispatchEvent(new Event(AUTO_RESUME_EVENT)); } catch { /* No window. */ }
}

export function subscribeAutoResumeEnabled(listener: () => void): () => void {
  window.addEventListener(AUTO_RESUME_EVENT, listener);
  window.addEventListener("storage", listener);
  return () => { window.removeEventListener(AUTO_RESUME_EVENT, listener); window.removeEventListener("storage", listener); };
}
