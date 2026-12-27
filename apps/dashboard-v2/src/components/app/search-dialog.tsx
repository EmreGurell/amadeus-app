import "./search-dialog.css";
import { dispatchDeepLink, isChatDeepLink } from "@/lib/deep-link";
import { activityAt, newestActivityFirst } from "@/lib/chat-activity";
import { useEffect, useRef, useState, type ClipboardEvent, type ComponentType, type ReactNode, type RefObject } from "react";
import { Command as CommandPrimitive } from "cmdk";
import { Bell, Bot, Keyboard, ListChecks, Monitor, Palette, ShieldCheck, MessageCircle, NotebookText, Terminal, UsersRound, X } from "@/components/icons";
import { useGatewayMeta } from "@/lib/gateway-compat";
import { notesAvailable } from "@/lib/notes";
import type { Route } from "@/app-route-history";
import {
  AddFolderIcon, AutomationsIcon, CustomizeIcon, NewChatIcon, NewProjectIcon, SidebarToggleIcon,
  SettingsAccountsIcon, SettingsDevicesIcon, SettingsGeneralIcon, SettingsIcon, SettingsUsageIcon, SettingsVoiceIcon,
} from "@/components/app/icons";
import { CUSTOMIZE_PLACES, type CustomizeTab } from "@/components/app/customize/types";
import type { SettingsSection } from "@/components/app/settings-dialog";
import { apiJsonWithTimeout, type ChatSession } from "@/lib/api";
import { useVoiceDictationSupported } from "@/hooks/use-voice-dictation-support";
import { useShortcutHandlers, useShortcutOverrides } from "@/hooks/use-shortcuts";
import { effectiveBinding, formatBinding, type ShortcutId, type ShortcutOverrides } from "@/lib/shortcuts";
import { Command, CommandList } from "@/components/ui/command";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { locale, t } from "@amadeus/chat-core/i18n";

const SEARCH_DEBOUNCE_MS = 200;
const SEARCH_REQUEST_TIMEOUT_MS = 10_000;
const SEARCH_RESULT_LIMIT = 30;
const MAX_RECENT_SESSIONS = 10;
const MAX_ACTIONS = 10;
const DAY_MS = 24 * 60 * 60 * 1000;

export type SearchActionTarget =
  | { kind: "route"; route: Route }
  | { kind: "new-project" }
  | { kind: "claude-import" }
  | { kind: "settings"; section: SettingsSection }
  | { kind: "shortcut"; id: "shortcut-help" | "attention" | "toggle-sidebar" | "toggle-terminal" };

type SearchActionId =
  | "new-chat" | "new-group" | "new-project" | "add-repo" | "claude-import" | "bots" | "automations" | "review" | "notes" | "customize"
  | `customize-${Exclude<CustomizeTab, "agents">}`
  | "settings-general" | "settings-accounts" | "settings-usage" | "settings-devices" | "settings-voice" | "settings-appearance" | "settings-notifications" | "settings-shortcuts" | "settings-servers" | "settings-security" | "settings"
  | "shortcut-help" | "attention" | "toggle-sidebar" | "toggle-terminal";

type SearchActionIcon = ComponentType<{ className?: string; size?: number; "aria-hidden"?: boolean }>;

interface SearchAction {
  id: SearchActionId;
  label: string;
  group?: string;
  icon: SearchActionIcon;
  target: SearchActionTarget;
  // The in-app shortcut that does the same thing; its current keys are shown next to the action.
  shortcutId?: ShortcutId;
  // Other words the same thing is looked for by; matched, never shown.
  keywords?: string;
}

interface SearchMatch {
  kind: "title" | "message";
  snippet: string;
  match_start: number;
  match_length: number;
}

interface ChatSessionSearchResult {
  id: number;
  title: string;
  created_at: string;
  last_message_at: string;
  // Absent from an older backend, which sorts by creation; the label then falls back as before.
  last_activity_at?: string | null;
  match: SearchMatch;
}

type SearchStatus = "idle" | "loading" | "success" | "error";

interface SearchState {
  query: string;
  status: SearchStatus;
  results: ChatSessionSearchResult[];
}

