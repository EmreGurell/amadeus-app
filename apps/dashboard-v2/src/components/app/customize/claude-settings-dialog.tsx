import { useEffect, useRef, useState, type ReactNode } from "react";
import { LoaderCircle } from "@/components/icons";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { matchesCustomizeSearch } from "@/components/app/customize/customize-list";
import { apiJson } from "@/lib/api";
import {
  addedSkills, claudeSettingsErrorText, connectionSelectable, fetchClaudeSettings, fetchClaudeSkillBody, importBody,
  importClaudeSettings, initialChoice, isChangedError, skillSelectable, summarize,
  type ClaudeConnectionRow, type ClaudeSettingsList, type ClaudeSkillBody, type ClaudeSkillRow, type ConnectionChoice, type ResultSummary,
} from "@/lib/claude-settings";
import { assignSkillsToAgent } from "@/lib/plugin-install-request";
import { t } from "@amadeus/chat-core/i18n";

const PRIMARY = "inline-flex h-8 min-w-[80px] items-center justify-center gap-1.5 rounded-lg bg-white px-4 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90 disabled:opacity-50";
const SECONDARY = "h-8 min-w-[80px] rounded-lg border border-[var(--customize-border)] px-4 text-[13px] hover:bg-[var(--surface)] disabled:opacity-50";
const FIELD = "h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 font-mono text-[13px]";

type Phase = "loading" | "error" | "ready" | "importing" | "done";
interface AgentOption { id: string; name: string }
interface Done { summary: ResultSummary; assignFailed: string[]; agent: string | null; added: number }

function Group({ title, count, all, onAll, allLabel, children }: {
  title: string;
  count: number;
  all: boolean;
  onAll: (checked: boolean) => void;
  allLabel: string;
  children: ReactNode;
}) {
  return (
    <section aria-label={title}>
      <div className="mb-1 flex items-center justify-between gap-3">
        <h3 className="text-[13px] font-semibold text-foreground">{title} ({count})</h3>
        <label className="flex items-center gap-2 text-[12px] text-muted-foreground">
          <input aria-label={allLabel} checked={all} disabled={count === 0} onChange={(event) => onAll(event.target.checked)} type="checkbox" />
          {t("Tümünü seç")}
        </label>
      </div>
      <ul className="rounded-lg border border-[var(--customize-border)] px-3">{count === 0 ? <li className="py-2 text-[12px] text-text-dim">{t("Bulunamadı.")}</li> : children}</ul>
    </section>
  );
}

function Row({ children }: { children: ReactNode }) {
  return <li className="border-b border-[var(--customize-divider)] py-2 text-[12px] leading-4 break-words text-muted-foreground last:border-b-0">{children}</li>;
}

// The text a skill would be added with; read only when the person asks for it.
function SkillBody({ id, name }: { id: string; name: string }) {
  const [body, setBody] = useState<ClaudeSkillBody | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const live = useRef(true);
  useEffect(() => { live.current = true; return () => { live.current = false; }; }, []);
  function toggle(open: boolean) {
    if (!open || body) return;
    fetchClaudeSkillBody(id).then((value) => { if (live.current) setBody(value); }, (cause: unknown) => { if (live.current) setFailed(claudeSettingsErrorText(cause)); });
  }
  return (
    <details className="mt-1" onToggle={(event) => toggle(event.currentTarget.open)}>
      <summary className="cursor-pointer text-foreground">{t("Eklenecek metni göster")}</summary>
      {failed && <p className="mt-1 text-warning" role="alert">{failed}</p>}
      {!body && !failed && <p className="mt-1">{t("Yükleniyor…")}</p>}
      {body && (
        <pre aria-label={t("{name} eklenecek metin", { name })} className="mt-1 overflow-x-auto rounded-md border border-[var(--customize-border)] bg-[var(--customize-input)] py-1 font-mono text-[12px] leading-4">
          {body.body_lines.map((line, at) => <span className="block px-2 whitespace-pre-wrap break-all text-muted-foreground" key={at}>{line.text}</span>)}
          {body.body_truncated && <span className="block px-2 text-[var(--customize-hint)]">{t("… {morelines} satır daha", { morelines: body.more_lines })}</span>}
        </pre>
      )}
    </details>
  );
}

