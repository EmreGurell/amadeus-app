import { useEffect, useRef, useState } from "react";
import { FolderOpen, Search, Terminal } from "@/components/icons";
import { apiJson, type AccountStatus, type Project } from "@/lib/api";
import {
  claudeImportAccounts, claudeImportErrorMessage, createContinuedChat, importClaudeSession, isFolderProblem,
  findClaudeSessions, type ClaudeSessionRow,
} from "@/lib/claude-import";
import { useAccountLabels } from "@/hooks/use-account-labels";
import { pickFolder as defaultPickFolder } from "@/lib/folder-picker";
import { abbreviateHomePath } from "@/lib/project-path";
import { readModelCatalog } from "@/components/app/model-picker";
import { formatSearchDate } from "@/components/app/search-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { t } from "@amadeus/chat-core/i18n";

const SEARCH_DEBOUNCE_MS = 250;
const COPY_NOTE = t("Kopyası sürdürülür; terminaldeki sohbet değişmez.");

type ListState =
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | { kind: "ready"; rows: ClaudeSessionRow[]; cursor: string; loadingMore: boolean; moreError: string | null };

// Aranan metin ve sayfalar: her arama baştan başlar, eski cevap yenisinin üstüne yazmaz.
function useClaudeSessionList(query: string) {
  const [state, setState] = useState<ListState>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);
  const generation = useRef(0);
  useEffect(() => {
    const mine = ++generation.current;
    setState({ kind: "loading" });
    const timer = window.setTimeout(() => {
      findClaudeSessions({ query }, () => mine === generation.current).then((page) => {
        if (mine === generation.current) setState({ kind: "ready", rows: page.sessions, cursor: page.next_cursor, loadingMore: false, moreError: null });
      }).catch((error: unknown) => {
        if (mine === generation.current) setState({ kind: "error", message: claudeImportErrorMessage(error, t("Sohbetler listelenemedi.")) });
      });
    }, query ? SEARCH_DEBOUNCE_MS : 0);
    return () => { window.clearTimeout(timer); generation.current += 1; };
  }, [query, attempt]);
  const loadMore = () => {
    if (state.kind !== "ready" || !state.cursor || state.loadingMore) return;
    const mine = generation.current;
    const { cursor } = state;
    setState({ ...state, loadingMore: true, moreError: null });
    findClaudeSessions({ query, cursor }, () => mine === generation.current).then((page) => {
      if (mine !== generation.current) return;
      setState((current) => {
        if (current.kind !== "ready") return current;
        const known = new Set(current.rows.map((row) => row.id));
        return { kind: "ready", rows: [...current.rows, ...page.sessions.filter((row) => !known.has(row.id))],
          cursor: page.next_cursor, loadingMore: false, moreError: null };
      });
    }).catch((error: unknown) => {
      if (mine !== generation.current) return;
      setState((current) => current.kind === "ready"
        ? { ...current, loadingMore: false, moreError: claudeImportErrorMessage(error, t("Devamı yüklenemedi.")) } : current);
    });
  };
  return { state, loadMore, retry: () => setAttempt((value) => value + 1) };
}

type AccountsState =
  | { kind: "loading" }
  | { kind: "error" }
  | { kind: "ready"; accounts: AccountStatus[] };

function useClaudeAccounts(enabled: boolean) {
  const [state, setState] = useState<AccountsState>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!enabled) return;
    let active = true;
    setState({ kind: "loading" });
    apiJson<AccountStatus[]>("backend", "GET", "/accounts").then((rows) => {
      if (active) setState({ kind: "ready", accounts: claudeImportAccounts(rows) });
    }).catch(() => { if (active) setState({ kind: "error" }); });
    return () => { active = false; };
  }, [enabled, attempt]);
  return { state, retry: () => setAttempt((value) => value + 1) };
}

function folderLabel(workdir: string, homeDir: string): string {
  return workdir ? abbreviateHomePath(workdir, homeDir) : t("Klasör bilinmiyor");
}