interface SearchDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSelectAction: (target: SearchActionTarget) => boolean;
  onSelectSession: (sessionId: number) => boolean;
  sessions: ChatSession[];
  // The local gateway offers chat.claude_import: "Claude Code sohbetini sürdür" is listed.
  claudeImport?: boolean;
}

const EMPTY_QUERY_ACTION_IDS = new Set<SearchActionId>([
  "new-chat", "new-group", "claude-import", "automations", "notes", "customize", "settings",
]);

function searchActions(dictationSupported: boolean | null, claudeImport: boolean, notes: boolean): SearchAction[] {
  const actions: SearchAction[] = [
    { id: "new-chat", label: t("Yeni sohbet"), icon: NewChatIcon, shortcutId: "new-chat", target: { kind: "route", route: { page: "chat", sessionId: null } } },
    { id: "new-group", label: t("Yeni grup sohbeti"), icon: UsersRound, shortcutId: "new-group", target: { kind: "route", route: { page: "group-new" } } },
    { id: "new-project", label: t("Yeni proje"), icon: NewProjectIcon, target: { kind: "new-project" } },
    { id: "add-repo", keywords: t("depo repo proje"), label: t("Klasör ekle"), icon: AddFolderIcon, target: { kind: "route", route: { page: "add-repo" } } },
    { id: "bots", keywords: "ajan agent", label: t("Botlar"), icon: Bot, shortcutId: "bots", target: { kind: "route", route: { page: "customize", tab: "agents" } } },
    { id: "automations", keywords: t("zamanlama cron"), label: t("Otomasyonlar"), icon: AutomationsIcon, shortcutId: "automations", target: { kind: "route", route: { page: "automations" } } },
    { id: "review", label: t("İnceleme"), icon: ListChecks, target: { kind: "route", route: { page: "review" } } },
    { id: "customize", label: t("Özelleştir"), icon: CustomizeIcon, shortcutId: "customize", target: { kind: "route", route: { page: "customize", tab: "store" } } },
  ];

  if (notes) {
    actions.push({ id: "notes", label: t("Notlar"), icon: NotebookText, shortcutId: "notes", target: { kind: "route", route: { page: "notes" } } });
  }
  if (claudeImport) {
    actions.push({ id: "claude-import", keywords: "aktar", label: t("Claude Code sohbetini sürdür"), icon: Terminal, target: { kind: "claude-import" } });
  }
  actions.push(...CUSTOMIZE_PLACES.map(({ id, label }) => ({
    id: `customize-${id}` as const,
    label,
    group: t("Özelleştir"),
    icon: CustomizeIcon,
    target: { kind: "route" as const, route: { page: "customize" as const, tab: id } },
  })));
  actions.push(
    { id: "settings-general", keywords: t("dil language tanıtım tur tema sürüm güncelleme beta"), label: t("Genel"), group: t("Ayarlar"), icon: SettingsGeneralIcon, target: { kind: "settings", section: "general" } },
    { id: "settings-accounts", label: t("Sağlayıcılar"), group: t("Ayarlar"), icon: SettingsAccountsIcon, target: { kind: "settings", section: "accounts" } },
    { id: "settings-usage", keywords: "limit kota", label: t("Kullanım"), group: t("Ayarlar"), icon: SettingsUsageIcon, target: { kind: "settings", section: "usage" } },
    { id: "settings-devices", label: t("Cihazlar"), group: t("Ayarlar"), icon: SettingsDevicesIcon, target: { kind: "settings", section: "devices" } },
    { id: "settings-appearance", label: t("Görünüm"), group: t("Ayarlar"), icon: Palette, target: { kind: "settings", section: "appearance" } },
    { id: "settings-notifications", label: t("Bildirimler"), group: t("Ayarlar"), icon: Bell, target: { kind: "settings", section: "notifications" } },
    { id: "settings-shortcuts", label: t("Kısayollar"), group: t("Ayarlar"), icon: Keyboard, target: { kind: "settings", section: "shortcuts" } },
    { id: "settings-servers", label: t("Sunucular"), group: t("Ayarlar"), icon: Monitor, target: { kind: "settings", section: "servers" } },
    { id: "settings-security", label: t("Güvenlik"), group: t("Ayarlar"), icon: ShieldCheck, target: { kind: "settings", section: "security" } },
  );
  if (dictationSupported === true) {
    actions.push({ id: "settings-voice", label: t("Ses"), group: t("Ayarlar"), icon: SettingsVoiceIcon, target: { kind: "settings", section: "voice" } });
  }
  actions.push(
    { id: "settings", label: t("Ayarlar"), icon: SettingsIcon, shortcutId: "settings", target: { kind: "settings", section: "general" } },
    { id: "toggle-sidebar", label: t("Sol paneli aç/kapat"), icon: SidebarToggleIcon, shortcutId: "toggle-sidebar", target: { kind: "shortcut", id: "toggle-sidebar" } },
    { id: "toggle-terminal", label: t("Terminali aç/kapat"), icon: Terminal, shortcutId: "toggle-terminal", target: { kind: "shortcut", id: "toggle-terminal" } },
    { id: "attention", keywords: t("bekleyen onay"), label: t("Dikkat gerektirenler"), icon: Bell, shortcutId: "attention", target: { kind: "shortcut", id: "attention" } },
    { id: "shortcut-help", keywords: "klavye", label: t("Kısayolları göster"), icon: Keyboard, shortcutId: "shortcut-help", target: { kind: "shortcut", id: "shortcut-help" } },
  );
  return actions;
}

