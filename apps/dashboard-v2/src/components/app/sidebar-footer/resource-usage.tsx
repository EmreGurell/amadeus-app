// Adapted from Orca (https://github.com/stablyai/orca), MIT License, Copyright (c) 2026 Lovecast Inc.
import { useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { apiJsonWithTimeout, type ChatSession, type GroupRoom } from "@/lib/api";
import { getManagedChatTurn } from "@/lib/chat-turn-manager";
import { formatQuotaTime } from "@/lib/provider-usage";
import { locale, t } from "@amadeus/chat-core/i18n";

export interface ResourceProcess {
  pid: number; ppid: number; pgid: number;
  kind: "app" | "backend" | "gateway" | "agent";
  rss_bytes: number; cpu_percent: number; can_stop: boolean;
  session_id?: string; room_id?: string; turn_id?: string;
}
export interface ResourceSnapshot {
  collected_at: string;
  total_rss_bytes: number;
  host: { memory_total_bytes: number; memory_used_bytes: number; load_average: number[] };
  processes: ResourceProcess[];
}
// Running turns by the names people know them by.
export function resourceTitles(sessions: ChatSession[], rooms: GroupRoom[]): ReadonlyMap<string, string> {
  const titles = new Map<string, string>();
  for (const session of sessions) {
    const title = session.title || t("Sohbet");
    const managed = getManagedChatTurn(`session:${session.id}`);
    if (managed?.gatewaySessionId) titles.set(managed.gatewaySessionId, title);
    if (managed?.turnId) titles.set(managed.turnId, title);
  }
  for (const room of rooms) titles.set(room.id, room.title || t("Grup sohbeti"));
  return titles;
}
function memory(bytes: number): string {
  return bytes >= 1024 ** 3 ? `${(bytes / 1024 ** 3).toLocaleString(locale(), { maximumFractionDigits: 1 })} GB` : `${Math.round(bytes / 1024 ** 2)} MB`;
}
function processName(process: ResourceProcess, titles: ReadonlyMap<string, string>): string {
  if (process.kind === "app") return "Amadeus";
  if (process.kind === "gateway") return t("Bot servisi");
  if (process.kind === "backend") return t("Veri servisi");
  return titles.get(process.session_id ?? "") ?? titles.get(process.turn_id ?? "") ?? titles.get(process.room_id ?? "") ?? t("Bot oturumu");
}
function ProcessTree({ processes, titles, onStop, path = new Set<number>() }: {
  processes: ResourceProcess[]; titles: ReadonlyMap<string, string>; onStop: (process: ResourceProcess) => void; path?: Set<number>;
}) {
  // A vanished parent becomes a root. A malformed cycle also stays visible once.
  const roots = processes.filter((process) => !processes.some((parent) => parent.pid === process.ppid));
  const rows = roots.length ? roots : processes.slice(0, 1);
  return <ul className="space-y-1 pl-2">
    {rows.filter((process) => !path.has(process.pid)).map((process) => {
      const nextPath = new Set([...path, process.pid]);
      const descendants = processes.filter((candidate) => candidate.pid !== process.pid && !path.has(candidate.pid));
      const children = descendants.filter((candidate) => candidate.ppid === process.pid);
      const branch = descendants.filter((candidate) => {
        let current = candidate; const seen = new Set<number>();
        while (!seen.has(current.pid)) {
          seen.add(current.pid);
          if (current.ppid === process.pid) return true;
          const parent = descendants.find((item) => item.pid === current.ppid);
          if (!parent) break;
          current = parent;
        }
        return false;
      });
      return <li data-process-pid={process.pid} key={process.pid}>
        <div className="flex items-center gap-2 py-1">
          <span className="min-w-0 flex-1 truncate" title={t("{processName} · süreç {pid}", { processName: processName(process, titles), pid: process.pid })}>{processName(process, titles)}</span>
          <span className="w-14 text-right tabular-nums">{memory(process.rss_bytes)}</span>
          <span className="w-12 text-right text-muted-foreground tabular-nums">{t("%{percent}", { percent: Math.round(process.cpu_percent) })}</span>
          {process.kind === "agent" && process.can_stop && process.pid === process.pgid
            ? <button aria-label={t("Süreci durdur {pid}", { pid: process.pid })} className="text-warning hover:text-foreground" onClick={() => onStop(process)} type="button">{t("Durdur")}</button>
            : <span className="w-9" />}
        </div>
        {children.length > 0 && <ProcessTree processes={branch} titles={titles} onStop={onStop} path={nextPath} />}
      </li>;
    })}
  </ul>;
}

export function ResourcePanel({ snapshot, failed, titles, refresh }: {
  snapshot: ResourceSnapshot | null; failed: boolean; titles: ReadonlyMap<string, string>; refresh: () => void;
}) {
  const [pending, setPending] = useState<ResourceProcess | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);
  const [cancelRequested, setCancelRequested] = useState(false);
  const inFlight = useRef(false);
  const requestStop = async () => {
    if (!pending || inFlight.current) return;
    inFlight.current = true; setBusy(true); setError(false);
    try {
      await apiJsonWithTimeout("gateway", "POST", `/v1/system/resources/${pending.pid}/stop`, undefined, 8000);
      setPending(null); setCancelRequested(true); refresh();
    } catch { setError(true); }
    finally { inFlight.current = false; setBusy(false); }
  };
  return <>
    {failed && <p className="mb-2 text-warning" role="status">{t("Kaynak verisi alınamadı.{part}", { part: snapshot ? t(" Eski veri gösteriliyor.") : "" })}</p>}
    {!snapshot && !failed && <p>{t("Kaynak verisi yükleniyor…")}</p>}
    {snapshot && <>
      <div className="mb-3 space-y-1 text-muted-foreground">
        <p>{t("Amadeus + botlar:")}{" "}<strong className="text-foreground tabular-nums">{memory(snapshot.total_rss_bytes)}</strong>{" "}{t("· İşlemci: %{processes}", { processes: Math.round(snapshot.processes.reduce((sum, process) => sum + process.cpu_percent, 0)) })}</p>
        <p>{t("Bilgisayarın belleği: {memory}, dolu olan {memory2}", { memory: memory(snapshot.host.memory_total_bytes), memory2: memory(snapshot.host.memory_used_bytes) })}</p>
      </div>
      {snapshot.processes.length === 0 && <p className="text-muted-foreground">{t("İzlenen süreç yok.")}</p>}
      {([ [t("Uygulama"), ["app"]], [t("Servisler"), ["gateway", "backend"]], [t("Botlar"), ["agent"]] ] as const).map(([label, kinds]) => {
        const processes = snapshot.processes.filter((process) => (kinds as readonly string[]).includes(process.kind));
        return processes.length > 0 && <section className="mb-3" key={label}><h3 className="mb-1 font-medium">{label}</h3>
          <ProcessTree processes={processes} titles={titles} onStop={(process) => { setPending(process); setError(false); setCancelRequested(false); }} />
        </section>;
      })}
      <p className="text-muted-foreground">{t("Son güncelleme:")}{" "}<time dateTime={snapshot.collected_at}>{formatQuotaTime(snapshot.collected_at)}</time></p>
    </>}
    {cancelRequested && <p className="mt-2 text-muted-foreground" role="status">{t("İptal istendi. Süreç kapanırken listede kısa süre kalabilir.")}</p>}
    <Dialog open={pending !== null} onOpenChange={(next) => { if (!next && !busy) setPending(null); }}>
      <DialogContent className="max-w-md" showCloseButton={!busy}
        onEscapeKeyDown={(event) => { if (busy) event.preventDefault(); }}
        onPointerDownOutside={(event) => { if (busy) event.preventDefault(); }}>
        <DialogHeader><DialogTitle>{t("Bot süreci durdurulsun mu?")}</DialogTitle>
          <DialogDescription>{t("Bu işlem {part} oturumunun çalışan turunu iptal eder. Devam eden işler yarıda kalabilir.", { part: pending ? processName(pending, titles) : t("bot") })}</DialogDescription>
        </DialogHeader>
        {error && <p className="text-[13px] text-error" role="alert">{t("Durdurma isteği gönderilemedi. Süreç tamamlanmış olabilir; tekrar deneyebilirsin.")}</p>}
        <DialogFooter><Button aria-label={t("Durdurmaktan vazgeç")} variant="outline" disabled={busy} onClick={() => setPending(null)}>{t("Vazgeç")}</Button>
          <Button aria-label={t("Durdurmayı onayla")} variant="destructive" disabled={busy} onClick={() => void requestStop()}>{busy ? t("Durduruluyor…") : t("Durdur")}</Button></DialogFooter>
      </DialogContent>
    </Dialog>
  </>;
}
