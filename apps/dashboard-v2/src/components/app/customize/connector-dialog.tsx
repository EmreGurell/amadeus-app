import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { CircleX, Eye, EyeOff, LoaderCircle, Plug, Plus, Terminal, Trash2, X } from "@/components/icons";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { CustomizeField as Field } from "@/components/app/customize/agent-dialog-ui";
import { useConnectionSignIn } from "@/hooks/use-connection-sign-in";
import { apiJson, ApiError, type DashboardSkill, type SkillConnection } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

type Transport = "stdio" | "http";

interface EnvironmentRow {
  id: string;
  key: string;
  value: string;
  savedSecret?: string;
  changed: boolean;
}

interface ConnectorForm {
  name: string;
  description: string;
  transport: Transport;
  command: string;
  args: string;
  env: EnvironmentRow[];
  url: string;
  bearerToken: string;
  savedBearerToken?: string;
  bearerChanged: boolean;
  botless: boolean;
}

type TestStatus = { kind: "idle" } | { kind: "testing" } | { kind: "connected" } | { kind: "error"; message: string };

const SECRET_PREFIX = "$SECRET:";
const EMPTY_FORM: ConnectorForm = {
  name: "", description: "", transport: "stdio", command: "", args: "", env: [], url: "",
  bearerToken: "", bearerChanged: false, botless: false,
};

function connectorFormFrom(skill: DashboardSkill): ConnectorForm {
  const connection = skill.connection;
  const env = Object.entries(connection?.env ?? {}).map(([key, value]) => value.startsWith(SECRET_PREFIX)
    ? { id: crypto.randomUUID(), key, value: "", savedSecret: value, changed: false }
    : { id: crypto.randomUUID(), key, value, changed: false });
  const bearerToken = connection?.bearer_token_env;
  const maskedBearer = bearerToken?.startsWith(SECRET_PREFIX) ? bearerToken : undefined;
  return {
    name: skill.name,
    description: skill.description,
    transport: connection?.transport ?? "stdio",
    command: connection?.command ?? "",
    args: (connection?.args ?? []).join("\n"),
    env,
    url: connection?.url ?? "",
    bearerToken: maskedBearer ? "" : bearerToken ?? "",
    savedBearerToken: maskedBearer,
    bearerChanged: false,
    botless: skill.botless ?? false,
  };
}

function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    try {
      const body = JSON.parse(error.body) as { message?: unknown };
      if (typeof body.message === "string") return body.message;
      if (Array.isArray(body.message)) return body.message.join(" · ");
    } catch (parseError) {
      if (error.body.trim()) return error.body;
      return String(parseError);
    }
  }
  return error instanceof Error ? error.message : t("Bilinmeyen hata");
}

function fieldClassName(): string {
  return "h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 text-[13px] text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0";
}

function validateEnvironment(rows: EnvironmentRow[]): string | null {
  const keys = new Set<string>();
  for (const row of rows) {
    const key = row.key.trim();
    if (!key && (row.value || row.savedSecret)) return t("Her ortam değişkeni için bir anahtar gerekli.");
    if (!key) continue;
    if (key.includes("=") || key.includes("\n")) return t("Geçersiz ortam değişkeni anahtarı: {key}", { key });
    if (keys.has(key)) return t("Ortam değişkeni iki kez tanımlanmış: {key}", { key });
    keys.add(key);
  }
  return null;
}

function connectionFrom(form: ConnectorForm, previous?: SkillConnection | null): SkillConnection {
  const observeTool = previous?.observe_tool ? { observe_tool: previous.observe_tool } : {};
  if (form.transport === "http") {
    const token = form.bearerChanged ? form.bearerToken : form.savedBearerToken ?? form.bearerToken;
    return { transport: "http", url: form.url, ...(token ? { bearer_token_env: token } : {}), ...observeTool };
  }
  const env = Object.fromEntries(form.env.flatMap((row) => {
    const key = row.key.trim();
    if (!key) return [];
    const value = row.changed ? row.value : row.savedSecret ?? row.value;
    return [[key, value]];
  }));
  return {
    transport: "stdio",
    command: form.command,
    args: form.args.split("\n").map((arg) => arg.trim()).filter(Boolean),
    ...(Object.keys(env).length > 0 ? { env } : {}),
    ...(previous?.transport === "stdio" && previous.timeout ? { timeout: previous.timeout } : {}),
    ...observeTool,
  };
}

