import { useEffect, useState } from 'react';
import { ChatScreen } from '@/components/app/chat-screen';
import { QuickChatAuthBoundary } from '@/components/app/quick-chat-auth-boundary';
import { ConfirmProvider } from '@/components/app/confirm-dialog';
import { useSidebarData } from '@/hooks/use-sidebar-data';
import { useChatProjects } from '@/components/app/chat-projects';
import { acknowledgeChatWindowSeed, cancelChatWindowClose, claimChatWindowSeed, commitChatWindowClose, onChatWindowTransition,
  readChatWindowSnapshot, type ChatWindowTransition } from '@/lib/chat-window-client';
import { restoreComposerTransferSeed, type ComposerTransferSeed } from '@/lib/composer-transfer';
import type { ChatSession } from '@/lib/api';
import { t } from "@amadeus/chat-core/i18n";
let boot: Promise<ComposerTransferSeed> | undefined;
let ready: Promise<ChatWindowTransition> | undefined;
function bootSeed() {
  if (!boot) {
    const nonce = new URLSearchParams(window.location.hash.split('?')[1] ?? '').get('nonce');
    if (!nonce) return Promise.reject(new Error(t("Sohbet penceresi doğrulanamadı.")));
    boot = claimChatWindowSeed(nonce).then(restoreComposerTransferSeed);
  }
  return boot;
}
function ChatContent({ initial }: { initial: ComposerTransferSeed }) {
  const [route, setRoute] = useState(initial.route);
  const [error, setError] = useState<string | null>(null);
  const [accepted, setAccepted] = useState(false);
  const [rightPanelOpen, setRightPanelOpen] = useState(false);
  const { sessions, projects, reload } = useSidebarData();
  const { chatProjects } = useChatProjects();
  const scopeKey = route.sessionId === null ? `draft:${route.draftId ?? 0}` : `session:${route.sessionId}`;
  useEffect(() => {
    let active = true;
    // StrictMode must not consume the one-use native seed/ACK twice.
    ready ??= acknowledgeChatWindowSeed(initial.scopeKey);
    void ready.then(() => { if (active) { setAccepted(true); void reload(); } }, () => { if (active) setError(t("Sohbet devri tamamlanamadı. Kaynak sohbet korunuyor.")); });
    return () => { active = false; };
  }, [initial.scopeKey]);
  useEffect(() => {
    let stop: (() => void) | undefined, active = true;
    let retry: ReturnType<typeof setTimeout> | undefined;
    const restoreFailedClose = (message: string) => {
      void cancelChatWindowClose(scopeKey).catch(() => {}).finally(() => { if (active) setError(message); });
    };
    const closeWhenRendered = (attempt = 0) => {
      if (!active) return;
      let snapshot: ComposerTransferSeed;
      try { snapshot = readChatWindowSnapshot(scopeKey); }
      catch {
        // Native activity_end can arrive just before React commits the idle render.
        if (attempt < 3) retry = setTimeout(() => closeWhenRendered(attempt + 1), 100);
        else restoreFailedClose(t("Kapanış tamamlanamadı. Kuyruktaki mesajları ve ekleri kontrol edip yeniden dene."));
        return;
      }
      void commitChatWindowClose(snapshot).catch(() => restoreFailedClose(t("Taslak ana pencereye aktarılamadı. Yeniden deneyebilirsin.")));
    };
    void onChatWindowTransition((event) => {
      if (event.kind !== 'closeSnapshot' || event.scopeKey !== scopeKey) return;
      closeWhenRendered();
    }).then((unsubscribe) => { if (active) stop = unsubscribe; else unsubscribe(); });
    return () => { active = false; stop?.(); if (retry) clearTimeout(retry); };
  }, [scopeKey]);
  const sessionCreated = (row: ChatSession) => { setRoute({ page: 'chat', sessionId: row.id }); void reload(); };
  const mainOnly = () => setError(t("Bu işlem için ana Amadeus penceresini kullan."));
  return <div className="dark flex h-dvh min-h-0 flex-col bg-[var(--chat-page)] text-foreground">
    <div className="h-9 shrink-0 border-b border-border" data-tauri-drag-region />
    {error && <div role="status" className="px-4 py-2 text-xs text-muted-foreground">{error}</div>}
    <div className="flex min-h-0 flex-1 flex-col" inert={!accepted}>
      <ChatScreen voiceControlsEnabled={false} transferFrozen={!accepted} paneFocused={accepted} sessionId={route.sessionId} draftId={route.draftId ?? 0}
        chatProjectId={initial.composer.chatProjectId} initialProjectId={initial.composer.projectId} sessions={sessions} projects={projects} chatProjects={chatProjects}
        onSessionCreated={sessionCreated} onTranscriptAttachmentIdsChanged={() => {}}
        onSessionsChanged={() => { void reload(); }} onForkEdit={mainOnly} onForkBranch={mainOnly} onResultContinue={mainOnly}
        onForkAutoSendStarted={() => false} openSettings={mainOnly} onOpenCustomize={mainOnly}
        rightPanelOpen={rightPanelOpen} onOpenRightPanel={() => setRightPanelOpen(true)} />
    </div>
  </div>;
}
function Bootstrap() {
  const [seed, setSeed] = useState<ComposerTransferSeed | null>(null), [failed, setFailed] = useState(false);
  useEffect(() => { let active = true; void bootSeed().then((value) => { if (active) setSeed(value); }, () => { if (active) setFailed(true); }); return () => { active = false; }; }, []);
  if (!seed) return <div role="status" className="p-4 text-sm">{failed ? t("Sohbet penceresi açılamadı. Kaynak sohbet korunuyor.") : t("Sohbet hazırlanıyor…")}</div>;
  return <ConfirmProvider><ChatContent initial={seed} /></ConfirmProvider>;
}
export function DetachedChatWindow() {
  return <QuickChatAuthBoundary label={t("Sohbet penceresi")} lockAccount><Bootstrap /></QuickChatAuthBoundary>;
}