function SessionRow({ row, homeDir, onPick }: { row: ClaudeSessionRow; homeDir: string; onPick: () => void }) {
  const reasonId = `claude-import-reason-${row.id}`;
  return <li className="border-b border-[var(--tone-25262a)]">
    <button aria-describedby={row.too_large ? reasonId : undefined} className="flex min-h-[52px] w-full items-center gap-3 rounded-sm py-2.5 text-left hover:bg-white/5 focus-visible:outline focus-visible:outline-ring disabled:cursor-not-allowed disabled:opacity-50 disabled:hover:bg-transparent" disabled={row.too_large} onClick={onPick} type="button">
      <Terminal aria-hidden="true" className="shrink-0 text-text-dim" size={16} strokeWidth={1.7} />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-[13px] leading-[17px] text-foreground">{row.title}</span>
        <span className="mt-0.5 block truncate text-[12px] leading-[15px] text-text-dim" title={row.workdir}>{folderLabel(row.workdir, homeDir)}{!row.workdir_ok && row.workdir ? t(" · klasör yok ya da izinli değil") : ""}</span>
        {row.too_large && <span className="mt-0.5 block text-[12px] leading-[15px] text-error" id={reasonId}>{t("Çok büyük (64 MB üstü); burada sürdürülemez.")}</span>}
      </span>
      <span className="shrink-0 text-[12px] text-text-dim">{formatSearchDate(row.updated_at)}</span>
    </button>
  </li>;
}

function ListStep({ homeDir, onPick, onClose }: { homeDir: string; onPick: (row: ClaudeSessionRow) => void; onClose: () => void }) {
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState("");
  useEffect(() => {
    const timer = window.setTimeout(() => setSearch(query.trim()), SEARCH_DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [query]);
  const list = useClaudeSessionList(search);
  const { state } = list;
  return <>
    <div className="flex h-[420px] min-h-0 flex-col px-6 pb-6">
      <div className="relative shrink-0">
        <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-text-dim" size={16} />
        <Input aria-label={t("Sohbet ya da klasör ara")} autoFocus className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--tone-131417)] pr-3 pl-8 text-[12px]" onChange={(event) => setQuery(event.currentTarget.value)} placeholder={t("Sohbet ya da klasör ara")} value={query} />
      </div>
      <p className="mt-2 shrink-0 text-[12px] leading-4 text-text-dim">{COPY_NOTE}</p>
      <div className="mt-2 min-h-0 flex-1 overflow-auto">
        {(state.kind === "loading" || query.trim() !== search) && <p className="flex items-center gap-2 py-5 text-[12px] text-text-dim" role="status"><Spinner aria-hidden="true" className="size-3.5" />{t("Sohbetler yükleniyor…")}</p>}
        {state.kind === "error" && query.trim() === search && <div className="py-5">
          <p className="text-[12px] text-error" role="alert">{state.message}</p>
          <Button className="mt-3 h-8 rounded-full text-[12px]" onClick={list.retry} type="button" variant="outline">{t("Tekrar dene")}</Button>
        </div>}
        {state.kind === "ready" && query.trim() === search && (state.rows.length === 0
          ? <p className="py-5 text-[12px] text-text-dim">{search ? t("Aramayla eşleşen sohbet yok") : t("Terminalde başlatılmış Claude Code sohbeti bulunamadı")}</p>
          : <ul aria-label={t("Claude Code sohbetleri")}>
            {state.rows.map((row) => <SessionRow homeDir={homeDir} key={row.id} onPick={() => onPick(row)} row={row} />)}
          </ul>)}
        {state.kind === "ready" && query.trim() === search && state.moreError && <p className="py-2 text-[12px] text-error" role="alert">{state.moreError}</p>}
        {state.kind === "ready" && query.trim() === search && state.cursor && <div className="py-3">
          <Button className="h-8 rounded-full text-[12px]" disabled={state.loadingMore} onClick={list.loadMore} type="button" variant="outline">{state.loadingMore && <Spinner aria-label={t("Daha fazla yükleniyor")} className="size-3.5" />}{t("Daha fazla")}</Button>
        </div>}
      </div>
    </div>
    <DialogFooter className="m-0 shrink-0 flex-row justify-end gap-2 border-t border-[var(--customize-border)] bg-transparent px-6 py-4">
      <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" onClick={onClose} type="button" variant="outline">{t("Vazgeç")}</Button>
    </DialogFooter>
  </>;
}

