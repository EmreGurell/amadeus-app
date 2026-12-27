import { useEffect, useState, type ReactNode } from "react";
import { LoaderCircle } from "@/components/icons";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { apiJson, type DashboardPlugin, type PluginConnectionShape, type PluginTrust, type PluginUpdateCheck, type PluginUpdated } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// Same limit as the install: the backend may fetch the source again.
const PLUGIN_TIMEOUT_MS = 90_000;

const TRUST_LABELS: Record<PluginTrust, string> = {
  talimat: t("Yalnız talimat"),
  program: t("Program çalıştıran parçalar var"),
  desteklenmeyen: t("Desteklenmeyen parçalar var"),
};

const PRIMARY = "inline-flex h-8 min-w-[80px] items-center justify-center gap-1.5 rounded-lg bg-white px-4 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90 disabled:opacity-50";
const SECONDARY = "h-8 min-w-[80px] rounded-lg border border-[var(--customize-border)] px-4 text-[13px] hover:bg-[var(--surface)] disabled:opacity-50";
const KIND: Record<string, string> = { skill: t("beceri"), command: t("komut") };

function Group({ title, count, children }: { title: string; count: number; children: ReactNode }) {
  if (count === 0) return null;
  return (
    <section aria-label={title}>
      <h3 className="mb-1 text-[13px] font-semibold text-foreground">{title} <span className="font-normal text-text-dim">{count}</span></h3>
      <ul className="rounded-lg border border-[var(--customize-border)] px-3">{children}</ul>
    </section>
  );
}

function Row({ children, item }: { children: ReactNode; item?: string }) {
  return <li className="border-b border-[var(--customize-divider)] py-2 text-[12px] leading-4 break-words text-muted-foreground last:border-b-0" data-item={item}>{children}</li>;
}

// A line the backend cut says so at its end, with the full length.
function CutMark({ line }: { line: { cut?: boolean; chars?: number } }) {
  return line.cut ? <span className="text-warning" data-cut-mark="">{t("… (satır kısaltıldı, {chars} karakter)", { chars: line.chars })}</span> : null;
}

// Fixed note for any part of which something stayed unseen.
function NotFullyShown() {
  return <span className="block text-warning" data-not-fully-shown="">{t("Bu parçanın tamamı burada gösterilmedi.")}</span>;
}

const definitionOf = (shape: PluginConnectionShape) =>
  shape.command_line ?? shape.url ?? shape.reason ?? t("tanım okunamadı");

function Definition({ label, shape }: { label: string; shape: PluginConnectionShape }) {
  return (
    <div className="mt-1">
      <span className="text-[var(--customize-hint)]">{label}</span>
      <pre aria-label={label} className="overflow-x-auto rounded-md border border-[var(--customize-border)] bg-[var(--customize-input)] px-2 py-1 font-mono text-[12px] whitespace-pre-wrap break-all text-foreground">{definitionOf(shape)}</pre>
      <span className="block">{shape.env_names.length > 0 ? t("Değer adları: {envnames}", { envnames: shape.env_names.join(", ") }) : t("İstenen değer yok")}</span>
      {!shape.supported && shape.reason && <span className="block text-warning">{t("Desteklenmiyor: {reason}", { reason: shape.reason })}</span>}
    </div>
  );
}

function updatedText(done: PluginUpdated) {
  const parts = [
    t("{skillsupdated} güncellendi", { skillsupdated: done.skills_updated }),
    t("{skillsadded} eklendi", { skillsadded: done.skills_added }),
    t("{skillsremoved} kaldırıldı", { skillsremoved: done.skills_removed }),
  ];
  const extra = [
    done.connections_reapproval > 0 && t("{connectionsreapproval} bağlantı yeniden onay bekliyor", { connectionsreapproval: done.connections_reapproval }),
    done.connections_removed > 0 && t("{connectionsremoved} bağlantı silindi", { connectionsremoved: done.connections_removed }),
    done.unsynced > 0 && t("{unsynced} parça eşitlenemedi; Amadeus servisi açılınca yeniden denenecek", { unsynced: done.unsynced }),
    done.cleanup_failed > 0 && t("{cleanupfailed} temizlik başarısız", { cleanupfailed: done.cleanup_failed }),
  ].filter(Boolean);
  return t("Güncellendi: {parts}.{part}", { parts: parts.join(", "), part: extra.length > 0 ? ` ${extra.join("; ")}.` : "" });
}