function EnvironmentFields({ rows, onChange, onAdd, onRemove, locked }: {
  rows: EnvironmentRow[];
  // A plugin connection keeps its variable names; only values change.
  locked?: boolean;
  onChange: (index: number, update: Partial<EnvironmentRow>) => void;
  onAdd: () => void;
  onRemove: (index: number) => void;
}) {
  const [visibleRows, setVisibleRows] = useState<Set<string>>(() => new Set());
  const headingId = useId();
  return (
    <div aria-labelledby={headingId} className="grid gap-2.5" role="group">
      <div className="flex items-center justify-between">
        <span className="text-[13px] font-medium leading-4 text-[var(--customize-label)]" id={headingId}>{t("Ortam değişkenleri")}</span>
        {!locked && <button className="inline-flex h-7 items-center gap-1.5 rounded-md px-2 text-[13px] text-muted-foreground hover:bg-white/5 hover:text-foreground" onClick={onAdd} type="button"><Plus size={14} />{t("Değişken ekle")}</button>}
      </div>
      {rows.map((row, index) => (
        <div className="grid grid-cols-[minmax(140px,220px)_minmax(0,1fr)_32px] items-center gap-2" key={row.id}>
          <Input aria-label={t("Ortam değişkeni {index} anahtarı", { index: index + 1 })} className={`${fieldClassName()} font-mono`} onChange={(event) => onChange(index, { key: event.target.value })} placeholder={t("ANAHTAR")} readOnly={locked} value={row.key} />
          <div className="relative">
            <Input aria-label={t("Ortam değişkeni {index} değeri", { index: index + 1 })} autoComplete="new-password" className={`${fieldClassName()} pr-10 font-mono`} onChange={(event) => onChange(index, { value: event.target.value, changed: true })} placeholder={row.savedSecret && !row.changed ? "••••••••••••" : t("Değer")} type={visibleRows.has(row.id) ? "text" : "password"} value={row.value} />
            <button aria-label={visibleRows.has(row.id) ? t("Ortam değişkeni değerini gizle") : t("Ortam değişkeni değerini göster")} className="absolute top-1/2 right-2 flex size-6 -translate-y-1/2 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground" onClick={() => setVisibleRows((current) => { const next = new Set(current); if (next.has(row.id)) next.delete(row.id); else next.add(row.id); return next; })} type="button">{visibleRows.has(row.id) ? <EyeOff size={15} /> : <Eye size={15} />}</button>
          </div>
          <button aria-label={t("Ortam değişkeni {index} satırını kaldır", { index: index + 1 })} className="flex size-8 items-center justify-center rounded-lg text-[var(--customize-hint)] hover:bg-white/5 hover:text-foreground disabled:opacity-30" disabled={locked} onClick={() => onRemove(index)} type="button"><Trash2 size={15} /></button>
        </div>
      ))}
    </div>
  );
}

function ConnectionFields({ form, onProfileChange, onConnectionChange, locked, signIn }: {
  signIn: ReactNode;
  form: ConnectorForm;
  locked?: boolean;
  onProfileChange: (next: ConnectorForm) => void;
  onConnectionChange: (next: ConnectorForm) => void;
}) {
  return (
    <div className="grid gap-4">
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("Ad")}><Input autoFocus className={fieldClassName()} onChange={(event) => onProfileChange({ ...form, name: event.target.value })} required value={form.name} /></Field>
        <Field label={t("Açıklama")}><Input className={fieldClassName()} onChange={(event) => onProfileChange({ ...form, description: event.target.value })} required value={form.description} /></Field>
      </div>
      <Field label={t("Bağlantı")} mode="group">
        <div className="flex w-fit rounded-lg border border-[var(--customize-divider)] bg-[var(--customize-input)] p-1">
          {(["stdio", "http"] as const).map((transport) => <button aria-pressed={form.transport === transport} disabled={locked} className={`h-[26px] min-w-[68px] rounded-sm px-3 text-[13px] transition-colors ${form.transport === transport ? "bg-[var(--customize-selected)] font-semibold text-foreground" : "font-medium text-muted-foreground hover:text-foreground"}`} key={transport} onClick={() => onConnectionChange({ ...form, transport })} type="button">{transport}</button>)}
        </div>
      </Field>
      {locked && <p className="rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5 text-[12px] leading-4 text-[var(--customize-hint)]">{t("Bu bağlantı bir eklentiden geldi: komut, argümanlar ve adres değiştirilemez. Gizli değerler değiştirilebilir. Başka bir komut için kaldırıp yeniden ekle.")}</p>}
      {form.transport === "stdio" ? <StdioFields form={form} locked={locked} onChange={onConnectionChange} /> : <><HttpFields form={form} locked={locked} onChange={onConnectionChange} />{signIn}</>}
      <label className="flex items-start gap-2.5 text-[13px] text-foreground">
        <input checked={form.botless} className="mt-0.5 size-4 accent-[var(--customize-accent)]" data-botless="" onChange={() => onProfileChange({ ...form, botless: !form.botless })} type="checkbox" />
        <span>{t("Botsuz sohbetlerde de kullan")}<span className="mt-0.5 block text-[12px] leading-4 text-[var(--customize-hint)]">{t("Bot seçmeden açtığın sohbetler de bu bağlantıyı kullanabilir.")}</span></span>
      </label>
    </div>
  );
}