function AccountChoice({ accounts, value, onChange, disabled }: {
  accounts: AccountStatus[]; value: string; onChange: (id: string) => void; disabled: boolean;
}) {
  // Hesabın kullanıcının tanıdığı adı; yüklenene dek kimliği.
  const labels = useAccountLabels(...accounts.map((account) => account.id));
  return <fieldset className="min-w-0" disabled={disabled}>
    <legend className="text-[12px] font-medium text-foreground">{t("Hesap")}</legend>
    <div className="mt-1.5 flex flex-col gap-1">
      {accounts.map((account, index) => <label className="flex min-h-8 cursor-pointer items-center gap-2 rounded-sm px-1 text-[13px] text-foreground hover:bg-white/5" key={account.id}>
        <input checked={value === account.id} className="size-3.5" name="claude-import-account" onChange={() => onChange(account.id)} type="radio" value={account.id} />
        <span className="truncate" title={account.id}>{labels[index] ?? account.id}</span>
      </label>)}
    </div>
  </fieldset>;
}

function ConfirmStep({ row, homeDir, projects, pickFolder, onBack, onClose, onOpenChat }: {
  row: ClaudeSessionRow; homeDir: string; projects: readonly Project[]; pickFolder: () => Promise<string | null>;
  onBack: () => void; onClose: () => void; onOpenChat: (sessionId: number) => void;
}) {
  const accounts = useClaudeAccounts(true);
  const [accountId, setAccountId] = useState("");
  // Seçilen klasör; boşsa gateway sohbetin kendi klasörünü kullanır (workdir_ok iken).
  const [chosen, setChosen] = useState("");
  const [needsFolder, setNeedsFolder] = useState(!row.workdir_ok);
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const [error, setError] = useState<string | null>(null);
  // Pencere kapandıysa sohbet kurulmaz ve açılmaz (kişi vazgeçti); kopya hesapta zararsız kalır.
  const mounted = useRef(true);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  const available = accounts.state.kind === "ready" ? accounts.state.accounts : [];
  const selected = available.some((account) => account.id === accountId) ? accountId : available.length === 1 ? available[0].id : "";
  const folder = chosen || (needsFolder ? "" : row.workdir);
  const canContinue = !busy && selected !== "" && folder !== "";

  const choose = async () => {
    try {
      const picked = await pickFolder();
      if (picked) { setChosen(picked); setNeedsFolder(false); setError(null); }
    } catch { setError(t("Klasör seçici açılamadı.")); }
  };

  const submit = async () => {
    if (busyRef.current || !canContinue) return;
    busyRef.current = true;
    setBusy(true);
    setError(null);
    try {
      const result = await importClaudeSession(row.id, { account_id: selected, ...(chosen ? { workdir: chosen } : {}) });
      if (!mounted.current) return;
      const model = result.model && readModelCatalog("claude", selected)?.models.some((entry) => entry.id === result.model) ? result.model : undefined;
      const created = await createContinuedChat({ result, fallbackTitle: row.title, accountId: selected, ...(model ? { model } : {}), projects });
      if (!mounted.current) return;
      onOpenChat(created.id);
      onClose();
    } catch (reason) {
      if (isFolderProblem(reason)) { setNeedsFolder(true); setChosen(""); }
      setError(claudeImportErrorMessage(reason, t("Sohbet sürdürülemedi.")));
    } finally {
      busyRef.current = false;
      setBusy(false);
    }
  };

  return <>
    <div className="flex min-h-0 flex-col gap-4 px-6 pb-6">
      <div className="min-w-0">
        <p className="truncate text-[13px] leading-[17px] text-foreground">{row.title}</p>
        <p className="mt-0.5 truncate text-[12px] leading-[15px] text-text-dim" title={row.workdir}>{folderLabel(row.workdir, homeDir)} · {formatSearchDate(row.updated_at)}</p>
      </div>
      {accounts.state.kind === "loading" && <p className="flex items-center gap-2 text-[12px] text-text-dim" role="status"><Spinner aria-hidden="true" className="size-3.5" />{t("Hesaplar yükleniyor…")}</p>}
      {accounts.state.kind === "error" && <div>
        <p className="text-[12px] text-error" role="alert">{t("Hesaplar yüklenemedi.")}</p>
        <Button className="mt-2 h-8 rounded-full text-[12px]" onClick={accounts.retry} type="button" variant="outline">{t("Tekrar dene")}</Button>
      </div>}
      {accounts.state.kind === "ready" && (available.length === 0
        ? <p className="text-[12px] text-error" role="alert">{t("Etkin bir Claude hesabı yok. Ayarlar > Sağlayıcılar'dan bir hesap ekle.")}</p>
        : <AccountChoice accounts={available} disabled={busy} onChange={setAccountId} value={selected} />)}
      <div className="min-w-0">
        <p className="text-[12px] font-medium text-foreground">{t("Klasör")}</p>
        <div className="mt-1.5 flex items-center gap-2">
          <p className="min-w-0 flex-1 truncate text-[13px] text-foreground" title={folder}>{folder ? folderLabel(folder, homeDir) : t("Klasör seçilmedi")}</p>
          <Button className="h-8 shrink-0 rounded-lg border-[var(--customize-border)] px-3 text-[12px]" disabled={busy} onClick={() => void choose()} type="button" variant="outline"><FolderOpen aria-hidden="true" size={14} />{folder ? t("Değiştir") : t("Klasör seç")}</Button>
        </div>
        {needsFolder && !chosen && <p className="mt-1.5 text-[12px] leading-4 text-text-dim">{t("Sohbetin klasörü bulunamadı ya da izinli değil; devam etmek için bir klasör seç.")}</p>}
      </div>
      <p className="text-[12px] leading-4 text-text-dim">{COPY_NOTE}</p>
      {error && <p className="text-[12px] leading-[18px] text-error" role="alert">{error}</p>}
    </div>
    <DialogFooter className="m-0 shrink-0 flex-row justify-end gap-2 border-t border-[var(--customize-border)] bg-transparent px-6 py-4">
      <Button className="h-8 rounded-lg border-[var(--customize-border)] px-4 text-[12px]" disabled={busy} onClick={onBack} type="button" variant="outline">{t("Geri")}</Button>
      <Button className="h-8 rounded-lg px-5 text-[12px]" disabled={!canContinue} onClick={() => void submit()} type="button">{busy && <Spinner aria-label={t("Sohbet sürdürülüyor")} className="size-3.5" />}{t("Sürdür")}</Button>
    </DialogFooter>
  </>;
}

