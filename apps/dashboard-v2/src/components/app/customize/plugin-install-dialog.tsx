import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { LoaderCircle } from "@/components/icons";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { CustomizeField as Field } from "@/components/app/customize/agent-dialog-ui";
import { AssignToBot, type Assigned } from "@/components/app/customize/assign-to-bot";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { apiJson, type PluginInspection, type PluginTrust } from "@/lib/api";
import { assignPluginSkills, pluginTarget, type PluginRequestAgent } from "@/lib/plugin-install-request";
import { t } from "@amadeus/chat-core/i18n";

// Clone limit (60 s) plus transport margin.
const PLUGIN_TIMEOUT_MS = 90_000;

const TRUST_LABELS: Record<PluginTrust, string> = {
  talimat: t("Yalnız talimat"),
  program: t("Program çalıştıran parçalar var (kurulmayacak)"),
  desteklenmeyen: t("Desteklenmeyen parçalar var (kurulmayacak)"),
};

const PRIMARY = "inline-flex h-8 min-w-[80px] items-center justify-center gap-1.5 rounded-lg bg-white px-4 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90 disabled:opacity-50";
const SECONDARY = "h-8 min-w-[80px] rounded-lg border border-[var(--customize-border)] px-4 text-[13px] hover:bg-[var(--surface)] disabled:opacity-50";

function Group({ title, count, children }: { title: string; count: number; children: ReactNode }) {
  if (count === 0) return null;
  return (
    <section aria-label={title}>
      <h3 className="mb-1 text-[13px] font-semibold text-foreground">{title} <span className="font-normal text-text-dim">{count}</span></h3>
      <ul className="rounded-lg border border-[var(--customize-border)] px-3">{children}</ul>
    </section>
  );
}

function Row({ children }: { children: ReactNode }) {
  return <li className="border-b border-[var(--customize-divider)] py-2 text-[12px] leading-4 break-words text-muted-foreground last:border-b-0">{children}</li>;
}

type Installed = { skills_installed: number; commands_installed: number; unsynced: number; plugin?: { id?: string; connections?: { total: number } } };

// The bot's own proposal (RequestPluginInstall, H8.2-4): the address is the bot's and cannot be edited, the review
// starts at once, and the person may add the installed skills to the bot that asked. `env` is where the chat runs;
// every call goes to that chat's backend.
export interface PluginInstallRequest {
  source: string;
  // H8.2-5b: the bot picked an entry of a registered list. The window then asks the backend to review exactly
  // {marketplace_id, plugin}; `source` is only the list's address, shown nowhere as an editable field.
  listed?: ListedPlugin;
  env?: string;
  agent?: PluginRequestAgent | null;
  // Called once the plugin is installed (and the skills added, if asked), with the names that could not be added.
  onInstalled: (result: { pluginId: string; assignFailed: string[] }) => void;
}

function assignedText(assigned: Assigned | null) {
  if (!assigned) return "";
  if (assigned.failed.length === 0) return t(" Beceriler {agent} adlı bota eklendi.", { agent: assigned.agent });
  return t(" Şu beceriler {agent} adlı bota eklenemedi: {failed}. Botun ayarlarından elle ekleyebilirsin.", { agent: assigned.agent, failed: assigned.failed.join(", ") });
}

function installedText({ skills_installed, commands_installed, unsynced, plugin }: Installed, added = false) {
  const parts = [skills_installed && t("{skillsinstalled} beceri", { skillsinstalled: skills_installed }), commands_installed && t("{commandsinstalled} komut", { commandsinstalled: commands_installed })]
    .filter(Boolean)
    .join(t(" ve "));
  const missed = unsynced ? t(" {unsynced} parça eşitlenemedi; Amadeus servisi açılınca yeniden denenecek.", { unsynced }) : "";
  const total = plugin?.connections?.total ?? 0;
  const connections = total > 0 ? t(" Bu eklentide {total} bağlantı (araç sunucusu) var; Mağaza sayfasında, Kurulu altındaki Eklentiler listesinden ayrı ayrı ekleyebilirsin.", { total }) : "";
  return `${t("{parts} kuruldu.", { parts })}${added ? "" : t(" Bir bota eklemedikçe çalışmaz.")}${missed}${connections}`;
}

