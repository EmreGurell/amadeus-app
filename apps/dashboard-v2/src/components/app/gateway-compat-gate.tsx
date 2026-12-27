import { useCallback, useEffect, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { checkGatewayCompat, gatewayCompatMessage, GatewayMetaContext, type GatewayCheck } from "@/lib/gateway-compat";
import { t } from "@amadeus/chat-core/i18n";

// Uygulamayı gateway ile uyumluluğa göre kapılar: uyumsuzsa engeller (yeniden
// dene düğmesiyle), eksik isteğe bağlı özellik ya da bilinmeyen sürümde yalnız uyarır.
// Gateway'e ulaşılamadıysa yeniden sorma aralığı: 1 sn'den başlar, 15 sn'de sabitlenir.
const RETRY_FIRST_MS = 1_000;
const RETRY_MAX_MS = 15_000;

export function GatewayCompatGate({ children, check = checkGatewayCompat }: { children: ReactNode; check?: () => Promise<GatewayCheck> }) {
  const [result, setResult] = useState<GatewayCheck | null>(null);
  const [dismissed, setDismissed] = useState(false);
  const [busy, setBusy] = useState(false);

  const run = useCallback(async () => {
    setBusy(true);
    try { setResult(await check()); } finally { setBusy(false); }
  }, [check]);
  // Soğuk açılışta uygulama gateway'i backend hazır olduktan sonra başlatır, bu ekran ise backend hazır olunca
  // açılır: ilk soru erken gider. Tek kez sorulsaydı meta uygulama kapanana dek bilinmez kalırdı.
  useEffect(() => {
    let active = true;
    let timer: number | undefined;
    const ask = async (delay: number) => {
      const next = await check().catch((): GatewayCheck => ({ status: "unreachable" }));
      if (!active) return;
      setResult(next);
      if (next.status === "unreachable") timer = window.setTimeout(() => void ask(Math.min(delay * 2, RETRY_MAX_MS)), delay);
    };
    void ask(RETRY_FIRST_MS);
    return () => { active = false; window.clearTimeout(timer); };
  }, [check]);

  const compat = result?.status === "reachable" ? result.compat : null;
  if (compat?.level === "block") {
    return <div role="alert" className="fixed inset-0 z-50 flex items-center justify-center bg-background p-6 text-foreground">
      <div className="flex max-w-md flex-col gap-3">
        <h1 className="text-lg font-medium">{t("Sürümler uyuşmuyor")}</h1>
        <p className="text-sm text-muted-foreground">{gatewayCompatMessage(compat)}</p>
        <div><Button type="button" onClick={() => void run()} disabled={busy}>{t("Yeniden dene")}</Button></div>
      </div>
    </div>;
  }
  const meta = result?.status === "reachable" ? result.meta : null;
  return <GatewayMetaContext.Provider value={meta}>
    {children}
    {compat?.level === "warn" && !dismissed && <div role="status" className="fixed bottom-3 right-3 z-40 flex max-w-sm items-start gap-3 rounded-md border bg-card p-3 text-xs text-foreground shadow-md">
      <p>{gatewayCompatMessage(compat)}</p>
      <Button type="button" variant="ghost" size="sm" onClick={() => setDismissed(true)}>{t("Kapat")}</Button>
    </div>}
  </GatewayMetaContext.Provider>;
}
