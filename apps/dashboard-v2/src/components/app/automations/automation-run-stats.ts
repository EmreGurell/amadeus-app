import { isCancelledTaskError } from "./automation-run-classifier.ts";
import { t } from "@amadeus/chat-core/i18n";

export {
  classifyAutomationRun,
  isCancelledTaskError,
  type AutomationRunLike,
  type AutomationRunState,
} from "./automation-run-classifier.ts";

const REVIEW_PENDING = "verification_pending: Sonuç bağımsız inceleme bekliyor";
const VERIFICATION_ACCEPTED = "verification_accepted:";
const VERIFICATION_REJECTED = "verification_rejected:";

export function automationTaskErrorLabel(value: string | null | undefined): string {
  if (!value) return "";
  if (isCancelledTaskError(value)) return t("İptal edildi");
  if (value === REVIEW_PENDING) return t("İnceleme bekliyor");
  if (value.startsWith(VERIFICATION_ACCEPTED)) return t("İncelendi, kabul edildi");
  if (value.startsWith(VERIFICATION_REJECTED)) return t("İncelendi, reddedildi");
  return value;
}
