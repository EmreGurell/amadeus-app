import { Activity, useEffect, useRef, useState, type ReactNode } from "react";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";
import { apiJson } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { t } from "@amadeus/chat-core/i18n";

// Quick Chat intentionally has no auth command permissions. Login stays in the main window.
export function QuickChatAuthBoundary({ children, label = t("Hızlı sohbet"), lockAccount = false }: { children: ReactNode; label?: string; lockAccount?: boolean }) {
  const [ready, setReady] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [retainedUserId, setRetainedUserId] = useState<string | null>(null);
  const [checking, setChecking] = useState(true);
  const refresh = useRef<() => void>(() => {});
  const originalAccount = useRef<string | null>(null);
  useEffect(() => {
    let active = true;
    let generation = 0;
    const stops: UnlistenFn[] = [];
    const lock = () => { ++generation; setReady(false); setChecking(false); };
    const check = async () => {
      const request = ++generation;
      setReady(false);
      setChecking(true);
      try {
        const status = await apiJson<{ setup_required: boolean }>("backend", "GET", "/auth/status");
        if (!active || generation !== request) return;
        if (status.setup_required) { setReady(false); return; }
        const user = await apiJson<{ id: string }>("backend", "GET", "/auth/me");
        if (active && generation === request) {
          if (lockAccount && originalAccount.current !== null && originalAccount.current !== user.id) {
            setReady(false); setRetainedUserId(null); return;
          }
          originalAccount.current ??= user.id;
          setReady(true); setRetainedUserId(user.id);
        }
      } catch {
        if (active && generation === request) setReady(false);
      } finally {
        if (active && generation === request) setChecking(false);
      }
    };
    refresh.current = () => { void check(); };
    const add = async (event: string, handler: (payload: unknown) => void) => {
      const stop = await listen(event, ({ payload }) => { if (active) handler(payload); });
      if (active) stops.push(stop); else stop();
    };
    const start = async () => {
      try {
        await add("backend-session-expired", lock);
        await add("desktop-auth-changed", (payload) => {
          const state = payload as { authenticated?: boolean; reset?: boolean } | null;
          if (state?.authenticated === true) void check();
          else { lock(); if (state?.reset === true) setRetainedUserId(null); }
        });
        await add("quick-chat-shown", () => { void check(); });
        if (active) await check();
      } catch {
        if (active) { lock(); refresh.current = () => setAttempt((value) => value + 1); }
      }
    };
    void start();
    return () => { active = false; ++generation; refresh.current = () => {}; stops.forEach((stop) => stop()); };
  }, [attempt, lockAccount]);
  return <>
    {retainedUserId !== null && <Activity key={retainedUserId} mode={ready ? "visible" : "hidden"}>{children}</Activity>}
    {!ready && <div className="flex h-dvh items-end justify-end bg-transparent px-5 py-3 text-center text-[12px] text-foreground">
      <div className="w-full rounded-xl border border-settings-frame bg-settings-background p-4">
        <p role="status">{checking ? t("Oturum kontrol ediliyor…") : t("{label} için ana pencerede Amadeus hesabına giriş yap.", { label })}</p>
        {!checking && <Button variant="ghost" className="mt-2 text-[12px]" onClick={() => refresh.current()}>{t("Yeniden kontrol et")}</Button>}
      </div>
    </div>}
  </>;
}