// Same note and the same cut marks as the update window.
function Body({ item }: { item: PluginInspection["install"][number] }) {
  if (!item.body_lines) return null;
  return (
    <>
      {item.not_fully_shown && <span className="block text-warning" data-not-fully-shown="">{t("Bu parçanın tamamı burada gösterilmedi.")}</span>}
      <details className="mt-1">
        <summary className="cursor-pointer text-foreground">{t("Kurulacak metni göster")}</summary>
        <pre aria-label={t("{itemName} kurulacak metin", { itemName: item.name })} className="mt-1 overflow-x-auto rounded-md border border-[var(--customize-border)] bg-[var(--customize-input)] py-1 font-mono text-[12px] leading-4">
          {item.body_lines.map((line, at) => (
            <span className="block px-2 whitespace-pre-wrap break-all text-muted-foreground" key={at}>
              {line.text}{line.cut ? <span className="text-warning" data-cut-mark="">{t("… (satır kısaltıldı, {chars} karakter)", { chars: line.chars })}</span> : null}
            </span>
          ))}
          {item.body_truncated && <span className="block px-2 text-[var(--customize-hint)]">{t("… {morelines} satır daha", { morelines: item.more_lines })}</span>}
        </pre>
      </details>
    </>
  );
}

function Summary({ found }: { found: PluginInspection }) {
  const unseen = found.install.filter((item) => item.not_fully_shown).length;
  return (
    <div className="grid gap-4">
      <div className="min-w-0 break-words">
        <div className="text-[14px] font-semibold text-foreground">{found.name}{found.version ? <span className="ml-2 text-[12px] font-normal text-text-dim">{found.version}</span> : null}</div>
        {found.description && <p className="text-[13px] leading-4 text-muted-foreground">{found.description}</p>}
        <p className="mt-1 font-mono text-[12px] text-[var(--customize-hint)]">{found.source}{found.commit ? <> · <span>{found.commit.slice(0, 7)}</span></> : null}</p>
      </div>
      <p className={`rounded-lg border px-3 py-2 text-[13px] font-semibold ${found.trust === "talimat" ? "border-[var(--customize-border)] text-foreground" : "border-warning/30 bg-warning/10 text-warning"}`}>{TRUST_LABELS[found.trust]}</p>
      {unseen > 0 && (
        <p className="rounded-lg border border-warning/40 bg-warning/15 px-3 py-2 text-[13px] font-semibold text-warning" data-not-fully-shown-summary="">
          {t("{unseen} parçanın tamamı gösterilmedi", { unseen })}
        </p>
      )}
      <Group count={found.install.length} title={t("Kurulacaklar")}>
        {found.install.map((item) => <Row key={item.path}>
          <span className="font-medium text-foreground">{item.name}</span>{" "}{t("· {part} · {chars} karakter", { part: item.kind === "skill" ? t("beceri") : t("komut"), chars: item.chars })}
          <span className="block">{item.description}</span>
          {item.missing_files.length > 0 && <span className="block text-warning">{t("Ek dosyalar kurulmaz: {missingfiles}", { missingfiles: item.missing_files.join(", ") })}</span>}
          <Body item={item} />
        </Row>)}
      </Group>
      <Group count={found.skipped.length} title={t("Kurulmayacaklar")}>
        {found.skipped.map((item, index) => <Row key={`${item.kind}:${item.name}:${index}`}>
          <span className="font-medium text-foreground">{item.name}</span> · {item.kind} · {item.reason}
          <span className="block font-mono">{item.detail}</span>
        </Row>)}
      </Group>
      <Group count={found.warnings.length} title={t("Uyarılar")}>
        {found.warnings.map((warning) => <Row key={warning}>{warning}</Row>)}
      </Group>
      {found.sentences.map((sentence) => <p className="text-[13px] leading-4 text-muted-foreground" key={sentence}>{sentence}</p>)}
    </div>
  );
}