const lower = (value: string) => value.toLocaleLowerCase("tr-TR");
const withoutMarks = (value: string) => lower(value).normalize("NFD").replace(/\p{M}/gu, "").replaceAll("ı", "i");

// Every word has to be there, in any order. Only when nothing has them as typed are the
// Turkish letters let go, so that "kullanim" is found from an English keyboard.
function matchingActions(actions: SearchAction[], query: string): SearchAction[] {
  for (const fold of [lower, withoutMarks]) {
    const words = fold(query).split(/\s+/);
    const found = actions.filter((action) => {
      const text = fold(`${action.label} ${action.group ?? ""} ${action.keywords ?? ""}`);
      return words.every((word) => text.includes(word));
    });
    if (found.length > 0) return found;
  }
  return [];
}

export function useSearchShortcut(onOpen: () => void): void {
  useShortcutHandlers({ search: onOpen });
}

function searchPath(query: string): string {
  return `/chat/sessions/search?q=${encodeURIComponent(query)}&limit=${SEARCH_RESULT_LIMIT}`;
}

async function requestSearch(query: string, signal: AbortSignal): Promise<ChatSessionSearchResult[]> {
  return apiJsonWithTimeout<ChatSessionSearchResult[]>(
    "backend", "GET", searchPath(query), undefined, SEARCH_REQUEST_TIMEOUT_MS, signal,
  );
}

