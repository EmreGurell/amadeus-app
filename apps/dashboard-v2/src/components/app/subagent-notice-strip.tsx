import { Bell } from "@/components/icons";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { subagentNews, useSeenSubagentNotices } from "@/lib/subagent-notices";
import { newestFirst, subagentNoticeLine } from "@amadeus/chat-core/subagent-delivery";
import { t } from "@amadeus/chat-core/i18n";

// The main chat's mark of what its sub-agents handed to the person (H7.3e-1): who, and of which kind. The thing itself
// is in the sub-agent's view; opening that takes the mark away.
export function SubagentNoticeStrip({ subagents, agents, onView }: {
  subagents: ChatSubagent[]; agents: Agent[]; onView: (agentId: string) => void;
}) {
  const seen = useSeenSubagentNotices();
  const [newest, ...rest] = newestFirst(subagentNews(subagents).filter(({ notice }) => !seen.includes(notice.id)));
  if (!newest) return null;
  return <div role="status" aria-label={t("Yardımcı bot haberleri")}
    className="mb-2 flex min-w-0 items-center gap-2 rounded-[3px] border border-panel-border bg-surface px-2 py-1 text-[12px] text-muted-foreground">
    <Bell aria-hidden="true" size={13} strokeWidth={1.75} className="shrink-0 text-text-dim" />
    <span className="min-w-0 truncate">{subagentNoticeLine(agentFor(agents, newest.agentId).name, newest.notice.kind)}</span>
    <span className="min-w-0 flex-1 truncate text-text-dim">{rest.length > 0 && t("{restLength} haber daha", { restLength: rest.length })}</span>
    <button className="shrink-0 text-foreground hover:underline" onClick={() => onView(newest.agentId)} type="button">{t("Görüntüle")}</button>
  </div>;
}