export function PluginUpdateDialog({ plugin, check, onClose, onUpdated }: {
  plugin: DashboardPlugin;
  check: PluginUpdateCheck | null;
  onClose: () => void;
  onUpdated: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<PluginUpdated | null>(null);

  useEffect(() => {
    setBusy(false);
    setError(null);
    setDone(null);
  }, [check]);

  async function apply() {
    if (!check?.update_id) return;
    setBusy(true);
    setError(null);
    try {
      const result = await apiJson<PluginUpdated>("backend", "POST", `/plugins/${encodeURIComponent(plugin.id)}/update`, { update_id: check.update_id }, PLUGIN_TIMEOUT_MS);
      setDone(result);
      await onUpdated();
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  const trustChanged = check?.trust_to !== undefined && check.trust_to !== check.trust_from;
  // A failed update spends the staged copy, so it goes back to a new check.
  const spent = error !== null && !done;

  return (
    <Dialog onOpenChange={(next) => { if (!busy && !next) onClose(); }} open={check !== null}>
      <DialogContent aria-label={t("Eklentiyi güncelle")} className="flex max-h-[calc(100dvh-40px)] w-[min(720px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none sm:max-w-none" data-plugin-update-dialog="" showCloseButton={false}>
        <div className="shrink-0 px-6 pt-5 pb-2">
          <DialogTitle className="text-[16px] leading-5 font-semibold">{t("{pluginName} güncellemesi", { pluginName: plugin.name })}</DialogTitle>
          <DialogDescription className="mt-1 text-[13px] text-muted-foreground">{t("Güncellemeden önce ne değişeceğini gör. Paketten hiçbir şey çalıştırılmaz.")}</DialogDescription>
        </div>
        {check && (
          <div className="grid min-h-0 flex-1 gap-4 overflow-y-auto px-6 py-3">
            <p className="font-mono text-[13px] text-foreground" data-versions="">
              {check.from.commit ?? "—"} → {check.to?.commit ?? "—"}
              {(check.from.version || check.to?.version) && (
                <span className="ml-2 font-sans text-[12px] text-muted-foreground">{t("sürüm {version} → {version2}", { version: check.from.version ?? "—", version2: check.to?.version ?? "—" })}</span>
              )}
            </p>
            <p
              className={`rounded-lg border px-3 py-2 text-[13px] font-semibold ${trustChanged ? "border-warning/40 bg-warning/15 text-warning" : "border-[var(--customize-border)] text-foreground"}`}
              data-trust-changed={trustChanged ? "" : undefined}
            >
              {trustChanged
                ? t("Güven düzeyi değişti: {value} → {value2}", { value: TRUST_LABELS[check.trust_from], value2: TRUST_LABELS[check.trust_to!] })
                : TRUST_LABELS[check.trust_to ?? check.trust_from]}
            </p>

            {check.not_fully_shown_count > 0 && (
              <p className="rounded-lg border border-warning/40 bg-warning/15 px-3 py-2 text-[13px] font-semibold text-warning" data-not-fully-shown-summary="">
                {t("{notfullyshowncount} parçanın tamamı gösterilmedi", { notfullyshowncount: check.not_fully_shown_count })}
              </p>
            )}

            <Group count={check.changed.length} title={t("Değişen talimatlar")}>
              {check.changed.map((item) => (
                <Row item={`${item.kind}:${item.name}`} key={`${item.kind}:${item.name}`}>
                  <span className="font-medium text-foreground">{item.name}</span> · {KIND[item.kind] ?? item.kind}
                  {item.edited_locally && <span className="block text-warning">{t("Elle yaptığın değişiklik silinecek.")}</span>}
                  {item.not_fully_shown && <NotFullyShown />}
                  {item.note ? (
                    <span className="block">{item.note}</span>
                  ) : (
                    <pre aria-label={t("{itemName} farkı", { itemName: item.name })} className="mt-1 overflow-x-auto rounded-md border border-[var(--customize-border)] bg-[var(--customize-input)] py-1 font-mono text-[12px] leading-4">
                      {item.diff.map((line, at) => (
                        <span
                          className={`block px-2 whitespace-pre-wrap break-all ${line.op === "+" ? "bg-added/10 text-added" : line.op === "-" ? "bg-error/10 text-error" : "text-muted-foreground"}`}
                          data-cut={line.cut ? "" : undefined}
                          data-op={line.op}
                          key={at}
                        >{line.op === " " ? "  " : `${line.op} `}{line.text}<CutMark line={line} /></span>
                      ))}
                      {item.truncated && <span className="block px-2 text-[var(--customize-hint)]">{t("… {morelines} satır daha", { morelines: item.more_lines })}</span>}
                    </pre>
                  )}
                </Row>
              ))}
            </Group>

            <Group count={check.added.length} title={t("Yeni talimatlar")}>
              {check.added.map((item) => (
                <Row item={`${item.kind}:${item.name}`} key={`${item.kind}:${item.name}`}>
                  <span className="font-medium text-foreground">{item.name}</span> · {KIND[item.kind] ?? item.kind}
                  <span className="block">{item.description}</span>
                  <span className="block text-[var(--customize-hint)]">{t("Kurulur; hiçbir bota atanmaz.")}</span>
                  {item.not_fully_shown && <NotFullyShown />}
                  <details className="mt-1">
                    <summary className="cursor-pointer text-foreground">{t("Kurulacak metni göster")}</summary>
                    <pre aria-label={t("{itemName} kurulacak metin", { itemName: item.name })} className="mt-1 overflow-x-auto rounded-md border border-[var(--customize-border)] bg-[var(--customize-input)] py-1 font-mono text-[12px] leading-4">
                      {item.body_lines.map((line, at) => (
                        <span className="block px-2 whitespace-pre-wrap break-all text-muted-foreground" key={at}>{line.text}<CutMark line={line} /></span>
                      ))}
                      {item.body_truncated && <span className="block px-2 text-[var(--customize-hint)]">{t("… {morelines} satır daha", { morelines: item.more_lines })}</span>}
                    </pre>
                  </details>
                </Row>
              ))}
            </Group>

            <Group count={check.removed.length} title={t("Kaldırılacak talimatlar")}>
              {check.removed.map((item) => (
                <Row key={`${item.kind}:${item.name}`}>
                  <span className="font-medium text-foreground">{item.name}</span> · {KIND[item.kind] ?? item.kind}
                  <span className="block text-warning">
                    {item.assigned_to.length > 0
                      ? t("Atalı olduğu botlardan da gider: {assignedto}", { assignedto: item.assigned_to.join(", ") })
                      : t("Hiçbir bota atalı değil.")}
                  </span>
                </Row>
              ))}
            </Group>

            <Group count={check.connections.length} title={t("Bağlantılar")}>
              {check.connections.map((item) => (
                <Row key={item.server}>
                  <span className="font-medium text-foreground">{item.server}</span>
                  {item.change === "yeni" && (
                    <>
                      <span className="block">{t("Yeni sunucu: eklenmeyecek; güncellemeden sonra ayrı onayla ekleyebilirsin.")}</span>
                      {item.new && <Definition label={t("Yeni")} shape={item.new} />}
                    </>
                  )}
                  {item.change === "kaldirildi" && (
                    <>
                      <span className="block">{t("Sunucu kaldırıldı.{part}", { part: item.has_connection ? t(" Eklenmiş bağlantısı silinecek (sakladığı değerlerle birlikte).") : "" })}</span>
                      {item.old && <Definition label={t("Eski")} shape={item.old} />}
                    </>
                  )}
                  {item.change === "degisti" && (
                    <>
                      <span className="block">{t("Tanımı değişti.{part}", { part: item.has_connection ? t(" Bağlantı durdurulacak; yeni tanımı ayrıca onaylaman gerekir.") : "" })}</span>
                      {item.has_connection && item.keeps_secrets === false && (
                        <span className="block text-warning" data-target-changed="">{t("Hedef değişti; anahtarları yeniden girmen gerekiyor.")}</span>
                      )}
                      {item.old && <Definition label={t("Eski")} shape={item.old} />}
                      {item.new && <Definition label={t("Yeni")} shape={item.new} />}
                    </>
                  )}
                </Row>
              ))}
            </Group>

            <Group count={check.skipped_changes.length} title={t("Kurulmayan parçalar")}>
              {check.skipped_changes.map((item, at) => (
                <Row key={at}>
                  <span className="font-medium text-foreground">{item.name}</span> · {item.kind} · {item.change === "yeni" ? t("yeni") : t("kaldırıldı")} · {item.reason}
                  <span className="block font-mono">{item.detail}</span>
                </Row>
              ))}
            </Group>

            {check.warnings.length > 0 && (
              <ul aria-label={t("Yeni uyarılar")} className="grid gap-1 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2 text-[13px] leading-4 text-warning">
                {check.warnings.map((warning) => <li key={warning}>{warning}</li>)}
              </ul>
            )}
            {done && <p className="text-[13px] text-success" role="status">{updatedText(done)}</p>}
            {error && <p className="text-[12px] text-warning" role="alert">{error}{spent ? t(" Güncellemeyi yeniden denetle.") : ""}</p>}
          </div>
        )}
        <div className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-border)] px-6 py-4">
          {done ? (
            <button className={PRIMARY} onClick={onClose} type="button">{t("Kapat")}</button>
          ) : (
            <>
              <button className={SECONDARY} disabled={busy} onClick={onClose} type="button">{t("Vazgeç")}</button>
              <button className={PRIMARY} disabled={busy || spent} onClick={() => void apply()} type="button">
                {busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{t("Güncelle")}
              </button>
            </>
          )}
        </div>
      </DialogContent>
    </Dialog>
  );
}
