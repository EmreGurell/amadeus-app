import { useUnattendedResumes, useUsageLimitResumeClock } from "@/hooks/use-usage-limit-resume";
import type { ChatSession } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

function sessionIdOf(chatKey: string): number | null {
  const match = /^session:(.+)$/.exec(chatKey);
  if (!match) return null;
  const id = Number(match[1]);
  return Number.isSafeInteger(id) ? id : null;
}

// App-level part of automatic resume: runs the clock, and tells the person about a resume whose time came while
// its chat is not on screen. The chat sends when it is opened (with its own checks; more than an hour late, its
// card asks first).
export function UsageLimitResumeNotice({ sessions, onOpen }: {
  sessions: readonly ChatSession[];
  onOpen: (sessionId: number) => void;
}) {
  useUsageLimitResumeClock();
  const waiting = useUnattendedResumes().flatMap((intent) => {
    const id = sessionIdOf(intent.chatKey);
    return id === null ? [] : [{ intent, id, title: sessions.find((session) => session.id === id)?.title?.trim() || t("Sohbet") }];
  });
  if (waiting.length === 0) return null;
  return <div data-usage-limit-resume-notice="" role="status"
    className="mx-6 mt-1 mb-2 flex shrink-0 flex-col gap-1 rounded-md border border-[var(--customize-border)] bg-[var(--surface-raised)] px-3 py-2 text-[12px] text-muted-foreground">
    {waiting.map(({ intent, id, title }) => <div key={`${intent.chatKey}:${intent.limitId}`} className="flex items-center gap-3">
      <span className="min-w-0 flex-1 truncate">
        {intent.status === "stale"
          ? t("Limit sıfırlandı: «{title}» sohbeti otomatik devam etmedi. Şimdi devam et?", { title })
          : t("Limit sıfırlandı: «{title}» sohbeti otomatik devam için açılmayı bekliyor.", { title })}
      </span>
      <button type="button" className="shrink-0 underline underline-offset-2" onClick={() => onOpen(id)}>{t("Sohbeti aç")}</button>
    </div>)}
  </div>;
}