function StdioFields({ form, onChange, locked }: { form: ConnectorForm; onChange: (next: ConnectorForm) => void; locked?: boolean }) {
  return (
    <>
      <Field label={t("Komut")}>{(controlId) => <div className="relative"><Terminal aria-hidden="true" className="absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" /><Input id={controlId} className={`${fieldClassName()} pl-9 font-mono`} onChange={(event) => onChange({ ...form, command: event.target.value })} placeholder="npx" readOnly={locked} required value={form.command} /></div>}</Field>
      <Field label={<span className="flex items-center gap-2"><span>{t("Argümanlar")}</span><span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("satır başına bir argüman")}</span></span>}><Textarea className="min-h-[62px] resize-y rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5 font-mono text-[13px] leading-5 text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0" onChange={(event) => onChange({ ...form, args: event.target.value })} placeholder={'-y\n@some/mcp-server'} readOnly={locked} value={form.args} /></Field>
      <EnvironmentFields
        locked={locked}
        onAdd={() => onChange({ ...form, env: [...form.env, { id: crypto.randomUUID(), key: "", value: "", changed: true }] })}
        onChange={(index, update) => onChange({ ...form, env: form.env.map((row, rowIndex) => rowIndex === index ? { ...row, ...update } : row) })}
        onRemove={(index) => onChange({ ...form, env: form.env.filter((_, rowIndex) => rowIndex !== index) })}
        rows={form.env}
      />
      <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{t("Gizli değerler yalnız senin okuyabildiğin bir dosyada tutulur, arayüze geri dönmez.")}</p>
    </>
  );
}

function HttpFields({ form, onChange, locked }: { form: ConnectorForm; onChange: (next: ConnectorForm) => void; locked?: boolean }) {
  const storedBearer = form.savedBearerToken && !form.bearerChanged;
  const [showBearer, setShowBearer] = useState(false);
  return (
    <>
      <Field label={t("URL")}><Input className={fieldClassName()} onChange={(event) => onChange({ ...form, url: event.target.value })} placeholder="https://…" readOnly={locked} required value={form.url} /></Field>
      <Field label={t("Erişim anahtarı · isteğe bağlı")}>{(controlId) => <div className="relative"><Input id={controlId} autoComplete="new-password" className={`${fieldClassName()} pr-10 font-mono`} onChange={(event) => onChange({ ...form, bearerToken: event.target.value, bearerChanged: true })} placeholder={storedBearer ? "••••••••••••" : t("Bearer token")} type={showBearer ? "text" : "password"} value={form.bearerToken} /><button aria-label={showBearer ? t("Bearer tokenı gizle") : t("Bearer tokenı göster")} className="absolute top-1/2 right-2 flex size-6 -translate-y-1/2 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground" onClick={() => setShowBearer((value) => !value)} type="button">{showBearer ? <EyeOff size={15} /> : <Eye size={15} />}</button></div>}</Field>
      <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{storedBearer ? t("Gizli değer saklı; yeni değer girersen değiştirilir.") : t("Gizli değerler yalnız senin okuyabildiğin bir dosyada tutulur, arayüze geri dönmez.")}</p>
      <p className="rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5 text-[12px] leading-4 text-[var(--customize-hint)]">{t("Sunucu istiyorsa erişim anahtarını (Bearer token) buraya yaz.")}</p>
    </>
  );
}

