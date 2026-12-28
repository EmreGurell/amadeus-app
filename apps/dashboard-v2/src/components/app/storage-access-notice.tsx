import { useCallback, useEffect, useRef, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { Button } from "@/components/ui/button";
import { apiJson } from "@/lib/api";
import { parseGatewayMeta } from "@/lib/gateway-compat";
import { t, tServer } from "@amadeus/chat-core/i18n";

// macOS bazen uygulamanın Belgeler erişimini toptan keser; gateway bunu /v1/meta'daki
// storage_blocked ile bildirir. Yeniden başlatınca düzelir.
const POLL_MS = 30_000;
const RESTART_FAILED = t("Yeniden başlatılamadı. Uygulamayı kapatıp açın.");

// Yalnız bu bilgisayarın gateway'ine sorar (hedef verilmez): uygulamanın yönettiği gateway odur, uzak sunucular
// sohbet başına hedefle gezilir. true/false = bilinen durum, null = ulaşılamadı ya da okunamadı (durum değişmez).
export async function readStorageBlocked(): Promise<boolean | null> {
  try {
    const raw = await apiJson<unknown>("gateway", "GET", "/v1/meta");
    const meta = parseGatewayMeta(raw);
    return meta ? meta.storageBlocked : null;
  } catch {
    return null;
  }
}

export async function relaunchApp(): Promise<void> {
  await invoke("relaunch_app");
}

interface Props {
  check?: () => Promise<boolean | null>;
  relaunch?: () => Promise<void>;
  intervalMs?: number;
}

export function StorageAccessNotice({ check = readStorageBlocked, relaunch = relaunchApp, intervalMs = POLL_MS }: Props) {
  const [blocked, setBlocked] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const checkRef = useRef(check);
  checkRef.current = check;

  useEffect(() => {
    let active = true;
    let inflight = false;
    const poll = async () => {
      if (document.hidden || inflight) return;
      inflight = true;
      try {
        const next = await checkRef.current();
        if (!active || next === null) return;
        setBlocked(next);
        // Düzelince "Sonra" ve eski hata sıfırlanır: yeniden kesilirse uyarı tekrar çıkar.
        if (!next) { setDismissed(false); setError(null); }
      } finally { inflight = false; }
    };
    void poll();
    const timer = window.setInterval(() => void poll(), intervalMs);
    const onVisible = () => { if (!document.hidden) void poll(); };
    document.addEventListener("visibilitychange", onVisible);
    return () => { active = false; window.clearInterval(timer); document.removeEventListener("visibilitychange", onVisible); };
  }, [intervalMs]);

  const restart = useCallback(async () => {
    setBusy(true);
    setError(null);
    try { await relaunch(); }
    catch (reason) { setError(typeof reason === "string" && reason.length < 200 ? tServer(reason) : RESTART_FAILED); }
    finally { setBusy(false); }
  }, [relaunch]);

  if (!blocked || dismissed) return null;
  return <div role="alert" className="fixed bottom-14 right-3 z-50 flex max-w-sm flex-col gap-2 rounded-md border bg-card p-3 text-xs text-foreground shadow-md">
    <p className="text-sm font-medium">{t("Dosyalara erişim kesildi")}</p>
    <p className="text-muted-foreground">{t("macOS, Amadeus'un Belgeler klasörüne erişimini kesti. Yeniden başlatınca düzelir. Çalışan işler durur.")}</p>
    {error && <p data-testid="storage-restart-error">{error}</p>}
    <div className="flex gap-2">
      <Button type="button" size="sm" onClick={() => void restart()} disabled={busy}>{t("Yeniden başlat")}</Button>
      <Button type="button" variant="ghost" size="sm" onClick={() => setDismissed(true)}>{t("Sonra")}</Button>
    </div>
  </div>;
}