function SkillItem({ row, checked, onToggle }: { row: ClaudeSkillRow; checked: boolean; onToggle: (checked: boolean) => void }) {
  const selectable = skillSelectable(row);
  return (
    <Row>
      <label className="flex items-start gap-2">
        <input aria-label={t("{rowName} becerisini seç", { rowName: row.name })} checked={checked} className="mt-0.5" disabled={!selectable} onChange={(event) => onToggle(event.target.checked)} type="checkbox" />
        <span className="min-w-0">
          <span className="font-medium text-foreground">{row.name}</span>{" "}{t("· {chars} karakter", { chars: row.chars })}
          {row.status === "ayni" && <span className="ml-2 text-text-dim" data-status="ayni">{t("Zaten var")}</span>}
          {row.status === "ad_cakisiyor" && <span className="ml-2 text-warning" data-status="ad_cakisiyor">{t("Aynı adlı başka bir beceri var; “-2” ile eklenir")}</span>}
          <span className="block">{row.description}</span>
          {row.has_extra_files && <span className="block text-warning">{t("Ek dosyaları kopyalanmaz; metne klasörün yolu yazılır.")}</span>}
          {row.warnings.map((warning) => <span className="block text-warning" key={warning}>{warning}</span>)}
        </span>
      </label>
      {selectable && <div className="pl-6"><SkillBody id={row.id} name={row.name} /></div>}
    </Row>
  );
}

function ConnectionFields({ row, choice, onChange }: { row: ClaudeConnectionRow; choice: ConnectionChoice; onChange: (choice: ConnectionChoice) => void }) {
  if (row.fields.length === 0) return null;
  return (
    <div className="mt-2 grid gap-2 pl-6">
      {row.fields.map((field) => {
        const stored = row.stored_fields.includes(field.name);
        const usingStored = stored && choice.useStored[field.name] !== false;
        const label = `${row.server} · ${field.name}`;
        return (
          <div className="grid gap-1" key={field.name}>
            <span className="font-mono text-foreground">{field.name}{field.secret && <span className="ml-2 font-sans font-normal text-[var(--customize-hint)]">{t("gizli")}</span>}</span>
            {stored && (
              <label className="flex items-center gap-2 text-foreground">
                <input aria-label={t("{label}: Claude Code'daki değer kullanılacak", { label })} checked={usingStored} onChange={(event) => onChange({ ...choice, useStored: { ...choice.useStored, [field.name]: event.target.checked } })} type="checkbox" />
                {t("Claude Code'daki değer kullanılacak")}
              </label>
            )}
            {!usingStored && (
              <Input
                aria-label={label}
                autoComplete="new-password"
                className={FIELD}
                onChange={(event) => onChange({ ...choice, values: { ...choice.values, [field.name]: event.target.value } })}
                placeholder={field.secret ? (stored ? t("Başka bir değer yaz") : t("Boş bırakılabilir")) : ""}
                type={field.secret ? "password" : "text"}
                value={choice.values[field.name] ?? ""}
              />
            )}
          </div>
        );
      })}
    </div>
  );
}

