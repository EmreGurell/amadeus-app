import { formatElapsed } from "@/lib/elapsed";
import { GroupMessageText, MENTION_RE } from "@/components/app/group-message-text";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ChevronDown, Ellipsis, FileText, Folder, PanelRight, Plus, Search } from "@/components/icons";
import { ArrowUpIcon } from "@/components/app/icons";
import { COMPOSER_CLASSES, ComposerEffects, ContextBar } from "@/components/app/chat-screen";
import { ChatBackground, useChatBackground } from "@/components/app/chat-background";
import { DictationFooter } from "@/components/app/dictation-footer";
import { ROOM_BRANDS, RoomParticipantAvatar, roomParticipantMention, roomParticipantName } from "@/components/app/group-brand";
import { groupSystemMessagePresentation } from "@/components/app/group-chat-display";
import { groupDelivery } from "@/components/app/group-delivery";
import { newestArtifacts } from "@/components/app/user-artifact-line";
import { UserDeliveryLines } from "@/components/app/user-delivery-lines";
import { alertSubagentNotice } from "@/lib/agent-notice-alerts";
import { useConfirm } from "@/components/app/confirm-dialog";
import { groupMessagesAfterSeq, groupMessagesToRecheck, groupSidebarChangedSincePoll, mergeGroupMessages } from "@/components/app/group-chat-poll";
import { groupPostWarning } from "@/components/app/group-notice";
import { groupMessagePayload, groupSendAttempt, postGroupMessageAndRefresh, type GroupSendAttempt } from "@/components/app/group-message-send";
import { PromptInput, PromptInputBody, PromptInputTextarea, PromptInputTools } from "@/components/ai-elements/prompt-input";
import LoadingState from "@/components/beautiful-ui/loading-state";
import { BeautifulUI } from "@/components/beautiful-ui/scope";
import { useGitStatus } from "@/hooks/use-git-status";
import { useDictationComposerGuard } from "@/hooks/use-dictation-composer-guard";
import { useGatewayAgents } from "@/hooks/use-gateway-agents";
import { hasActiveRoomBrandAccount, useGroupBrandAccounts } from "@/hooks/use-group-brand-accounts";
import { apiJson, apiJsonWithTimeout, type Agent, type GroupMessage, type GroupPostResult, type GroupRoom, type Project, type RoomParticipant } from "@/lib/api";
import { canDispatchDictation } from "@/lib/dictation-state.mjs";
import { abbreviateHomePath, normalizeProjectPath } from "@/lib/project-path";
import { locale, t } from "@amadeus/chat-core/i18n";

interface Props {
  groupId: string;
  initialNotice?: string | null;
  initialDraft?: string | null;
  initialDraftDispatchTo?: string[] | null;
  initialDraftError?: string | null;
  onDraftSent: (groupId: string) => void;
  onDeleteGroup: (groupId: string, isOpen: boolean) => Promise<void>;
  onRoomsChanged: () => void;
  projects: Project[];
  homeDir: string;
  userName: string;
}

interface MessagesResponse { messages: GroupMessage[] }

const MESSAGE_PAGE = 500;

function shortAgentName(agentID: string, agents: Agent[]): string {
  return roomParticipantName(agentID, agents);
}

function formatClock(value: string): string {
  const date = new Date(value);
  return Number.isFinite(date.getTime()) ? date.toLocaleTimeString(locale(), { hour: "2-digit", minute: "2-digit" }) : "";
}

