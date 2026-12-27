import { useMemo, useSyncExternalStore } from "react";
import type { Route } from "@/app-route-history";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { useAttentionData } from "@/hooks/use-attention-data";
import type { ChatSession } from "@/lib/api";
import { ATTENTION_KINDS, collectAttention, type AttentionKind } from "@/lib/attention-items";
import { getChatTurnSidebarStatuses, subscribeToChatTurnSidebar } from "@/lib/chat-turn-manager";
import { getUnreadChatSessionIds, subscribeToUnreadChatSessions } from "@/lib/chat-session-runtime";
import { t } from "@amadeus/chat-core/i18n";

const GROUP_TITLES: Record<AttentionKind, string> = {
  approval: t("İzin bekliyor"), failure: t("Hata"), review: t("İnceleme bekliyor"), running: t("Çalışıyor"), unread: t("Okunmamış yanıt"),
};

// What needs the reader, as far as this Mac knows. It has no view of other devices or of closed windows.
export function AttentionDialog({ open, onOpenChange, onNavigate, sessions, streamingSessionIds, activeSessionId }: {
  open: boolean; onOpenChange: (open: boolean) => void; onNavigate: (route: Route) => void;
  sessions: readonly ChatSession[]; streamingSessionIds: ReadonlySet<number>; activeSessionId: number | null;
}) {
  const turnStatuses = useSyncExternalStore(subscribeToChatTurnSidebar, getChatTurnSidebarStatuses, getChatTurnSidebarStatuses);
  const unreadSessionIds = useSyncExternalStore(subscribeToUnreadChatSessions, getUnreadChatSessionIds, getUnreadChatSessionIds);
  const data = useAttentionData(open);
  const attention = useMemo(() => collectAttention({
    sessions, turnStatuses, streamingSessionIds, unreadSessionIds, activeSessionId, ...data,
  }), [sessions, turnStatuses, streamingSessionIds, unreadSessionIds, activeSessionId, data]);
  return <Dialog onOpenChange={onOpenChange} open={open}>
    <DialogContent aria-describedby="attention-description" className="max-w-[520px] gap-0 p-0">
      <DialogHeader className="px-5 pt-5 pb-3">
        <DialogTitle className="text-[15px]">{t("Dikkat gerektirenler")}</DialogTitle>
        <DialogDescription className="text-[12px] leading-4" id="attention-description">
          {t("İzin bekleyen, hata veren ya da okunmamış yanıtı olan sohbetler ve son çalışması başarısız otomasyonlar. Satıra basınca ilgili yere gidersin.")}
        </DialogDescription>
      </DialogHeader>
      <div className="max-h-[60vh] overflow-y-auto px-5 pb-4">
        {attention.unknownSources.length > 0 && <p className="mb-3 text-[12px] leading-4 text-warning" role="status">
          {t("{unknownSources} okunamadı; liste eksik olabilir.", { unknownSources: attention.unknownSources.join(t(" ve ")) })}
        </p>}
        {attention.items.length === 0 && <p className="py-4 text-[13px] text-text-dim" role="status">
          {attention.loading ? t("Yükleniyor…") : attention.unknownSources.length > 0 ? t("Okunabilenler arasında bekleyen yok.") : t("Bekleyen bir şey yok.")}
        </p>}
        {ATTENTION_KINDS.map((kind) => {
          const items = attention.items.filter((item) => item.kind === kind);
          if (items.length === 0) return null;
          return <section aria-label={GROUP_TITLES[kind]} className="mb-3" key={kind}>
            <h2 className={`pb-1 text-[12px] font-medium ${kind === "approval" || kind === "failure" ? "text-error" : "text-text-dim"}`}>{GROUP_TITLES[kind]}</h2>
            <ul>
              {items.map((item) => <li key={item.id}>
                <button className="flex min-h-9 w-full min-w-0 items-center justify-between gap-4 rounded-md px-2 text-left text-[13px] hover:bg-muted focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"
                  onClick={() => onNavigate(item.route)} type="button">
                  <span className="min-w-0 truncate text-foreground">{item.title}</span>
                  <span className="shrink-0 text-[12px] text-text-dim">{item.detail}</span>
                </button>
              </li>)}
            </ul>
          </section>;
        })}
      </div>
    </DialogContent>
  </Dialog>;
}