export function ConnectorDialog({ open, skill, onOpenChange, onSaved }: {
  open: boolean;
  skill?: DashboardSkill;
  onOpenChange: (open: boolean) => void;
  onSaved: () => Promise<void>;
}) {
  const [form, setForm] = useState<ConnectorForm>(EMPTY_FORM);
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  const [testStatus, setTestStatus] = useState<TestStatus>({ kind: "idle" });
  const [connectionDirty, setConnectionDirty] = useState(false);
  const testRequestId = useRef(0);
  const formElement = useRef<HTMLFormElement>(null);
  const browser = useConnectionSignIn();
  const { waiting, saving, cancel } = browser;

  useEffect(() => {
    testRequestId.current += 1;
    cancel();
    if (!open) return;
    setForm(skill ? connectorFormFrom(skill) : EMPTY_FORM);
    setFormError(null);
    setTestStatus({ kind: "idle" });
    setConnectionDirty(false);
  }, [open, skill, cancel]);

  const updateProfile = (next: ConnectorForm) => { setForm(next); setTestStatus({ kind: "idle" }); };
  const updateConnection = (next: ConnectorForm) => {
    testRequestId.current += 1;
    setForm(next);
    setTestStatus({ kind: "idle" });
    setConnectionDirty(true);
  };
  const close = (nextOpen: boolean) => { if (!busy && !saving) onOpenChange(nextOpen); };

  // The saved address is the one that is signed in to; another one has to be saved first.
  const addressChanged = Boolean(skill) && form.url !== (skill?.connection?.url ?? "");
  async function signIn() {
    if (!formElement.current?.reportValidity()) return;
    const saved = await browser.start(form.url, skill ? { skill_id: skill.id } : { name: form.name, description: form.description, ...(form.botless ? { botless: true } : {}) }, form.name);
    if (!saved) return;
    // Signing in to a saved connection changes nothing else; this choice goes with it.
    if (skill && form.botless !== (skill.botless ?? false)) {
      try {
        await apiJson<DashboardSkill>("backend", "PUT", `/skills/${encodeURIComponent(saved.id)}`, { botless: form.botless });
      } catch (cause) {
        await onSaved();
        setFormError(errorMessage(cause));
        return;
      }
    }
    await onSaved();
    onOpenChange(false);
  }

  async function testConnection() {
    const environmentError = validateEnvironment(form.env);
    if (environmentError) { setTestStatus({ kind: "error", message: environmentError }); return; }
    const requestId = ++testRequestId.current;
    setTestStatus({ kind: "testing" });
    try {
      const result = await apiJson<{ connected: boolean; reason?: string }>("gateway", "POST", "/v1/skills/test-connection", { connection: connectionFrom(form, skill?.connection), ...(skill ? { skill_id: skill.id } : {}) });
      if (requestId !== testRequestId.current) return;
      setTestStatus(result.connected ? { kind: "connected" } : { kind: "error", message: result.reason === "denied" ? t("Sunucu giriş ya da geçerli bir anahtar istiyor.") : t("Bağlantı kurulamadı.") });
    } catch (cause) {
      if (requestId !== testRequestId.current) return;
      setTestStatus({ kind: "error", message: errorMessage(cause) });
    }
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const environmentError = form.transport === "stdio" ? validateEnvironment(form.env) : null;
    if (environmentError) { setFormError(environmentError); return; }
    setBusy(true);
    setFormError(null);
    const body = {
      name: form.name,
      description: form.description,
      type: "mcp" as const,
      ...(form.botless !== (skill?.botless ?? false) ? { botless: form.botless } : {}),
      ...(!skill ? { tags: [] } : {}),
      ...(!skill || connectionDirty ? { connection: connectionFrom(form, skill?.connection) } : {}),
      ...(!skill ? { source: "authored" as const } : {}),
    };
    try {
      await apiJson<DashboardSkill>("backend", skill ? "PUT" : "POST", skill ? `/skills/${encodeURIComponent(skill.id)}` : "/skills", body);
      await onSaved();
      onOpenChange(false);
    } catch (cause) {
      setFormError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <style>{`body:has([data-customize-dialog]) [data-slot="dialog-overlay"]{background:var(--overlay-scrim)!important;backdrop-filter:none!important}`}</style>
      <Dialog onOpenChange={close} open={open}>
        <DialogContent aria-label={skill ? t("Bağlantıyı düzenle") : t("Bağlantı ekle")} className="flex h-[min(700px,calc(100dvh-40px))] max-h-[calc(100dvh-40px)] w-[min(640px,calc(100vw-32px))] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none" data-customize-dialog="" showCloseButton={false}>
          <DialogTitle className="sr-only">{skill ? t("Bağlantıyı düzenle") : t("Bağlantı ekle")}</DialogTitle>
          <DialogDescription className="sr-only">{t("Bağlantı oluştur veya düzenle.")}</DialogDescription>
          <header className="flex shrink-0 items-start justify-between px-6 pt-5 pb-4">
            <div><h2 className="text-[16px] font-semibold leading-5">{skill ? t("{skillName} · Düzenle", { skillName: skill.name }) : t("Yeni bağlantı")}</h2><p className="mt-1 text-[13px] leading-4 text-muted-foreground">{t("Botların kullanacağı bir MCP sunucusu bağla.")}</p></div>
            <button aria-label={t("Dialog'u kapat")} className="flex size-7 items-center justify-center rounded-lg text-muted-foreground hover:bg-white/5 hover:text-foreground" onClick={() => close(false)} type="button"><X aria-hidden="true" size={16} /></button>
          </header>
          <form className="flex min-h-0 flex-1 flex-col" onSubmit={save} ref={formElement}>
            <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
              <div className="grid gap-4">
                {skill?.source === "github" && <ConnectorSource skill={skill} />}
                <ConnectionFields form={form} locked={Boolean(skill?.plugin_id)} onConnectionChange={updateConnection} onProfileChange={updateProfile}
                  signIn={<SignInRow addressChanged={addressChanged} disabled={busy || waiting || addressChanged || !form.url.trim()} error={browser.error} onStart={() => void signIn()} state={skill?.connection?.oauth} waiting={waiting} />} />
              </div>
            </div>
            {formError && <p className="shrink-0 px-6 pb-2 text-[12px] text-warning" role="alert">{formError}</p>}
            <footer className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-t border-[var(--customize-divider)] px-6 py-4">
              <div className="flex min-w-0 items-center gap-3">
                <button className="inline-flex h-8 shrink-0 items-center gap-2 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={busy || waiting || testStatus.kind === "testing" || (form.transport === "stdio" ? !form.command.trim() : !form.url.trim())} onClick={() => void testConnection()} type="button">{testStatus.kind === "testing" ? <LoaderCircle className="animate-spin" size={14} /> : <Plug aria-hidden="true" size={14} />}{t("Bağlantıyı dene")}</button>
                <TestResult status={testStatus} />
              </div>
              <div className="flex gap-2">
                <button className="h-8 min-w-20 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={busy || saving} onClick={() => close(false)} type="button">{t("Vazgeç")}</button>
                <button className="inline-flex h-8 min-w-20 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] disabled:opacity-50" disabled={busy || waiting} type="submit">{busy && <LoaderCircle className="animate-spin" size={13} />}{t("Kaydet")}</button>
              </div>
            </footer>
          </form>
        </DialogContent>
      </Dialog>
    </>
  );
}

function SignInRow({ state, waiting, error, disabled, addressChanged, onStart }: {
  state?: SkillConnection["oauth"];
  waiting: boolean;
  error: string | null;
  disabled: boolean;
  addressChanged: boolean;
  onStart: () => void;
}) {
  const text = waiting ? t("Tarayıcıda açılan sayfada girişi tamamla, sonra buraya dön.")
    : addressChanged ? t("Adres değişti; giriş yapmak için önce kaydet.")
      : state === "expired" ? t("Girişin süresi doldu")
        : state ? t("Tarayıcıdan giriş yapıldı.") : t("Sunucu hesabınla giriş istiyorsa anahtar yerine tarayıcıda giriş yap.");
  return <div className="grid gap-2 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5" data-sign-in-row="">
    <div className="flex items-center justify-between gap-3">
      <p className={`text-[12px] leading-4 ${state === "expired" && !waiting ? "text-warning" : "text-[var(--customize-hint)]"}`} role="status">{text}</p>
      <button className="inline-flex h-8 shrink-0 items-center gap-2 rounded-lg border border-[var(--customize-border)] px-3 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={disabled} onClick={onStart} type="button">{waiting && <LoaderCircle aria-hidden="true" className="animate-spin" size={14} />}{waiting ? t("Bekleniyor…") : state ? t("Yeniden giriş yap") : t("Tarayıcıda giriş yap")}</button>
    </div>
    {error && <p className="text-[12px] leading-4 text-warning" role="alert">{error}</p>}
  </div>;
}

function ConnectorSource({ skill }: { skill: DashboardSkill }) {
  return <div className="grid gap-1 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5 text-[12px] text-[var(--customize-hint)]"><span>{t("GitHub kaynaklı bağlantı")}</span><span className="truncate">{skill.repo_url}</span><span className="truncate">{skill.source_path || t("Repo geneli")}</span></div>;
}

function TestResult({ status }: { status: TestStatus }) {
  if (status.kind === "connected") return <p className="flex items-center gap-1.5 truncate text-[13px] text-success" role="status"><span aria-hidden="true" className="size-1.5 shrink-0 rounded-full bg-success" />{t("Bağlı")}</p>;
  if (status.kind === "error") return <p className="flex min-w-0 items-center gap-1.5 truncate text-[13px] text-error" role="alert"><CircleX size={13} />{status.message}</p>;
  return null;
}