const dollars = (value: number) => `$${value.toLocaleString(locale(), { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;

function formatDuration(start: string | null | undefined, now: number): string {
  if (!start) return "";
  return formatElapsed(start, now);
}

function AvatarStack({ participants, agents, size = 28, overlap = "-ml-2" }: { participants: RoomParticipant[]; agents: Agent[]; size?: number; overlap?: string }) {
  const active = participants.filter((participant) => !participant.left_at).slice(0, 4);
  return <div className="flex items-center pl-1" aria-label={t("{length} katılımcı", { length: participants.filter((participant) => !participant.left_at).length })}>
    {active.map((participant, index) => <span className={index > 0 ? overlap : ""} key={participant.agent_id}>
      <RoomParticipantAvatar agent={agents.find((agent) => agent.id === participant.agent_id)} participantID={participant.agent_id} size={size} />
    </span>)}
  </div>;
}

function InvitePicker({ agents, agentError, agentsLoading, retryAgents, participants, brandAccounts, brandAccountsLoading, brandAccountsError, retryBrandAccounts, disabled, compact = false, centered = false, onInvite }: {
  agents: Agent[];
  agentError: string | null;
  agentsLoading: boolean;
  retryAgents: () => void;
  participants: RoomParticipant[];
  brandAccounts: ReturnType<typeof useGroupBrandAccounts>["accounts"];
  brandAccountsLoading: boolean;
  brandAccountsError: string | null;
  retryBrandAccounts: () => void;
  disabled: boolean;
  compact?: boolean;
  centered?: boolean;
  onInvite: (agentID: string) => Promise<void>;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [inviting, setInviting] = useState<string | null>(null);
  const memberIDs = new Set(participants.map((participant) => participant.agent_id));
  const brandCandidates = ROOM_BRANDS.filter((brand) => !memberIDs.has(brand.id)
    && `${brand.name} ${brand.brand} brand:${brand.brand}`.toLocaleLowerCase("tr-TR").includes(query.toLocaleLowerCase("tr-TR")));
  const candidates = agents.filter((agent) => !agent.disabled && !memberIDs.has(agent.id)
    && `${agent.name} ${agent.id}`.toLocaleLowerCase("tr-TR").includes(query.toLocaleLowerCase("tr-TR")));
  const invite = async (agentID: string) => {
    setInviting(agentID);
    try {
      await onInvite(agentID);
      setQuery("");
      setOpen(false);
    } catch {
      // The parent displays the request failure in the group's notice area.
    } finally {
      setInviting(null);
    }
  };
  return <div className="relative">
    <button aria-label={compact ? t("Katılımcı davet et") : undefined} aria-expanded={open} className={"inline-flex items-center gap-1.5 transition-colors disabled:opacity-40 " + (compact ? "size-5 justify-center rounded-sm text-muted-foreground hover:bg-white/5 hover:text-foreground" : "h-7 rounded-lg border border-[var(--tone-303238)] px-2.5 text-[12px] text-muted-foreground hover:bg-[var(--tone-202226)] hover:text-foreground")} disabled={disabled} onClick={() => setOpen((value) => !value)} title={compact ? t("Katılımcı davet et") : undefined} type="button">
      <Plus size={compact ? 13 : 14} />{!compact && t("Katılımcı davet et")}
    </button>
    {open && <div className={"absolute z-30 mt-2 w-[286px] rounded-xl border border-[var(--tone-303238)] bg-[var(--surface-raised)] p-2 shadow-[shadow:var(--shadow-popover-md)] " + (centered ? "left-1/2 -translate-x-1/2" : "right-0")}>
      <label className="flex h-9 items-center gap-2 rounded-lg border border-[var(--tone-303238)] bg-[var(--tone-151618)] px-2.5 text-muted-foreground">
        <Search size={14} /><input autoFocus className="min-w-0 flex-1 bg-transparent text-[12px] text-foreground outline-none placeholder:text-text-dim" onChange={(event) => setQuery(event.target.value)} placeholder={t("Bot ya da marka ara…")} value={query} />
      </label>
      <div className="mt-2 max-h-56 space-y-1 overflow-auto">
        <p className="px-2 pb-1 pt-1 text-[11px] font-medium uppercase tracking-wide text-text-dim">{t("Markalar")}</p>
        {brandCandidates.map((brand) => {
          const active = hasActiveRoomBrandAccount(brand.brand, brandAccounts);
          const unavailable = brandAccountsLoading || Boolean(brandAccountsError) || !active;
          return <button className="flex min-h-11 w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left hover:bg-[var(--tone-292b30)] disabled:cursor-not-allowed disabled:opacity-50" disabled={inviting !== null || unavailable} key={brand.id} onClick={() => void invite(brand.id)} type="button">
            <RoomParticipantAvatar participantID={brand.id} size={23} />
            <span className="min-w-0 flex-1">
              <span className="block truncate text-[12px] text-foreground">{brand.name}</span>
              <span className="block truncate text-[11px] text-text-dim">{brandAccountsLoading ? t("Hesap durumu yükleniyor…") : brandAccountsError ? t("Hesap durumu alınamadı") : active ? t("Etkin {brandName} hesabıyla çalışır", { brandName: brand.name }) : t("Bağlı hesap yok")}</span>
            </span>
            <span className="shrink-0 text-[11px] text-[color:var(--foreground)]">{inviting === brand.id ? t("Davet ediliyor…") : active ? t("Davet et") : ""}</span>
          </button>;
        })}
        <p className="px-2 pb-1 pt-2 text-[11px] font-medium uppercase tracking-wide text-text-dim">{t("Botlar")}</p>
        {agentError ? <div className="px-2 py-2 text-[12px] text-error" role="alert">
          <p>{t("Botlar yüklenemedi: {agentError}", { agentError })}</p>
          <button className="mt-1 text-left text-foreground underline" onClick={retryAgents} type="button">{t("Yeniden dene")}</button>
        </div> : agentsLoading ? <p className="px-2 py-3 text-center text-[12px] text-text-dim">{t("Botlar yükleniyor…")}</p>
          : candidates.length === 0 ? <p className="px-2 py-3 text-center text-[12px] text-text-dim">{t("Eşleşen bot yok")}</p> : candidates.map((agent) => <button className="flex h-10 w-full items-center gap-2 rounded-lg px-2 text-left hover:bg-[var(--tone-292b30)] disabled:opacity-50" disabled={inviting !== null} key={agent.id} onClick={() => void invite(agent.id)} type="button">
          <RoomParticipantAvatar agent={agent} participantID={agent.id} size={23} /><span className="min-w-0 flex-1 truncate text-[12px] text-foreground">{agent.name}</span>
          <span className="text-[11px] text-[color:var(--foreground)]">{inviting === agent.id ? t("Davet ediliyor…") : t("Davet et")}</span>
        </button>)}
      </div>
      {brandAccountsError && <div className="px-2 pt-1 text-[11px] text-error">{t("Hesaplar yüklenemedi: {brandAccountsError}", { brandAccountsError })}{" "}<button className="underline" onClick={retryBrandAccounts} type="button">{t("Yeniden dene")}</button></div>}
      <p className="mt-2 border-t border-[var(--tone-303238)] px-1 pt-2 text-[11px] leading-4 text-text-dim">{t("Botlar ortak geçmişi görür. Markalar gruba @claude / @codex olarak katılır.")}</p>
    </div>}
  </div>;
}

/** Every name a mention in this room can be written as. */
function mentionNames(participants: RoomParticipant[], agents: Agent[]): string[] {
  const members = participants.map((participant) => participant.agent_id);
  const brands = ROOM_BRANDS.map(({ brand }) => brand).filter((brand) => members.includes(`brand:${brand}`) && !agents.some((agent) => agent.id === brand));
  return [...members, ...brands];
}

function renderMentions(content: string, names: string[]) {
  return content.split(MENTION_RE).map((part, index) => part.startsWith("@") && names.includes(part.slice(1))
    ? <span className="font-medium text-[color:var(--foreground)]" key={index}>{part}</span>
    : <span key={index}>{part}</span>);
}

function formatEventDate(value: string): string {
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return "";
  const clock = formatClock(value);
  const today = new Date();
  if (date.toDateString() === today.toDateString()) return t("Bugün {clock}", { clock });
  return `${date.toLocaleDateString(locale(), { day: "numeric", month: "short" })} ${clock}`;
}

function SystemEventLine({ message, agents, userName }: { message: GroupMessage; agents: Agent[]; userName: string }) {
  const presentation = groupSystemMessagePresentation(message, agents, userName);
  return <div className="flex flex-col items-center text-center text-[12px] leading-[18px] text-[color:var(--tone-b8bbc2)]" key={message.seq}>
    <span>{presentation.actor ? <><strong className="font-semibold text-foreground">{presentation.actor}</strong>{presentation.detail}</> : presentation.text}</span>
    {presentation.task !== undefined && <p className="mt-1 max-w-[82%] whitespace-pre-wrap break-words text-[12px] leading-[18px] text-[color:var(--tone-9a9da4)]">{presentation.task}</p>}
  </div>;
}

function SystemEventBlock({ messages, agents, userName }: { messages: GroupMessage[]; agents: Agent[]; userName: string }) {
  const firstMessage = messages[0];
  if (!firstMessage) return null;
  return <div className="flex w-full flex-col items-center py-2">
    <time className="mb-1 text-[12px] leading-[18px] text-text-dim">{formatEventDate(firstMessage.created_at)}</time>
    <div className="flex flex-col items-center">
      {messages.map((message) => <SystemEventLine agents={agents} key={message.seq} message={message} userName={userName} />)}
    </div>
  </div>;
}

function FileChangeCard({ files }: { files: NonNullable<GroupMessage["files"]> }) {
  const insertions = files.reduce((sum, file) => sum + file.insertions, 0);
  const deletions = files.reduce((sum, file) => sum + file.deletions, 0);
  const names = files.slice(0, 3).map((file) => file.path.replace(/\\/g, "/").split("/").at(-1) ?? file.path);
  return <div className="mt-2 flex h-10 w-[380px] max-w-full items-center gap-2.5 rounded-lg border border-[var(--tone-303238)] bg-[var(--tone-202226)] px-3">
    <FileText aria-hidden="true" className="shrink-0 text-[color:var(--success)]" size={16} />
    <div className="min-w-0 flex-1 leading-none">
      <p className="truncate text-[13px] font-medium text-foreground">{t("{filesLength} dosya düzenlendi", { filesLength: files.length })}</p>
      <p className="mt-1 truncate text-[12px] text-text-dim">{names.join(" · ")}{files.length > names.length ? ` · +${files.length - names.length}` : ""}</p>
    </div>
    <span className="shrink-0 text-[12px]"><span className="text-[color:var(--added)]">+{insertions}</span><span className="ml-2 text-[color:var(--tone-e27d7d)]">−{deletions}</span></span>
  </div>;
}

function GroupComposer({ groupId, participants, agents, disabled, initialDraft, initialDraftDispatchTo, turnActive, onSend, onPostResult, onDraftSent }: {
  groupId: string;
  participants: RoomParticipant[];
  agents: Agent[];
  disabled: boolean;
  initialDraft: string;
  initialDraftDispatchTo?: string[] | null;
  turnActive: boolean;
  onSend: (message: string, dispatchTo?: string[], clientMessageId?: string) => Promise<GroupPostResult>;
  onPostResult: (result: GroupPostResult) => void;
  onDraftSent: () => void;
}) {
  const [text, setText] = useState(initialDraft);
  const [recoveryDispatchTo, setRecoveryDispatchTo] = useState<string[] | null>(initialDraftDispatchTo ?? null);
  const [sending, setSending] = useState(false);
  const sendAttemptRef = useRef<GroupSendAttempt | null>(null);
  const dictationGuard = useDictationComposerGuard();
  const memberIDs = new Set(participants.filter((participant) => !participant.left_at).map((participant) => participant.agent_id));
  const match = text.match(/(^|\s)@((?:brand:)?[A-Za-z0-9._-]*)$/);
  const query = match?.[2] ?? null;
  const suggestions = query === null ? [] : [
    ...agents.filter((agent) => !agent.disabled && memberIDs.has(agent.id)
      && `${agent.id} ${agent.name}`.toLocaleLowerCase("tr-TR").includes(query.toLocaleLowerCase("tr-TR")))
      .map((agent) => ({ id: agent.id, name: agent.name, mention: `@${agent.id}` })),
    ...ROOM_BRANDS.filter((brand) => memberIDs.has(brand.id)
      && `${brand.brand} brand:${brand.brand} ${brand.name}`.toLocaleLowerCase("tr-TR").includes(query.toLocaleLowerCase("tr-TR")))
      .map((brand) => ({ id: brand.id, name: brand.name, mention: roomParticipantMention(brand.id, agents.some((agent) => agent.id === brand.brand)) })),
  ].slice(0, 6);
  const completeMention = (mention: string) => {
    if (!match) return;
    const start = text.length - match[0].length + match[1].length;
    setText(`${text.slice(0, start)}${mention} `);
  };
  const submit = async (message: string) => {
    if (!message.trim() || disabled || sending) return;
    setSending(true);
    try {
      const payload = groupMessagePayload(message, recoveryDispatchTo);
      sendAttemptRef.current = groupSendAttempt(sendAttemptRef.current, payload.message, payload.dispatch_to);
      const result = await onSend(payload.message, payload.dispatch_to, sendAttemptRef.current.id);
      sendAttemptRef.current = null;
      setText("");
      setRecoveryDispatchTo(null);
      onDraftSent();
      onPostResult(result);
    } catch (error) {
      onPostResult({ seq: 0, dispatch_failed: [error instanceof Error ? error.message : t("Mesaj gönderilemedi")] });
    } finally {
      setSending(false);
    }
  };
  const sendReadyRef = useRef(!disabled && !sending);
  sendReadyRef.current = !disabled && !sending;
  const submitRef = useRef(submit);
  submitRef.current = submit;
  return <div className="relative">
    {suggestions.length > 0 && <div className="absolute bottom-full left-0 z-20 mb-2 w-64 rounded-xl border border-[var(--tone-303238)] bg-[var(--surface-raised)] p-1.5 shadow-xl">
      {suggestions.map((suggestion) => <button className="flex h-9 w-full items-center gap-2 rounded-lg px-2 text-left text-[12px] hover:bg-[var(--tone-292b30)]" key={suggestion.id} onMouseDown={(event) => event.preventDefault()} onClick={() => completeMention(suggestion.mention)} type="button">
        <RoomParticipantAvatar agent={agents.find((agent) => agent.id === suggestion.id)} participantID={suggestion.id} size={21} /><span className="text-foreground">{suggestion.name}</span><span className="ml-auto font-mono text-[11px] text-text-dim">{suggestion.mention}</span>
      </button>)}
    </div>}
    <ComposerEffects turnActive={turnActive}>
    <PromptInput onSubmit={({ text: submitted }) => { if (dictationGuard.canSubmit()) void submit(submitted); }} className={COMPOSER_CLASSES.promptInput}>
      <PromptInputBody><PromptInputTextarea disabled={disabled || sending} readOnly={dictationGuard.blocked} value={text} onChange={(event) => setText(event.target.value)} onKeyDown={(event) => {
        if (dictationGuard.preventEnter(event)) return;
        if (event.key === "Enter" && !event.shiftKey && suggestions.length > 0) { event.preventDefault(); completeMention(suggestions[0].mention); }
      }} placeholder={disabled ? t("Bu grup sohbeti kapatıldı") : t("İstediğini yaptır")} className={COMPOSER_CLASSES.textarea} /></PromptInputBody>
      <DictationFooter text={text} onTextChange={setText} disabled={disabled || sending}
        sendDisabled={disabled || sending} scopeKey={`group:${groupId}`} footerClassName={COMPOSER_CLASSES.footer}
        onDictationStateChange={dictationGuard.update}
        onSend={(dictated) => { if (canDispatchDictation(dictated, sendReadyRef.current)) void submitRef.current(dictated); }}>{(microphone) => <>
        <PromptInputTools />
        <PromptInputTools>{microphone}<button aria-label={t("Gönder")} className={COMPOSER_CLASSES.button} disabled={disabled || sending || !text.trim()} type="submit">
          {sending ? <span className="size-3 animate-spin rounded-full border-2 border-composer-ink/30 border-t-composer-ink" /> : <ArrowUpIcon />}
        </button></PromptInputTools>
      </>}</DictationFooter>
    </PromptInput>
    </ComposerEffects>
  </div>;
}

export function GroupChatScreen({ groupId, initialNotice, initialDraft, initialDraftDispatchTo, initialDraftError, onDraftSent, onDeleteGroup, onRoomsChanged, projects, homeDir, userName }: Props) {
  const confirm = useConfirm();
  const showBackground = useChatBackground().scene !== "none";
  const [group, setGroup] = useState<GroupRoom | null>(null);
  const [messages, setMessages] = useState<GroupMessage[]>([]);
  const messagesRef = useRef<GroupMessage[]>([]);
  const { agents, error: agentError, loading: agentsLoading, retry: retryAgents } = useGatewayAgents(groupId);
  const agentsRef = useRef(agents);
  agentsRef.current = agents;
  // True once a read reached the end of the room: what comes after that is news, what came before is history.
  const caughtUpRef = useRef(false);
  const { accounts: brandAccounts, loading: brandAccountsLoading, error: brandAccountsError, retry: retryBrandAccounts } = useGroupBrandAccounts();
  const [notice, setNotice] = useState<string | null>(initialNotice ?? null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [now, setNow] = useState(Date.now());
  const [detailsOpen, setDetailsOpen] = useState(false);
  const [postingWarning, setPostingWarning] = useState<string | null>(initialDraftError ?? null);
  const [loadingError, setLoadingError] = useState<string | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const groupRef = useRef<GroupRoom | null>(null);
  const onRoomsChangedRef = useRef(onRoomsChanged);
  onRoomsChangedRef.current = onRoomsChanged;
  const activeParticipants = useMemo(() => group?.participants.filter((participant) => !participant.left_at) ?? [], [group]);
  const isOpen = group?.status === "open";
  const git = useGitStatus(group?.work_dir ?? null, false);
  const normalizedWorkDir = group?.work_dir ? normalizeProjectPath(group.work_dir, homeDir) : null;
  const project = normalizedWorkDir === null ? null : projects.find((candidate) =>
    normalizeProjectPath(candidate.repo_path, homeDir) === normalizedWorkDir) ?? null;

  const acceptMessages = useCallback((incoming: GroupMessage[]) => {
    const merged = mergeGroupMessages(messagesRef.current, incoming);
    messagesRef.current = merged;
    setMessages(merged);
  }, []);

  const refresh = useCallback(async (live: () => boolean, signal?: AbortSignal, notifyRooms = false) => {
    const current = messagesRef.current;
    const freshGroup = await apiJsonWithTimeout<GroupRoom>("gateway", "GET", `/v1/rooms/${encodeURIComponent(groupId)}`, undefined, 10_000, signal);
    if (!live()) return;
    const messagePath = `/v1/rooms/${encodeURIComponent(groupId)}/messages`;
    const afterSeq = groupMessagesAfterSeq(current);
    const messagesToRecheck = groupMessagesToRecheck(current);
    const [response, recheckedPages] = await Promise.all([
      apiJsonWithTimeout<MessagesResponse>("gateway", "GET", `${messagePath}?after_seq=${afterSeq}&limit=${MESSAGE_PAGE}`, undefined, 10_000, signal),
      Promise.all(messagesToRecheck.map((message) => apiJsonWithTimeout<MessagesResponse>(
        "gateway", "GET", `${messagePath}?after_seq=${message.seq - 1}&limit=1`, undefined, 10_000, signal,
      ))),
    ]);
    if (!live()) return;
    const recheckedMessages = recheckedPages.flatMap((page, index) =>
      (page.messages ?? []).filter((message) => message.seq === messagesToRecheck[index].seq));
    const incomingMessages = [...(response.messages ?? []), ...recheckedMessages];
    if (notifyRooms && groupSidebarChangedSincePoll(groupRef.current, freshGroup, messagesRef.current, response.messages ?? [])) {
      onRoomsChangedRef.current();
    }
    if (caughtUpRef.current) {
      const known = new Set(messagesRef.current.map((message) => message.seq));
      for (const message of response.messages ?? []) {
        const delivered = known.has(message.seq) ? null : groupDelivery(message, agentsRef.current);
        if (delivered?.notice) alertSubagentNotice(delivered.notice, delivered.name, freshGroup.title);
      }
    }
    if ((response.messages ?? []).length < MESSAGE_PAGE) caughtUpRef.current = true;
    groupRef.current = freshGroup;
    setGroup(freshGroup);
    acceptMessages(incomingMessages);
    setLoadingError(null);
  }, [acceptMessages, groupId]);

  useEffect(() => {
    messagesRef.current = [];
    groupRef.current = null;
    caughtUpRef.current = false;
    setMessages([]);
    setGroup(null);
    setLoadingError(null);
    setNotice(initialNotice ?? null);
    setPostingWarning(initialDraftError ?? null);
    let live = true;
    void refresh(() => live).catch((error: unknown) => { if (live) setLoadingError(error instanceof Error ? error.message : t("Grup sohbeti yüklenemedi")); });
    return () => { live = false; };
  }, [groupId, initialDraftError, initialNotice, refresh]);

  useEffect(() => {
    if (initialNotice) setNotice(initialNotice);
  }, [initialNotice]);

  useEffect(() => {
    let live = true;
    let interval: number | undefined;
    let controller: AbortController | undefined;
    let busy = false;
    const poll = () => {
      if (!live || busy || document.visibilityState !== "visible") return;
      busy = true;
      const request = new AbortController();
      controller = request;
      void refresh(() => live, request.signal, true).catch((error: unknown) => {
        if (live && !request.signal.aborted) setLoadingError(error instanceof Error ? error.message : t("Grup sohbeti güncellenemedi"));
      }).finally(() => { busy = false; if (controller === request) controller = undefined; });
    };
    const start = () => {
      if (document.visibilityState !== "visible" || interval !== undefined) return;
      interval = window.setInterval(poll, 3_000);
    };
    const stop = () => {
      if (interval !== undefined) window.clearInterval(interval);
      interval = undefined;
      controller?.abort();
      controller = undefined;
    };
    const onVisibility = () => {
      if (document.visibilityState === "visible") { poll(); start(); }
      else stop();
    };
    start();
    const clock = window.setInterval(() => setNow(Date.now()), 1_000);
    document.addEventListener("visibilitychange", onVisibility);
    return () => { live = false; stop(); window.clearInterval(clock); document.removeEventListener("visibilitychange", onVisibility); };
  }, [refresh]);

  useEffect(() => {
    if (scrollRef.current) scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
  }, [messages.length, activeParticipants.length]);

  const postMessage = async (message: string, dispatchTo?: string[], clientMessageId?: string) => {
    const result = await postGroupMessageAndRefresh(
      () => apiJson<GroupPostResult>("gateway", "POST", `/v1/rooms/${encodeURIComponent(groupId)}/messages`, {
        message,
        ...(dispatchTo ? { dispatch_to: dispatchTo } : {}),
        ...(clientMessageId ? { client_message_id: clientMessageId } : {}),
      }),
      () => refresh(() => true),
      (error) => setLoadingError(error instanceof Error ? error.message : t("Grup sohbeti güncellenemedi")),
    );
    onRoomsChanged();
    return result;
  };

  const inviteAgent = async (agentID: string) => {
    try {
      const updated = await apiJson<GroupRoom>("gateway", "POST", `/v1/rooms/${encodeURIComponent(groupId)}/participants`, { agent_id: agentID });
      setGroup(updated);
      await refresh(() => true);
      onRoomsChanged();
      setNotice(t("{shortAgentName} grup sohbetine davet edildi", { shortAgentName: shortAgentName(agentID, agents) }));
    } catch (error) {
      setNotice(error instanceof Error ? error.message : t("Bot davet edilemedi"));
      onRoomsChanged();
      throw error;
    }
  };

  const closeGroup = async () => {
    if (!isOpen) return;
    const confirmed = await confirm({
      title: t("Grubu kapat"),
      description: t("Bu grup sohbetini kapatmak istiyor musun? Açık konuşma devam edemez."),
      confirmLabel: t("Kapat"),
    });
    if (!confirmed) return;
    try {
      const closed = await apiJson<GroupRoom>("gateway", "POST", `/v1/rooms/${encodeURIComponent(groupId)}/close`);
      setGroup(closed);
      setNotice(t("Grup sohbeti kapatıldı"));
      onRoomsChanged();
    } catch (error) {
      setNotice(error instanceof Error ? error.message : t("Grup sohbeti kapatılamadı"));
    }
  };

  const deleteGroup = async () => {
    const confirmation = isOpen
      ? t("Grup kapatılıp kalıcı olarak silinecek. Bu işlem geri alınamaz.")
      : t("Bu kapalı grup sohbetini ve tüm mesajlarını silmek istiyor musun?");
    const confirmed = await confirm({
      title: t("Grup sohbetini sil"),
      description: confirmation,
      confirmLabel: t("Sil"),
    });
    if (!confirmed) return;
    setDeleteError(null);
    try {
      await onDeleteGroup(groupId, isOpen);
    } catch (error) {
      setDeleteError(error instanceof Error ? error.message : t("Grup sohbeti silinemedi"));
      if (isOpen) {
        try {
          await refresh(() => true);
        } catch (refreshError) {
          setLoadingError(refreshError instanceof Error ? refreshError.message : t("Grup sohbeti güncellenemedi"));
        }
      }
    }
  };

  const changeNotice = (result: GroupPostResult) => {
    setPostingWarning(groupPostWarning(result));
  };

  const deliveries = useMemo(() => new Map(messages.flatMap((message) => {
    const delivered = groupDelivery(message, agents);
    return delivered ? [[message.seq, delivered.item] as const] : [];
  })), [messages, agents]);
  const artifacts = newestArtifacts([...deliveries.values()]);
  // A message or a delivery is a row of its own; the rest are system lines.
  const ownRow = (message: GroupMessage) => message.type === "message" || deliveries.has(message.seq);

  if (!group && loadingError) return <main className="flex min-h-0 flex-1 items-center justify-center text-[13px] text-error" role="alert">{loadingError}</main>;
  const title = group?.title?.trim() || t("Yeni grup sohbeti");
  const running = activeParticipants.filter((participant) => participant.running);
  const firstMessageIndex = messages.findIndex(ownRow);
  const initialEventsEnd = firstMessageIndex < 0 ? messages.length : firstMessageIndex;
  const names = mentionNames(group?.participants ?? [], agents);
  const renderMessage = (message: GroupMessage) => {
    const delivery = deliveries.get(message.seq);
    if (delivery) return <div className="py-2" key={message.seq}><UserDeliveryLines artifacts={artifacts} notices={[delivery]} /></div>;
    if (message.type !== "message") return null;
    if (message.agent_id === "user") return <div className="flex justify-end py-2" key={message.seq}>
      <div className="max-w-[78%] rounded-2xl rounded-br-md border border-[var(--tone-34363b)] bg-[var(--tone-292b30)] px-4 py-3 text-[13px] leading-[1.55] whitespace-pre-wrap break-words text-foreground">
        {renderMentions(message.content, names)}
      </div>
    </div>;
    const handoffTo = (message.mentions ?? []).filter((agentID) => agentID !== message.agent_id);
    return <article className="flex gap-3 py-2" key={message.seq}>
      <RoomParticipantAvatar agent={agents.find((agent) => agent.id === message.agent_id)} participantID={message.agent_id} size={20} />
      <div className="min-w-0 max-w-[82%]">
        <div className="mb-1 flex items-baseline gap-2"><span className="text-[12px] font-semibold text-foreground">{shortAgentName(message.agent_id, agents)}</span><span className="text-[12px] text-text-dim">{formatClock(message.created_at)}</span></div>
        <div className="break-words text-[13px] leading-[1.6] text-foreground"><GroupMessageText members={names} text={message.content} /></div>
        {handoffTo.length > 0 && <p className="mt-2 text-[12px] text-[color:var(--tone-a0a4ad)]">{t("{shortAgentName} → {handoffTo}’ye devretti", { shortAgentName: shortAgentName(message.agent_id, agents), handoffTo: handoffTo.map((agentID) => shortAgentName(agentID, agents)).join(", ") })}</p>}
        {(message.files?.length ?? 0) > 0 && <FileChangeCard files={message.files ?? []} />}
      </div>
    </article>;
  };

  const renderMessageSequence = (items: GroupMessage[]) => {
    const rendered: ReactNode[] = [];
    for (let index = 0; index < items.length;) {
      if (ownRow(items[index])) {
        rendered.push(renderMessage(items[index]));
        index += 1;
        continue;
      }
      const start = index;
      while (index < items.length && !ownRow(items[index])) index += 1;
      rendered.push(<SystemEventBlock agents={agents} key={items[start].seq} messages={items.slice(start, index)} userName={userName} />);
    }
    return rendered;
  };

  return <main className="relative flex min-h-0 flex-1 overflow-hidden">
    <section className={`flex min-h-0 w-full min-w-0 flex-col min-[1200px]:w-[calc(100%-286px)] ${showBackground ? "relative isolate" : ""}`}>
      <ChatBackground working={running.length > 0} conversation textWidth={820} />
      <header className="flex h-[58px] shrink-0 items-center justify-between pl-10 pr-16">
        <div className="flex min-w-0 items-center gap-2"><h1 className="truncate text-[15px] font-semibold text-foreground">{title}</h1><ChevronDown aria-hidden="true" className="shrink-0 text-muted-foreground" size={14} /></div>
        <div className="flex items-center gap-5">
          {group && <AvatarStack agents={agents} participants={activeParticipants} size={18} overlap="-ml-1.5" />}
          {/* Beside the messages there is room for the details only in a wide window; here they open over them. */}
          <button aria-expanded={detailsOpen} aria-label={t("Grup bilgileri")} className="flex size-7 items-center justify-center rounded-md text-muted-foreground hover:bg-[var(--tone-202226)] hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring min-[1200px]:hidden" onClick={() => setDetailsOpen((open) => !open)} title={t("Grup bilgileri")} type="button"><PanelRight size={16} /></button>
          <details className="relative">
            <summary aria-label={t("Grup sohbeti seçenekleri")} className="flex size-7 cursor-pointer list-none items-center justify-center rounded-md text-muted-foreground hover:bg-[var(--tone-202226)] hover:text-foreground"><Ellipsis size={16} /></summary>
            <div className="absolute top-9 right-0 z-20 w-44 rounded-lg border border-[var(--tone-303238)] bg-[var(--surface-raised)] p-1 shadow-xl">
              {isOpen && <button className="w-full rounded-md px-2.5 py-2 text-left text-[12px] text-foreground hover:bg-[var(--tone-292b30)]" onClick={() => void closeGroup()} type="button">{t("Odayı kapat")}</button>}
              <button className="w-full rounded-md px-2.5 py-2 text-left text-[12px] text-[color:var(--tone-e08a8a)] hover:bg-[var(--tone-2b2021)]" onClick={() => void deleteGroup()} type="button">{t("Grubu sil")}</button>
            </div>
          </details>
        </div>
      </header>
      {notice && <div className="mx-6 mt-3 flex items-center justify-between rounded-lg border border-panel-border bg-surface-raised px-3 py-2 text-[12px] text-foreground" role="status">{notice}<button aria-label={t("Bildirimi kapat")} className="ml-3 text-text-dim hover:text-foreground" onClick={() => setNotice(null)} type="button">×</button></div>}
      {deleteError && <div className="mx-6 mt-3 rounded-md border border-error/30 bg-error/10 px-3 py-2 text-[12px] text-error" role="alert">{deleteError}</div>}
      {loadingError && <p className="mx-6 mt-2 text-[12px] text-warning" role="status">{t("Güncelleme alınamadı; tekrar denenecek.")}</p>}
      <div className="min-h-0 flex-1 overflow-y-auto px-6" ref={scrollRef}>
        <div className="mx-auto flex min-h-full w-full max-w-[820px] flex-col py-3 pl-2 pr-2">
          <div className="mb-4 flex flex-col items-center text-center">
            <AvatarStack agents={agents} participants={activeParticipants} size={44} overlap="-ml-3" />
            <h2 className="mt-2 max-w-full truncate text-[15px] font-semibold leading-5 text-foreground">{title}</h2>
          <p className="max-w-full truncate text-[12px] leading-4 text-text-dim">{t("{activeParticipantsLength} katılımcı · {abbreviateHomePath}", { activeParticipantsLength: activeParticipants.length, abbreviateHomePath: abbreviateHomePath(group?.work_dir ?? "", homeDir) })}</p>
          </div>
          {renderMessageSequence(messages.slice(0, initialEventsEnd))}
          {group && <div className="flex justify-center py-1"><InvitePicker agents={agents} agentError={agentError} agentsLoading={agentsLoading} retryAgents={retryAgents} brandAccounts={brandAccounts} brandAccountsLoading={brandAccountsLoading} brandAccountsError={brandAccountsError} retryBrandAccounts={retryBrandAccounts} centered disabled={!isOpen} onInvite={inviteAgent} participants={group.participants} /></div>}
          {renderMessageSequence(messages.slice(initialEventsEnd))}
          {running.map((participant) => {
            const since = participant.running_since ? Date.parse(participant.running_since) : Number.NaN;
            return <div className="flex items-center gap-2 py-2 pl-1" key={participant.agent_id}>
              <RoomParticipantAvatar agent={agents.find((agent) => agent.id === participant.agent_id)} participantID={participant.agent_id} size={20} />
              <BeautifulUI className="min-w-0">
                <LoadingState label={t("{shortAgentName} çalışıyor", { shortAgentName: shortAgentName(participant.agent_id, agents) })} startedAt={Number.isFinite(since) ? since : undefined} />
              </BeautifulUI>
            </div>;
          })}
          {group && messages.length === 0 && <p className="mx-auto mt-4 text-[12px] text-text-dim">{t("Bu grup sohbetinde henüz mesaj yok.")}</p>}
        </div>
      </div>
      <div className="mx-auto w-full max-w-[820px] shrink-0 px-6 pb-5 pt-3">
        {!isOpen && <p className="mb-2 text-center text-[12px] text-text-dim">{t("Bu grup kapatıldı")}</p>}
        {postingWarning && <p className="mb-2 text-[12px] text-warning" role="alert">{postingWarning}</p>}
        <ContextBar project={project} projects={projects} adhocWorkdir={project ? null : group?.work_dir ?? null}
          branch={git.status?.branch ?? null} locked missingProject={false} onProject={() => {}} />
        <GroupComposer key={groupId} groupId={groupId} agents={agents} disabled={!isOpen} initialDraft={initialDraft ?? ""} initialDraftDispatchTo={initialDraftDispatchTo}
          turnActive={isOpen === true && running.length > 0}
          onDraftSent={() => onDraftSent(groupId)} onPostResult={changeNotice} onSend={postMessage} participants={group?.participants ?? []} />
      </div>
    </section>
    <aside aria-label={t("Grup bilgileri")} className={`${detailsOpen ? "" : "max-[1199px]:hidden"} absolute right-5 top-[58px] z-10 max-h-[calc(100%-84px)] shadow-xl min-[1200px]:top-[26px] min-[1200px]:max-h-[calc(100%-52px)] min-[1200px]:shadow-none w-[296px] overflow-y-auto rounded-xl border border-[var(--tone-2a2b30)] bg-[var(--surface-raised)] px-4 py-3`}>
      <section>
        <div className="mb-1 flex items-center justify-between"><h2 className="text-[12px] font-normal text-text-dim">{t("Katılımcılar")}</h2><InvitePicker agents={agents} agentError={agentError} agentsLoading={agentsLoading} retryAgents={retryAgents} brandAccounts={brandAccounts} brandAccountsLoading={brandAccountsLoading} brandAccountsError={brandAccountsError} retryBrandAccounts={retryBrandAccounts} compact participants={group?.participants ?? []} disabled={!isOpen} onInvite={inviteAgent} /></div>
        <div>
          {activeParticipants.map((participant) => <div className="flex h-[30px] items-center gap-2" key={participant.agent_id}>
            <RoomParticipantAvatar agent={agents.find((agent) => agent.id === participant.agent_id)} participantID={participant.agent_id} size={18} />
            <span className="min-w-0 flex-1 truncate text-[13px] text-foreground">{shortAgentName(participant.agent_id, agents)}</span>
            {participant.agent_id === group?.participants[0]?.agent_id ? <span className="shrink-0 text-[12px] text-text-dim">{t("yönetici")}</span>
              : participant.running ? <span className="shrink-0 text-[12px] text-[color:var(--tone-d99e42)]">{t("çalışıyor{part}", { part: participant.running_since ? ` · ${formatDuration(participant.running_since, now)}` : "" })}</span> : null}
          </div>)}
        </div>
      </section>
      <section className="mt-3 border-t border-[var(--tone-2a2c30)] pt-3">
        <h2 className="text-[12px] font-normal text-text-dim">{t("Kullanım")}</h2>
        <div className="mt-3 space-y-4">
          <BudgetBar label={t("Tur")} value={group?.total_turns ?? 0} max={group?.max_turns ?? 0} display={(group?.max_turns ?? 0) > 0 ? `${group?.total_turns ?? 0} / ${group?.max_turns}` : String(group?.total_turns ?? 0)} />
          <BudgetBar label={t("Maliyet")} value={group?.total_cost_usd ?? 0} max={group?.max_cost_usd ?? 0} display={(group?.max_cost_usd ?? 0) > 0 ? `${dollars(group?.total_cost_usd ?? 0)} / ${dollars(group?.max_cost_usd ?? 0)}` : dollars(group?.total_cost_usd ?? 0)} />
        </div>
      </section>
      <section className="mt-4 border-t border-[var(--tone-2a2c30)] pt-3">
        <h2 className="text-[12px] font-normal text-text-dim">{t("Oda")}</h2>
        <p className="mt-3 flex min-w-0 items-center gap-2 truncate text-[13px] text-foreground"><Folder aria-hidden="true" className="shrink-0 text-muted-foreground" size={15} /><span className="truncate">{abbreviateHomePath(group?.work_dir ?? "", homeDir)}</span></p>
        <button className="mt-3 text-[13px] text-[color:var(--tone-e56a70)] hover:text-[color:var(--tone-ff8990)] disabled:opacity-40" disabled={!isOpen} onClick={() => void closeGroup()} type="button">
          {t("Odayı kapat")}
        </button>
      </section>
    </aside>
  </main>;
}

function BudgetBar({ label, value, max, display }: { label: string; value: number; max: number; display: string }) {
  const percent = Math.max(0, Math.min(100, max > 0 ? value / max * 100 : 0));
  return <div><div className="mb-1 flex items-center justify-between text-[13px]"><span className="text-[color:var(--tone-b9bbc1)]">{label}</span><span className="text-text-dim">{display}</span></div>{max > 0 && <div className="h-[3px] overflow-hidden rounded-full bg-[var(--tone-303238)]"><div className="h-full rounded-full bg-[var(--customize-accent)]" style={{ width: `${percent}%` }} /></div>}</div>;
}