// Komut paleti > "Claude Code sohbetini sürdür": terminalde başlayan sohbetlerin listesi, sonra hesap + klasör.
export function ClaudeImportDialog({ homeDir, projects, onClose, onOpenChat, pickFolder = defaultPickFolder }: {
  homeDir: string; projects: readonly Project[]; onClose: () => void; onOpenChat: (sessionId: number) => void;
  pickFolder?: () => Promise<string | null>;
}) {
  const [picked, setPicked] = useState<ClaudeSessionRow | null>(null);
  return <Dialog onOpenChange={(open) => { if (!open) onClose(); }} open>
    <DialogContent aria-describedby="claude-import-description" className="flex max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] max-w-[520px] flex-col gap-0 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-[shadow:var(--shadow-dialog-lg)] sm:max-w-[520px]" overlayClassName="bg-[var(--tone-050506)]/[0.62]">
      <DialogHeader className="shrink-0 gap-0 px-6 pt-5 pb-5">
        <DialogTitle className="text-[16px] leading-5 font-semibold">{t("Claude Code sohbetini sürdür")}</DialogTitle>
        <DialogDescription className="mt-1 text-[12px] leading-[17px] text-muted-foreground" id="claude-import-description">
          {picked ? t("Hesabı ve klasörü seç.") : t("Terminalde başlattığın bir sohbeti seç.")}
        </DialogDescription>
      </DialogHeader>
      {picked
        ? <ConfirmStep homeDir={homeDir} onBack={() => setPicked(null)} onClose={onClose} onOpenChat={onOpenChat} pickFolder={pickFolder} projects={projects} row={picked} />
        : <ListStep homeDir={homeDir} onClose={onClose} onPick={setPicked} />}
    </DialogContent>
  </Dialog>;
}