function ConnectionItem({ row, checked, choice, onToggle, onChoice }: {
  row: ClaudeConnectionRow;
  checked: boolean;
  choice: ConnectionChoice;
  onToggle: (checked: boolean) => void;
  onChoice: (choice: ConnectionChoice) => void;
}) {
  const selectable = connectionSelectable(row);
  return (
    <Row>
      <label className="flex items-start gap-2">
        <input aria-label={t("{server} bağlantısını seç ({scope})", { server: row.server, scope: row.scope })} checked={checked} className="mt-0.5" disabled={!selectable} onChange={(event) => onToggle(event.target.checked)} type="checkbox" />
        <span className="min-w-0">
          <span className="font-medium text-foreground">{row.server}</span> · {row.transport} · {row.scope}
          {row.status === "var" && <span className="ml-2 text-text-dim" data-status="var">{t("Zaten var")}</span>}
          {!row.supported && <span className="ml-2 text-warning" data-status="unsupported">{t("Desteklenmiyor: {reason}", { reason: row.reason ?? "desteklenmiyor" })}</span>}
          {checked && <span className="mt-1 block font-mono break-all text-foreground">{row.transport === "http" ? row.url : row.command_line}</span>}
        </span>
      </label>
      {checked && row.warnings.length > 0 && <ul className="mt-1 grid gap-1 pl-6 text-warning">{row.warnings.map((warning) => <li key={warning}>{warning}</li>)}</ul>}
      {checked && selectable && <ConnectionFields choice={choice} onChange={onChoice} row={row} />}
    </Row>
  );
}

function resultText({ summary, assignFailed, agent, added }: Done): ReactNode {
  return (
    <div className="grid gap-3 text-[13px] leading-4 text-muted-foreground" role="status">
      <p className="text-[13px] text-foreground">{t("{added} öğe eklendi.", { added: summary.added })}</p>
      {agent && added > 0 && assignFailed.length === 0 && <p>{t("Beceriler {agent} adlı bota verildi.", { agent })}</p>}
      {agent && assignFailed.length > 0 && <p className="text-warning">{t("Şu beceriler {agent} adlı bota verilemedi: {assignFailed}. Bota elle verebilirsin.", { agent, assignFailed: assignFailed.join(", ") })}</p>}
      {!agent && added > 0 && <p>{t("Bir bota verilene kadar beceri çalışmaz.")}</p>}
      {summary.failed.length > 0 && (
        <div>
          <p className="font-semibold text-warning">{t("Eklenemeyenler")}</p>
          <ul>{summary.failed.map((item) => <li key={item.id}><span className="text-foreground">{item.name}</span>: {item.error}</li>)}</ul>
        </div>
      )}
      {summary.needsValue.length > 0 && <p className="text-warning">{t("Değer girmen gereken bağlantılar: {needsValue}. Bağlantıyı düzenleyip değerini yaz.", { needsValue: summary.needsValue.join(", ") })}</p>}
      {summary.needsSignIn.length > 0 && <p className="text-warning">{t("Giriş gerekebilecek bağlantılar: {needsSignIn}.", { needsSignIn: summary.needsSignIn.join(", ") })}</p>}
    </div>
  );
}