function useSessionSearch(open: boolean, query: string): SearchState & { retry: () => void } {
  const [attempt, setAttempt] = useState(0);
  const [state, setState] = useState<SearchState>({ query: "", status: "idle", results: [] });
  const normalizedQuery = query.trim();

  useEffect(() => {
    if (!open || !normalizedQuery) {
      setState({ query: normalizedQuery, status: "idle", results: [] });
      return;
    }

    let active = true;
    const controller = new AbortController();
    setState({ query: normalizedQuery, status: "loading", results: [] });
    const timer = window.setTimeout(() => {
      void requestSearch(normalizedQuery, controller.signal).then((results) => {
        if (active) setState({ query: normalizedQuery, status: "success", results });
      }).catch(() => {
        if (active && !controller.signal.aborted) setState({ query: normalizedQuery, status: "error", results: [] });
      });
    }, SEARCH_DEBOUNCE_MS);

    return () => {
      active = false;
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [attempt, normalizedQuery, open]);

  return { ...state, retry: () => setAttempt((count) => count + 1) };
}

export function formatSearchDate(value: string, now = new Date()): string {
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return "—";
  const today = new Date(now);
  today.setHours(0, 0, 0, 0);
  const targetDay = new Date(date);
  targetDay.setHours(0, 0, 0, 0);
  const yesterday = new Date(today);
  yesterday.setDate(yesterday.getDate() - 1);
  if (targetDay.getTime() === today.getTime()) return t("Bugün");
  if (targetDay.getTime() === yesterday.getTime()) return t("Dün");
  const dayDifference = Math.floor((today.getTime() - targetDay.getTime()) / DAY_MS);
  if (dayDifference > 1 && dayDifference < 7) {
    return new Intl.DateTimeFormat(locale(), { weekday: "long" }).format(date);
  }
  return new Intl.DateTimeFormat(locale(), { day: "numeric", month: "short", year: "numeric" }).format(date);
}

function HighlightedText({ text, start, length }: { text: string; start: number; length: number }): ReactNode {
  const matchStart = Math.max(0, Math.min(text.length, Math.trunc(start)));
  const matchEnd = Math.max(matchStart, Math.min(text.length, matchStart + Math.max(0, Math.trunc(length))));
  if (matchEnd === matchStart) return text;
  return <>{text.slice(0, matchStart)}<strong className="font-semibold text-foreground">{text.slice(matchStart, matchEnd)}</strong>{text.slice(matchEnd)}</>;
}

function selectAndClose(select: () => boolean, onOpenChange: (open: boolean) => void): void {
  if (select()) onOpenChange(false);
}

function RecentSessionItem({ session, onSelect }: { session: ChatSession; onSelect: () => void }) {
  return (
    <CommandPrimitive.Item className="search-row group/search-row flex min-h-9 cursor-default items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-left outline-none" onSelect={onSelect} value={`recent-${session.id}`}>
      <MessageCircle aria-hidden="true" className="shrink-0 text-text-dim" size={16} strokeWidth={1.7} />
      <span className="min-w-0 flex-1 truncate text-[13px] leading-[17px] text-foreground">{session.title}</span>
      <span className="shrink-0 text-[12px] text-text-dim opacity-0 group-hover/search-row:opacity-100 group-data-[selected=true]/search-row:opacity-100">{formatSearchDate(activityAt(session))}</span>
    </CommandPrimitive.Item>
  );
}

function SearchActionItem({ action, query, overrides, onSelect }: { action: SearchAction; query: string; overrides: ShortcutOverrides; onSelect: () => void }) {
  const Icon = action.icon;
  const labelMatch = textHighlight(action.label, query);
  const groupMatch = textHighlight(action.group ?? "", query);
  const binding = action.shortcutId ? effectiveBinding(action.shortcutId, overrides) : null;
  return (
    <CommandPrimitive.Item className="search-row group/search-row flex min-h-9 cursor-default items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-left text-[13px] leading-[17px] outline-none" onSelect={onSelect} value={`action-${action.id}`}>
      <Icon aria-hidden={true} className="shrink-0 text-text-dim" size={16} />
      <span className="min-w-0 flex-1 truncate text-foreground"><HighlightedText length={labelMatch.length} start={labelMatch.start} text={action.label} /></span>
      {action.group && <span className="shrink-0 text-[12px] leading-[14px] text-text-dim"><HighlightedText length={groupMatch.length} start={groupMatch.start} text={action.group} /></span>}
      {binding && <kbd className="shrink-0 font-sans text-[12px] text-text-dim" data-action-shortcut="">{formatBinding(binding)}</kbd>}
    </CommandPrimitive.Item>
  );
}

// match_start/match_length are offsets into match.snippet, which the backend
// may trim; the full title gets its own highlight from the query text.
function textHighlight(title: string, query: string): { start: number; length: number } {
  const start = title.toLocaleLowerCase("tr-TR").indexOf(query.toLocaleLowerCase("tr-TR"));
  return start >= 0 && query.length > 0 ? { start, length: query.length } : { start: 0, length: 0 };
}

function SearchResultItem({ result, query, onSelect }: { result: ChatSessionSearchResult; query: string; onSelect: () => void }) {
  const titleMatch = result.match.kind === "title" ? textHighlight(result.title, query) : { start: 0, length: 0 };
  return (
    <CommandPrimitive.Item className="search-row search-result-card group/search-row flex min-h-11 cursor-default items-center gap-2.5 rounded-lg px-2.5 py-1.5 text-left outline-none" onSelect={onSelect} value={`result-${result.id}`}>
      <MessageCircle aria-hidden="true" className="shrink-0 text-text-dim" size={16} strokeWidth={1.7} />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate text-[13px] leading-[17px] text-foreground"><HighlightedText length={titleMatch.length} start={titleMatch.start} text={result.title} /></span>
        <span className="truncate text-[12px] leading-[15px] text-text-dim"><HighlightedText length={result.match.match_length} start={result.match.match_start} text={result.match.snippet} /></span>
      </span>
      <span className="shrink-0 text-[12px] text-text-dim opacity-0 group-hover/search-row:opacity-100 group-data-[selected=true]/search-row:opacity-100">{formatSearchDate(result.last_activity_at || result.last_message_at || result.created_at)}</span>
    </CommandPrimitive.Item>
  );
}

function Shortcut({ keys, label }: { keys: string[]; label: string }) {
  return (
    <span className="flex items-center gap-1.5">
      {keys.map((key) => <kbd className="flex h-[18px] min-w-[18px] items-center justify-center rounded-sm border border-[var(--customize-border)] px-1 font-sans text-[11px] text-muted-foreground" key={key}>{key}</kbd>)}
      <span>{label}</span>
    </span>
  );
}

function SearchShortcuts() {
  const searchBinding = effectiveBinding("search", useShortcutOverrides());
  return (
    <div aria-label={t("Klavye kısayolları")} className="search-shortcuts flex h-9 shrink-0 items-center gap-4 border-t border-[var(--customize-border)] px-4 text-[12px] text-text-dim">
      <Shortcut keys={["↑", "↓"]} label={t("Gez")} />
      <Shortcut keys={["↵"]} label={t("Aç")} />
      <Shortcut keys={["esc"]} label={t("Kapat")} />
      {searchBinding && <span className="ml-auto"><Shortcut keys={formatBinding(searchBinding).split(" ")} label={t("Ara")} /></span>}
    </div>
  );
}

function SearchDialogHeader({ inputRef, query, onQueryChange, onClose }: {
  inputRef: RefObject<HTMLInputElement | null>;
  query: string;
  onQueryChange: (query: string) => void;
  onClose: () => void;
}) {
  return (
    <div className="search-dialog-header flex h-[52px] shrink-0 items-center gap-3 px-4">
      <CommandPrimitive.Input aria-label={t("Sohbetlerde ara")} className="h-full min-w-0 flex-1 bg-transparent text-[15px] text-foreground outline-none placeholder:text-muted-foreground" onValueChange={onQueryChange} placeholder={t("Sohbetlerde ara…")} ref={inputRef} value={query} />
      <button aria-label={t("Kapat")} className="search-close flex size-7 shrink-0 items-center justify-center rounded-md text-text-dim hover:bg-white/5 hover:text-foreground" onClick={onClose} type="button"><X aria-hidden="true" size={17} strokeWidth={1.6} /></button>
    </div>
  );
}

function SearchResults({ query, state, sessions, dictationSupported, claudeImport, onOpenChange, onSelectAction, onSelectSession }: {
  query: string;
  state: SearchState & { retry: () => void };
  sessions: ChatSession[];
  dictationSupported: boolean | null;
  claudeImport: boolean;
  onOpenChange: (open: boolean) => void;
  onSelectAction: (target: SearchActionTarget) => boolean;
  onSelectSession: (sessionId: number) => boolean;
}) {
  const notes = notesAvailable(useGatewayMeta());
  const normalizedQuery = query.trim();
  const results = state.query === normalizedQuery ? state.results : [];
  const status = state.query === normalizedQuery ? state.status : (normalizedQuery ? "loading" : "idle");
  const actions = searchActions(dictationSupported, claudeImport, notes);
  const overrides = useShortcutOverrides();
  const visibleActions = (normalizedQuery
    ? matchingActions(actions, normalizedQuery).slice(0, MAX_ACTIONS)
    : actions.filter((action) => EMPTY_QUERY_ACTION_IDS.has(action.id)));
  const recent = [...sessions].sort(newestActivityFirst).slice(0, MAX_RECENT_SESSIONS);

  return (
    <CommandList className="max-h-[min(440px,calc(80vh-96px))] px-1.5 py-1.5">
      {visibleActions.length > 0 && <div className="px-2.5 pb-1 pt-1.5 text-[12px] leading-[14px] font-medium text-text-dim">{t("Eylemler")}</div>}
      {visibleActions.map((action) => <SearchActionItem key={action.id} action={action} overrides={overrides} onSelect={() => selectAndClose(() => onSelectAction(action.target), onOpenChange)} query={normalizedQuery} />)}
      {!normalizedQuery && <div className="px-2.5 pb-1 pt-2 text-[12px] leading-[14px] font-medium text-text-dim">{t("Son sohbetler")}</div>}
      {!normalizedQuery && recent.length === 0 && <p className="px-2.5 py-2 text-[13px] leading-5 text-muted-foreground">{t("Henüz sohbet yok. Yukarıdan yeni bir sohbet başlatabilirsin.")}</p>}
      {!normalizedQuery && recent.map((session) => <RecentSessionItem key={session.id} onSelect={() => selectAndClose(() => onSelectSession(session.id), onOpenChange)} session={session} />)}
      {normalizedQuery && <div className="px-2.5 pb-1 pt-2 text-[12px] leading-[14px] font-medium text-text-dim">{t("Sohbetler")}</div>}
      {normalizedQuery && status === "loading" && <div className="px-3 py-8 text-center text-[13px] text-text-dim" role="status">{t("Aranıyor…")}</div>}
      {normalizedQuery && status === "error" && <div className="px-3 py-8 text-center text-[13px] text-text-dim" role="alert">{t("Arama yapılamadı.")}{" "}<button className="ml-1 text-foreground underline underline-offset-2" onClick={state.retry} type="button">{t("Yeniden dene")}</button></div>}
      {normalizedQuery && status === "success" && results.map((result) => <SearchResultItem key={result.id} query={normalizedQuery} onSelect={() => selectAndClose(() => onSelectSession(result.id), onOpenChange)} result={result} />)}
      {normalizedQuery && status === "success" && results.length === 0 && <div className="px-3 py-8 text-center text-[13px] text-text-dim">{t("Sonuç bulunamadı")}</div>}
    </CommandList>
  );
}

export function SearchDialog({ open, onOpenChange, onSelectAction, onSelectSession, sessions, claudeImport = false }: SearchDialogProps) {
  const [query, setQuery] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);
  const state = useSessionSearch(open, query);
  const dictationSupported = useVoiceDictationSupported();

  useEffect(() => { if (!open) setQuery(""); }, [open]);
  // A pasted amadeus:// link is not a search; it opens the chat it points at. Typing never navigates.
  const pasteLink = (event: ClipboardEvent<HTMLElement>) => {
    const text = event.clipboardData.getData("text");
    if (!isChatDeepLink(text)) return;
    event.preventDefault();
    dispatchDeepLink(text.trim());
    onOpenChange(false);
  };

  return (
    <Dialog onOpenChange={onOpenChange} open={open}>
      <DialogContent aria-describedby="search-dialog-description" className="glass-surface search-dialog top-[10vh] flex max-h-[80vh] max-w-[640px] translate-y-0 flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] p-0 text-foreground shadow-[shadow:var(--shadow-dialog-lg)] sm:max-w-[640px]" onOpenAutoFocus={(event) => { event.preventDefault(); inputRef.current?.focus(); }} overlayClassName="bg-[var(--tone-050506)]/[0.62]" showCloseButton={false}>
        <DialogHeader className="sr-only"><DialogTitle>{t("Sohbetlerde ara")}</DialogTitle><DialogDescription id="search-dialog-description">{t("Sohbet başlıklarında ve mesajlarında arama yap.")}</DialogDescription></DialogHeader>
        <Command className="min-h-0 flex-1 rounded-none bg-transparent p-0" onPaste={pasteLink} shouldFilter={false}>
          <SearchDialogHeader inputRef={inputRef} onClose={() => onOpenChange(false)} onQueryChange={setQuery} query={query} />
          <div aria-hidden="true" className="h-px shrink-0 bg-[var(--customize-selected)]" />
          <SearchResults claudeImport={claudeImport} dictationSupported={dictationSupported} onOpenChange={onOpenChange} onSelectAction={onSelectAction} onSelectSession={onSelectSession} query={query} sessions={sessions} state={state} />
          <SearchShortcuts />
        </Command>
      </DialogContent>
    </Dialog>
  );
}