// An entry picked from a plugin list (H8.2-5a): the window opens filled and read only, and asks the backend to
// review that entry. It sends the list's id and the entry's name; the address and the choice of parts are the backend's.
export interface ListedPlugin {
  marketplace_id: string;
  plugin: string;
}

export function PluginInstallDialog({ open, onOpenChange, onInstalled, request, listed }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onInstalled: () => Promise<void>;
  request?: PluginInstallRequest;
  listed?: ListedPlugin;
}) {
  const [source, setSource] = useState("");
  const [addToBot, setAddToBot] = useState(true);
  const [assigned, setAssigned] = useState<Assigned | null>(null);
  const target = request ? pluginTarget(request.env) : undefined;
  const [found, setFound] = useState<PluginInspection | null>(null);
  const [installed, setInstalled] = useState<Installed | null>(null);
  const [busy, setBusy] = useState(false);
  // What the running work is: a review may be walked away from (its result is dropped), an install may not.
  const [phase, setPhase] = useState<"inspect" | "install" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const generation = useRef(0);

  useEffect(() => {
    if (!open) return;
    setSource(request?.source ?? "");
    setFound(null);
    setInstalled(null);
    setAssigned(null);
    setAddToBot(true);
    setBusy(false);
    setPhase(null);
    setError(null);
    // A bot's proposal is reviewed at once: the click on "İncele…" was the person's request.
    if (request) startRequest(request);
    else if (listed) startListed(listed);
    return () => { generation.current++; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  async function run<T>(kind: "inspect" | "install", request: () => Promise<T>, done: (value: T) => void) {
    const current = ++generation.current;
    setBusy(true);
    setPhase(kind);
    setError(null);
    try {
      const value = await request();
      if (current === generation.current) done(value);
    } catch (cause) {
      if (current === generation.current) setError(errorMessage(cause));
    } finally {
      if (current === generation.current) { setBusy(false); setPhase(null); }
    }
  }

  function startInspect(value: string) {
    void run(
      "inspect",
      () => apiJson<PluginInspection>("backend", "POST", "/plugins/inspect", { source: value.trim() }, PLUGIN_TIMEOUT_MS, undefined, target),
      setFound,
    );
  }

  function startListed(entry: ListedPlugin, entryTarget?: string) {
    void run(
      "inspect",
      () => apiJson<PluginInspection>("backend", "POST", "/plugins/inspect", { marketplace_id: entry.marketplace_id, plugin: entry.plugin }, PLUGIN_TIMEOUT_MS, undefined, entryTarget),
      setFound,
    );
  }

  // A bot's proposal: its address, or its entry of a list; the backend of the chat's own server reviews it.
  function startRequest(proposal: PluginInstallRequest) {
    if (proposal.listed) startListed(proposal.listed, target);
    else startInspect(proposal.source);
  }

  function inspect(event: FormEvent) {
    event.preventDefault();
    // A list entry is reviewed by its id and name only, never by an address typed or shown here.
    if (request?.listed) return;
    startInspect(source);
  }

  function install() {
    if (!found) return;
    void run("install", async () => {
      const result = await apiJson<Installed>("backend", "POST", "/plugins/install", { inspection_id: found.inspection_id }, PLUGIN_TIMEOUT_MS, undefined, target);
      await onInstalled();
      if (request) {
        const pluginId = result.plugin?.id ?? "";
        const agent = request.agent;
        const failed = agent && addToBot && pluginId ? await assignPluginSkills(pluginId, agent.id, target) : null;
        return { result, pluginId, assigned: agent && failed ? { agent: agent.name, failed } : null };
      }
      return { result, pluginId: "", assigned: null };
    }, ({ result, pluginId, assigned: done }) => {
      setInstalled(result);
      setAssigned(done);
      if (request && pluginId) request.onInstalled({ pluginId, assignFailed: done?.failed ?? [] });
      else if (request) setError(t("Kurulum cevabında eklenti kimliği yok; bota bildirilemedi."));
    });
  }

  // A failed install spends the inspection on the backend, so it goes back to the address.
  const spent = found !== null && error !== null;
  const spinner = busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />;

  return (
    <Dialog onOpenChange={(next) => { if (phase !== "install") onOpenChange(next); }} open={open}>
      <DialogContent aria-label={t("Eklenti kur")} className="flex max-h-[calc(100dvh-40px)] w-[min(640px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none sm:max-w-none" data-plugin-dialog="" showCloseButton={false}>
        <div className="shrink-0 px-6 pt-5 pb-2">
          <DialogTitle className="text-[16px] leading-5 font-semibold">{t("Eklenti kur")}</DialogTitle>
          <DialogDescription className="mt-1 text-[13px] text-muted-foreground">{t("Kurmadan önce içinde ne olduğunu gör. Paketten hiçbir şey çalıştırılmaz.")}</DialogDescription>
        </div>
        <form className="flex min-h-0 flex-1 flex-col" onSubmit={inspect}>
          <div className="min-h-0 flex-1 overflow-y-auto px-6 py-3">
            {installed !== null
              ? <>
                <p className="text-[13px] leading-5 text-foreground" role="status">{installedText(installed, assigned !== null && assigned.failed.length === 0)}{assignedText(assigned)}</p>
                {!request && !assigned && installed.plugin?.id && installed.skills_installed > 0 && <AssignToBot onAssigned={setAssigned} add={(agentId) => assignPluginSkills(installed.plugin!.id!, agentId, undefined)} />}
              </>
              : found
                ? <Summary found={found} />
                : listed || request?.listed ? <Field label={t("Listeden seçilen eklenti")}>
                  <Input readOnly aria-readonly="true" className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 font-mono text-[13px]" value={(listed ?? request!.listed!).plugin} />
                </Field>
                : request ? <Field label={t("Botun önerdiği adres")}>
                  <Input readOnly aria-readonly="true" className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 font-mono text-[13px]" value={request.source} />
                </Field>
                : <Field label={t("Git adresi ya da klasör yolu")}>
                  <Input autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 font-mono text-[13px]" onChange={(event) => setSource(event.target.value)} placeholder={t("https://github.com/owner/repo#dal:alt/klasör")} required value={source} />
                </Field>}
            {phase === "inspect" && !found && (request || listed) && (
              <p className="mt-3 flex items-center gap-2 text-[13px] text-muted-foreground" role="status">{spinner}{t("İnceleniyor…")}</p>
            )}
            {error && <p className="mt-3 text-[12px] text-warning" role="alert">{error}</p>}
          </div>
          <div className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-border)] px-6 py-4">
            <button className={SECONDARY} disabled={phase === "install"} onClick={() => onOpenChange(false)} type="button">{installed !== null ? t("Kapat") : t("Vazgeç")}</button>
            {installed === null && !found && !listed && !request?.listed && <button className={PRIMARY} disabled={busy || !source.trim()} type="submit">{spinner}{t("İncele")}</button>}
            {installed === null && found && !spent && request?.agent && (
              <label className="mr-auto flex items-center gap-2 text-[13px] text-foreground" data-add-to-bot="">
                <input checked={addToBot} disabled={busy} onChange={(event) => setAddToBot(event.target.checked)} type="checkbox" />
                {t("Bu bota da ekle ({agentName})", { agentName: request.agent.name })}
              </label>
            )}
            {installed === null && found && !spent && <button className={PRIMARY} disabled={busy || found.install.length === 0} onClick={install} type="button">{spinner}{t("Kur")}</button>}
            {installed === null && !found && error !== null && (request || listed) && (
              <button className={PRIMARY} onClick={() => { setError(null); if (request) startRequest(request); else if (listed) startListed(listed); }} type="button">{t("Yeniden dene")}</button>
            )}
            {installed === null && spent && <button className={PRIMARY} onClick={() => { setFound(null); setError(null); if (request?.listed) startRequest(request); else if (listed) startListed(listed); }} type="button">{t("Yeniden incele")}</button>}
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