export function ClaudeSettingsDialog({ open, onOpenChange, onImported }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onImported: () => Promise<void>;
}) {
  const [phase, setPhase] = useState<Phase>("loading");
  const [list, setList] = useState<ClaudeSettingsList | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [skillIds, setSkillIds] = useState<Set<string>>(new Set());
  const [connectionIds, setConnectionIds] = useState<Set<string>>(new Set());
  const [choices, setChoices] = useState<Record<string, ConnectionChoice>>({});
  const [agents, setAgents] = useState<AgentOption[]>([]);
  const [agentId, setAgentId] = useState("");
  const [done, setDone] = useState<Done | null>(null);
  // A closed (or re-opened) window drops what late answers bring.
  const generation = useRef(0);
  const submitting = useRef(false);

  function reset() {
    setList(null);
    setError(null);
    setQuery("");
    setSkillIds(new Set());
    setConnectionIds(new Set());
    // Typed secrets do not outlive the window.
    setChoices({});
    setAgents([]);
    setAgentId("");
    setDone(null);
    submitting.current = false;
  }

  function load() {
    const current = ++generation.current;
    setPhase("loading");
    setError(null);
    setSkillIds(new Set());
    setConnectionIds(new Set());
    setChoices({});
    fetchClaudeSettings().then((value) => {
      if (current !== generation.current) return;
      setList(value);
      setPhase("ready");
    }, (cause: unknown) => {
      if (current !== generation.current) return;
      setError(claudeSettingsErrorText(cause));
      setPhase("error");
    });
    apiJson<AgentOption[]>("backend", "GET", "/agents").then((rows) => {
      if (current === generation.current) setAgents(rows.map((row) => ({ id: row.id, name: row.name })));
    }, () => { /* no agent choice then; the skills still land */ });
  }

  useEffect(() => {
    if (!open) return;
    reset();
    load();
    return () => { generation.current++; reset(); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const skills = (list?.skills ?? []).filter((row) => matchesCustomizeSearch(query, row.name, row.description));
  const connections = (list?.connections ?? []).filter((row) => matchesCustomizeSearch(query, row.server, row.scope, row.command_line ?? row.url ?? ""));
  const selectedSkills = list ? list.skills.filter((row) => skillIds.has(row.id) && skillSelectable(row)).length : 0;
  const selectedConnections = list ? list.connections.filter((row) => connectionIds.has(row.id) && connectionSelectable(row)).length : 0;
  const total = selectedSkills + selectedConnections;
  const busy = phase === "importing";

  const toggle = (set: Set<string>, id: string, on: boolean) => { const next = new Set(set); if (on) next.add(id); else next.delete(id); return next; };
  const toggleAll = (set: Set<string>, ids: string[], on: boolean) => { const next = new Set(set); for (const id of ids) { if (on) next.add(id); else next.delete(id); } return next; };
  const selectableSkillIds = skills.filter(skillSelectable).map((row) => row.id);
  const selectableConnectionIds = connections.filter(connectionSelectable).map((row) => row.id);

  async function submit() {
    if (!list || submitting.current || total === 0) return;
    submitting.current = true;
    const current = generation.current;
    const body = importBody(list, skillIds, connectionIds, choices);
    setPhase("importing");
    setError(null);
    try {
      const result = await importClaudeSettings(body);
      const agent = agents.find((row) => row.id === agentId);
      const added = addedSkills(result);
      const assignFailed = agent && added.length > 0 ? await assignSkillsToAgent(agent.id, added) : [];
      // The list behind the window moves even when the window was closed meanwhile.
      await onImported().catch(() => undefined);
      if (current !== generation.current) return;
      setChoices({});
      setDone({ summary: summarize(list, result, body), assignFailed, agent: agent?.name ?? null, added: added.length });
      setPhase("done");
    } catch (cause) {
      if (current !== generation.current) return;
      setError(claudeSettingsErrorText(cause));
      // The files moved under the list: nothing was added, the list has to be read again.
      setPhase(isChangedError(cause) ? "error" : "ready");
    } finally {
      if (current === generation.current) submitting.current = false;
    }
  }

  return (
    <Dialog onOpenChange={(next) => { if (!busy) onOpenChange(next); }} open={open}>
      <DialogContent aria-label={t("Claude Code'dan aktar")} className="flex max-h-[calc(100dvh-40px)] w-[min(680px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none sm:max-w-none" data-claude-settings-dialog="" showCloseButton={false}>
        <div className="shrink-0 px-6 pt-5 pb-2">
          <DialogTitle className="text-[16px] leading-5 font-semibold">{t("Claude Code'dan aktar")}</DialogTitle>
          <DialogDescription className="mt-1 text-[13px] text-muted-foreground">{t("Kopyaları eklenir; Claude Code'daki ayarların değişmez.")}</DialogDescription>
        </div>
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="grid min-h-0 flex-1 gap-4 overflow-y-auto px-6 py-3">
            {phase === "loading" && <p className="flex items-center gap-2 text-[13px] text-muted-foreground" role="status"><LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />{t("Okunuyor…")}</p>}
            {error && <p className="text-[13px] text-warning" role="alert">{error}</p>}
            {phase === "done" && done && resultText(done)}
            {(phase === "ready" || phase === "importing") && list && (
              <>
                <Input aria-label={t("Ara")} className={FIELD} disabled={busy} onChange={(event) => setQuery(event.target.value)} placeholder={t("Beceri ya da bağlantı ara")} type="search" value={query} />
                {list.truncated && <p className="text-[12px] text-warning">{t("Liste sınırlandı; bazı öğeler gösterilmiyor.")}</p>}
                <Group all={selectableSkillIds.length > 0 && selectableSkillIds.every((id) => skillIds.has(id))} allLabel={t("Becerilerin tümünü seç")} count={skills.length} onAll={(on) => setSkillIds((current) => toggleAll(current, selectableSkillIds, on))} title={t("Beceriler")}>
                  {skills.map((row) => <SkillItem checked={skillIds.has(row.id) && skillSelectable(row)} key={row.id} onToggle={(on) => setSkillIds((current) => toggle(current, row.id, on))} row={row} />)}
                </Group>
                <Group all={selectableConnectionIds.length > 0 && selectableConnectionIds.every((id) => connectionIds.has(id))} allLabel={t("Bağlantıların tümünü seç")} count={connections.length} onAll={(on) => setConnectionIds((current) => toggleAll(current, selectableConnectionIds, on))} title={t("Bağlantılar")}>
                  {connections.map((row) => (
                    <ConnectionItem
                      checked={connectionIds.has(row.id) && connectionSelectable(row)}
                      choice={choices[row.id] ?? initialChoice(row)}
                      key={row.id}
                      onChoice={(choice) => setChoices((current) => ({ ...current, [row.id]: choice }))}
                      onToggle={(on) => setConnectionIds((current) => toggle(current, row.id, on))}
                      row={row}
                    />
                  ))}
                </Group>
                {list.skipped.length > 0 && (
                  <details className="text-[12px] text-muted-foreground">
                    <summary className="cursor-pointer">{t("Okunamayanlar ({skippedLength})", { skippedLength: list.skipped.length })}</summary>
                    <ul>{list.skipped.map((item, at) => <li key={at}>{item.name}: {item.reason}</li>)}</ul>
                  </details>
                )}
                {selectedSkills > 0 && (
                  <div className="grid gap-1 text-[13px]">
                    <label className="font-medium text-[var(--customize-label)]" htmlFor="claude-settings-agent">{t("Becerileri verilecek bot (isteğe bağlı)")}</label>
                    <select className="h-9 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 text-[13px]" disabled={busy} id="claude-settings-agent" onChange={(event) => setAgentId(event.target.value)} value={agentId}>
                      <option value="">{t("Bot seçme")}</option>
                      {agents.map((agent) => <option key={agent.id} value={agent.id}>{agent.name}</option>)}
                    </select>
                    {agentId === "" && <p className="text-[12px] text-muted-foreground">{t("Bir bota verilene kadar beceri çalışmaz.")}</p>}
                  </div>
                )}
              </>
            )}
          </div>
          <p className="shrink-0 px-6 pb-2 text-[12px] text-[var(--customize-hint)]">{t("İzinler, hook'lar ve botlar aktarılmaz.")}</p>
          <div className="flex shrink-0 justify-end gap-2 border-t border-[var(--customize-border)] px-6 py-4">
            <button className={SECONDARY} disabled={busy} onClick={() => onOpenChange(false)} type="button">{phase === "done" ? t("Kapat") : t("Vazgeç")}</button>
            {phase === "error" && <button className={PRIMARY} onClick={load} type="button">{t("Yeniden dene")}</button>}
            {(phase === "ready" || phase === "importing") && <button className={PRIMARY} disabled={busy || total === 0} onClick={() => void submit()} type="button">{busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{t("Aktar{part}", { part: total > 0 ? ` (${total})` : "" })}</button>}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}
