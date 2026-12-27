import { formatElapsed } from "@/lib/elapsed";
import { useCallback, useEffect, useRef, useState } from "react";
import TaskRows, { type TaskRow } from "@/components/beautiful-ui/task-rows";
import type { FormEvent } from "react";
import { ArrowLeft, Bell, X } from "@/components/icons";
import { MessageResponse } from "@/components/ai-elements/message";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { SubagentQueryNotice } from "@/components/app/subagent-query-notice";
import { BoardTasksSection } from "@/components/app/board-tasks-section";
import { ArrowUpIcon } from "@/components/app/icons";
import { AssistantTurn, groupTranscriptItems } from "@/components/app/message-parts";
import { newestArtifacts } from "@/components/app/user-artifact-line";
import { UserDeliveryLines } from "@/components/app/user-delivery-lines";
import { splitUserNotices } from "@/components/app/user-notice-line";
import { apiJson, apiJsonWithTimeout, type Agent } from "@/lib/api";
import { roomResultMarkdown } from "@/lib/room-result-message";
import { agentFor, isSearchWorkerAgent } from "@/lib/brand-agent";
import { markSubagentNoticeSeen } from "@/lib/subagent-notices";
import { subagentNoticeLine } from "@amadeus/chat-core/subagent-delivery";
import { useApprovalDecisions } from "@/hooks/use-approval-decisions";
import { useSubagentEvents, type HarnessEvent } from "@/hooks/use-subagent-events";
import type { ChatSubagent, ChatSubagentsResponse, SubagentQueryStatus } from "@/hooks/use-subagents";
import { formatSubagentUsage } from "@/lib/subagent-usage";
import { formatSubagentWorkspace } from "@/lib/subagent-workspace";
import type { ApprovalChoice, TranscriptItem } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

const MESSAGE_POLL_ACTIVE_MS = 3_000;
const MESSAGE_POLL_IDLE_MS = 20_000;
const MESSAGE_REQUEST_TIMEOUT_MS = 8_000;

interface RoomMessage {
  seq: number;
  agent_id: string;
  type: string;
  content: string;
  created_at: string;
}

interface RoomMessagesResponse {
  messages: RoomMessage[];
}

interface RoomPostMessageResponse {
  delivered_to_chat?: string[];
  unknown_mentions?: string[];
  dispatch_failed?: string[];
  system_selected?: string[];
  no_mentions?: boolean;
}

interface Props {
  data: ChatSubagentsResponse;
  status?: SubagentQueryStatus;
  agents: Agent[];
  onClose: () => void;
  onRefresh: () => void;
  openAgentId?: string | null;
  onOpenAgentHandled?: () => void;
}

interface MessageCursor {
  key: string;
  afterSeq: number;
  messages: RoomMessage[];
}

function displayTask(subagent: ChatSubagent, agentName: string): string {
  const firstLine = subagent.task.split(/\r?\n/, 1)[0]?.trim();
  return firstLine || agentName;
}

function formatRelative(timestamp: string | undefined, now: number): string {
  if (!timestamp) return "";
  const seconds = Math.max(0, Math.floor((now - Date.parse(timestamp)) / 1_000));
  if (seconds < 5) return t("şimdi");
  if (seconds < 60) return t("{seconds} sn. önce", { seconds });
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return t("{minutes} dk. önce", { minutes });
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t("{hours} sa. önce", { hours });
  return t("{hours} gün önce", { hours: Math.floor(hours / 24) });
}

function errorMessage(error: unknown): string {
  return error instanceof Error && error.message ? error.message : t("İstek başarısız oldu");
}

function roomPostCouldNotWakeAgent(result: RoomPostMessageResponse): boolean {
  return Boolean(result.unknown_mentions?.length || result.dispatch_failed?.length || result.no_mentions);
}

function StopMark() {
  return <span aria-hidden="true" className="size-3 rounded-[2px] bg-composer-ink" />;
}

function subagentWasStopped(subagent: ChatSubagent, stoppedTurns: Record<string, string>, events: HarnessEvent[] = []): boolean {
  if (subagent.state === "failed" || subagent.state === "left") return false;
  // The panel is transient; the session journal owns the terminal outcome.
  const latestTurnEvent = events.filter((event) => ["turn.started", "turn.completed", "turn.failed", "turn.interrupted"].includes(event.type))
    .reduce<HarnessEvent | undefined>((latest, event) => !latest || event.seq > latest.seq ? event : latest, undefined);
  if (latestTurnEvent?.turn_id === stoppedTurns[subagent.agent_id]
    && (latestTurnEvent?.type === "turn.completed" || latestTurnEvent?.type === "turn.failed")) return false;
  const stoppedTurn = latestTurnEvent?.type === "turn.interrupted"
    ? latestTurnEvent.turn_id : stoppedTurns[subagent.agent_id];
  if (!stoppedTurn) return false;
  const turnIDs = [subagent.active_turn_id, subagent.queued_turn_id].filter(Boolean);
  if (turnIDs.some((turnID) => turnID !== stoppedTurn) || hasTurnStartedAfterStop(events, stoppedTurn)) return false;
  return subagent.state !== "working" || turnIDs.includes(stoppedTurn);
}

function hasTurnStartedAfterStop(events: HarnessEvent[], stoppedTurn: string): boolean {
  const stoppedEventSeq = events.reduce((latest, event) =>
    event.type === "turn.interrupted" && event.turn_id === stoppedTurn
      ? Math.max(latest, event.seq) : latest, 0);
  return stoppedEventSeq > 0 && events.some((event) =>
    event.type === "turn.started" && event.seq > stoppedEventSeq && event.turn_id !== stoppedTurn);
}

interface SubagentRowInput {
  subagent: ChatSubagent; agent: Agent; now: number; busy: boolean; stopped: boolean;
  onSelect: () => void; onStop?: () => void;
}

/** One subagent as a Task Rows row; a bell before the time tells that it handed something to the person (H7.3e-1). */
function subagentRow(input: SubagentRowInput): TaskRow {
  const row = subagentStateRow(input);
  const { agent, subagent: { last_notice: notice } } = input;
  if (!notice) return row;
  // The row is one narrow line, so what was handed over is said in the tooltip and to a screen reader only.
  const line = subagentNoticeLine(agent.name, notice.kind);
  return { ...row, meta: <span className="flex items-center gap-1.5">
    <span title={line} className="flex items-center">
      <Bell aria-hidden="true" size={11} strokeWidth={1.75} />
      <span data-subagent-notice="" className="sr-only">{line}</span>
    </span>
    {row.meta}
  </span> };
}

/** The row itself: the subagent's state as badge and pill, the live time as meta, stop on hover. */
function subagentStateRow({ subagent, agent, now, busy, stopped, onSelect, onStop }: SubagentRowInput): TaskRow {
  const working = subagent.state === "working";
  const starting = working && !subagent.active_turn_id && Boolean(subagent.queued_turn_id);
  const task = displayTask(subagent, agent.name);
  // What the subagent spent (H6.1e) and its own copy of the project (H6.2b) are said in the row's tooltip:
  // the row is one narrow line.
  const workspace = subagent.workspace ? formatSubagentWorkspace(subagent.workspace) : null;
  const title = [task, formatSubagentUsage(subagent.usage), workspace?.text, workspace?.title].filter(Boolean).join("\n");
  const base = {
    id: subagent.agent_id, label: task, title, onClick: onSelect,
    leading: <AgentAvatar agent={agent} size={18} />,
  };
  if (stopped) return { ...base, status: "stopped" };
  if (working) {
    const canStop = Boolean(subagent.active_turn_id || subagent.queued_turn_id) && onStop;
    return {
      ...base,
      status: starting ? "pending" : "running",
      ...(starting ? { pill: t("Başlıyor…"), pillTone: "neutral" as const }
        : subagent.awaiting_approval ? { pill: t("Onay bekliyor"), pillTone: "orange" as const, still: true } : {}),
      meta: subagent.active_turn_id ? formatElapsed(subagent.turn_started_at, now) : undefined,
      action: canStop ? <button type="button" aria-label={t("{agentName} botunu durdur", { agentName: agent.name })}
        title={t("Durdur")} disabled={busy} onClick={onStop}
        className="flex size-7 shrink-0 items-center justify-center rounded-full bg-foreground text-composer-ink opacity-0 transition-opacity group-hover/task-row:opacity-100 group-focus-within/task-row:opacity-100 disabled:cursor-not-allowed disabled:opacity-40">
        <StopMark />
      </button> : undefined,
    };
  }
  const meta = formatRelative(subagent.left_at ?? subagent.last_activity_at, now);
  if (subagent.state === "failed") return { ...base, status: "failed", meta };
  if (subagent.state === "left") return { ...base, status: "stopped", pill: t("Ayrıldı"), meta };
  return { ...base, status: "done", pill: t("Bitti"), meta };
}

// A row's stop state reads the subagent's own event stream, so each row keeps a hook; the list is drawn once.
function SubagentStopProbe({ subagent, stoppedTurns, onChange }: {
  subagent: ChatSubagent; stoppedTurns: Record<string, string>; onChange: (agentId: string, stopped: boolean) => void;
}) {
  const eventStream = useSubagentEvents(subagent.session_id, subagent.state === "working");
  const stopped = subagentWasStopped(subagent, stoppedTurns, eventStream.events);
  useEffect(() => { onChange(subagent.agent_id, stopped); }, [onChange, stopped, subagent.agent_id]);
  return null;
}

function SubagentRows({ label, subagents, agents, now, busy, stoppedTurns, onSelect, onStop }: {
  label: string; subagents: ChatSubagent[]; agents: Agent[]; now: number; busy: boolean;
  stoppedTurns: Record<string, string>;
  onSelect: (subagent: ChatSubagent) => void; onStop?: (subagent: ChatSubagent) => void;
}) {
  const [stoppedById, setStoppedById] = useState<Record<string, boolean>>({});
  const report = useCallback((agentId: string, stopped: boolean) => {
    setStoppedById((current) => current[agentId] === stopped ? current : { ...current, [agentId]: stopped });
  }, []);
  // Until a row's stream has reported, the local stop record alone decides (as the stream starts empty).
  const rows = subagents.map((subagent) => subagentRow({
    subagent, agent: agentFor(agents, subagent.agent_id), now, busy,
    stopped: stoppedById[subagent.agent_id] ?? subagentWasStopped(subagent, stoppedTurns),
    onSelect: () => onSelect(subagent), onStop: onStop ? () => onStop(subagent) : undefined,
  }));
  return <>
    {subagents.map((subagent) => <SubagentStopProbe key={subagent.agent_id} subagent={subagent}
      stoppedTurns={stoppedTurns} onChange={report} />)}
    <TaskRows rows={rows} aria-label={label} labels={{ running: t("Çalışıyor"), stopped: t("Durduruldu") }} />
  </>;
}

// The running subagent turn's start (epoch ms) for the working indicator's timer; nothing when it is unknown.
function subagentTurnStart(value?: string): number | undefined {
  const time = value ? Date.parse(value) : Number.NaN;
  return Number.isFinite(time) ? time : undefined;
}

function SubagentTranscript({ items, agent, working, startedAt, approvalPending, decideApproval }: {
  items: TranscriptItem[]; agent: Agent; working: boolean; startedAt?: number; approvalPending: string[];
  decideApproval: (id: string, decision: ApprovalChoice) => void;
}) {
  const turns = groupTranscriptItems(items);
  // As in the main chat: what a turn handed to the person is drawn under it (H7.3e-1).
  const answers = turns.map(splitUserNotices);
  const artifacts = newestArtifacts(items);
  return <div className="space-y-4">
    {turns.map((turn, index) => <div key={turn.user?.id ?? turn.items[0]?.id ?? `turn-${index}`} className="space-y-3">
      {turn.user && <div className="max-w-[96%] self-start rounded-md border border-panel-border bg-surface-raised/60 px-3 py-2 text-[12px] leading-5 text-muted-foreground">
        <span className="mb-0.5 block font-mono text-[11px] uppercase tracking-wide text-text-dim">{t("Görev / yönlendirme")}</span>
        <MessageResponse>{turn.user.text ?? ""}</MessageResponse>
      </div>}
      {(answers[index]!.turn.items.length > 0 || (working && index === turns.length - 1)) && <AssistantTurn turn={answers[index]!.turn} assistant={{ agent, label: agent.name }}
        sending={working && index === turns.length - 1} latest={index === turns.length - 1} canRetry={false} startedAt={startedAt}
        approvalPending={approvalPending} decideApproval={decideApproval} />}
      <UserDeliveryLines notices={answers[index]!.notices} artifacts={artifacts} />
    </div>)}
  </div>;
}

export function SubagentsView({ data, status, agents, onClose, onRefresh, openAgentId, onOpenAgentHandled }: Props) {
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [messages, setMessages] = useState<RoomMessage[]>([]);
  const [now, setNow] = useState(Date.now());
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState("");
  const [listError, setListError] = useState("");
  const [stoppedTurns, setStoppedTurns] = useState<Record<string, string>>({});
  const selected = data.subagents.find((subagent) => subagent.agent_id === selectedId) ?? null;
  const selectedAgent = selected ? agentFor(agents, selected.agent_id) : null;
  const hasWorking = data.subagents.some((subagent) => subagent.state === "working");
  const roomId = data.room?.id ?? null;
  const messageCursor = useRef<MessageCursor>({ key: "", afterSeq: 0, messages: [] });
  const eventStream = useSubagentEvents(selected?.session_id ?? null, selected?.state === "working");
  const selectedStopped = selected ? subagentWasStopped(selected, stoppedTurns, eventStream.events) : false;
  const showRoomMessages = (eventStream.status === "unavailable" || eventStream.status === "ready")
    && !eventStream.hasEvents;

  useEffect(() => {
    if (!openAgentId) return;
    setSelectedId(openAgentId);
    onOpenAgentHandled?.();
  }, [onOpenAgentHandled, openAgentId]);

  const noticeId = selected?.last_notice?.id;
  useEffect(() => {
    if (!noticeId) return;
    markSubagentNoticeSeen(noticeId);
    // The log of an agent that is done is not polled: a short turn between two list reads would leave it out.
    if (eventStream.status === "ready" && !eventStream.events.some((event) => event.item_id === noticeId)) eventStream.refresh();
    // Only for another notice: the log's own state must not start another read.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [noticeId]);

  useEffect(() => {
    setStoppedTurns((current) => {
      let changed = false;
      const next = { ...current };
      for (const [agentID, stoppedTurn] of Object.entries(current)) {
        const subagent = data.subagents.find((item) => item.agent_id === agentID);
        if (!subagent) {
          delete next[agentID];
          changed = true;
          continue;
        }
        const hasNewerTurn = [subagent.active_turn_id, subagent.queued_turn_id]
          .some((turnID) => turnID && turnID !== stoppedTurn);
        if (hasNewerTurn) {
          delete next[agentID];
          changed = true;
        }
      }
      return changed ? next : current;
    });
  }, [data.subagents]);

  useEffect(() => {
    if (!selected) return;
    const stoppedTurn = stoppedTurns[selected.agent_id];
    if (!stoppedTurn || !hasTurnStartedAfterStop(eventStream.events, stoppedTurn)) return;
    setStoppedTurns((current) => {
      if (current[selected.agent_id] !== stoppedTurn) return current;
      const next = { ...current };
      delete next[selected.agent_id];
      return next;
    });
  }, [eventStream.events, selected, stoppedTurns]);

  useEffect(() => {
    if (!hasWorking && !selected) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1_000);
    return () => window.clearInterval(timer);
  }, [hasWorking, selected]);

  useEffect(() => {
    if (!showRoomMessages || !roomId || !selected) return;
    const key = `${roomId}:${selected.agent_id}`;
    if (messageCursor.current.key !== key) {
      messageCursor.current = { key, afterSeq: 0, messages: [] };
      setMessages([]);
    }

    let live = true;
    let requestInFlight = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let controller: AbortController | undefined;
    const poll = async () => {
      if (!live || requestInFlight) return;
      requestInFlight = true;
      const requestController = new AbortController();
      controller = requestController;
      try {
        const result = await apiJsonWithTimeout<RoomMessagesResponse>(
          "gateway", "GET",
          `/v1/rooms/${encodeURIComponent(roomId)}/messages?after_seq=${messageCursor.current.afterSeq}`,
          undefined, MESSAGE_REQUEST_TIMEOUT_MS, requestController.signal,
        );
        if (live) {
          const cursor = messageCursor.current;
          const bySeq = new Map(cursor.messages.map((message) => [message.seq, message]));
          for (const message of result.messages ?? []) {
            cursor.afterSeq = Math.max(cursor.afterSeq, message.seq);
            if (message.agent_id === selected.agent_id && (message.type === "message" || message.type === "result")) bySeq.set(message.seq, message);
          }
          cursor.messages = [...bySeq.values()].sort((left, right) => left.seq - right.seq);
          setMessages(cursor.messages);
        }
      } catch (error) {
        if (live && !requestController.signal.aborted) console.warn("Yardımcı bot mesajları alınamadı:", error);
      } finally {
        requestInFlight = false;
        controller = undefined;
        if (live) {
          timer = setTimeout(() => { void poll(); }, selected.state === "working"
            ? MESSAGE_POLL_ACTIVE_MS : MESSAGE_POLL_IDLE_MS);
        }
      }
    };

    void poll();
    return () => {
      live = false;
      if (timer !== undefined) clearTimeout(timer);
      controller?.abort();
    };
  }, [eventStream.status, eventStream.hasEvents, roomId, selected?.agent_id, selected?.session_id,
    selected?.state, showRoomMessages]);

  const refreshAfterAction = () => {
    onRefresh();
    eventStream.refresh();
  };

  const approvals = useApprovalDecisions(refreshAfterAction);
  const approvalPending = approvals.pending;
  const approvalErrors = approvals.errors;
  const approvalDecisions = approvals.decisions;
  const decideSubagentApproval = approvals.decide;

  const transcriptItems = eventStream.items.map((item) => {
    if (item.kind !== "approval" || !item.approvalId) return item;
    return {
      ...item,
      ...(approvalDecisions[item.approvalId] ? { decision: approvalDecisions[item.approvalId] } : {}),
      ...(approvalErrors[item.approvalId] ? { approvalError: approvalErrors[item.approvalId] } : {}),
    };
  });

  const stopSubagent = async (subagent: ChatSubagent, selectedView: boolean) => {
    const turnID = subagent.active_turn_id || subagent.queued_turn_id;
    if (!turnID || busy) return;
    setBusy(true);
    setActionError("");
    setListError("");
    try {
      await apiJson("gateway", "POST", `/v1/harness/turns/${encodeURIComponent(turnID)}/interrupt?cancel_queued=1`);
      setStoppedTurns((current) => ({ ...current, [subagent.agent_id]: turnID }));
      onRefresh();
      if (selectedView) eventStream.refresh();
    } catch (error) {
      const message = errorMessage(error);
      if (selectedView) setActionError(message);
      else setListError(message);
    } finally {
      setBusy(false);
    }
  };

  const sendToSubagent = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!selected || !roomId || busy || selected.awaiting_approval
      || (selected.state === "working" && selectedStopped)) return;
    const form = event.currentTarget;
    const field = form.elements.namedItem("subagent-prompt");
    const message = field instanceof HTMLTextAreaElement ? field.value.trim() : "";
    if (!message) return;
    if (selected.state === "working" && !selected.active_turn_id) return;

    setBusy(true);
    setActionError("");
    try {
      let wakeFailed = false;
      if (selected.state === "working") {
        if (!selected.active_turn_id) throw new Error(t("Yardımcı botun etkin turu bulunamadı"));
        const workdir = data.room?.workdir;
        if (!workdir) throw new Error(t("Odanın çalışma dizini bulunamadı"));
        await apiJson("gateway", "POST", `/v1/harness/turns/${encodeURIComponent(selected.active_turn_id)}/steer`, {
          session_id: selected.session_id,
          agent_id: selected.agent_id,
          workdir,
          prompt: message,
          command_id: crypto.randomUUID(),
          turn_id: crypto.randomUUID(),
        });
      } else {
        const result = await apiJson<RoomPostMessageResponse>("gateway", "POST", `/v1/rooms/${encodeURIComponent(roomId)}/messages`, {
          message: `@${selected.agent_id} ${message}`,
        });
        wakeFailed = roomPostCouldNotWakeAgent(result);
        if (!wakeFailed) {
          setStoppedTurns((current) => {
            const next = { ...current };
            delete next[selected.agent_id];
            return next;
          });
        }
      }
      form.reset();
      refreshAfterAction();
      if (wakeFailed) {
        setActionError(t("Mesaj odaya yazıldı ama {selectedAgentName} uyandırılamadı", { selectedAgentName: selectedAgent?.name ?? selected.agent_id }));
      }
    } catch (error) {
      setActionError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const active = data.subagents.filter((subagent) => subagent.state === "working");
  // A finished project search (H6.3a worker with no agent record) is not worth a row of its own: one line counts them.
  const foldedSearches = data.subagents.filter((subagent) => subagent.state === "left"
    && isSearchWorkerAgent(agentFor(agents, subagent.agent_id)));
  const finished = data.subagents.filter((subagent) => subagent.state !== "working" && !foldedSearches.includes(subagent));
  const usageTotal = formatSubagentUsage(data.subagents_usage_total ?? undefined);

  if (selected && selectedAgent) {
    const canSend = selected.state === "working" || selected.state === "done" || selected.state === "failed";
    // The panel around it has p-4 (2rem) and a 1px border on each side; a taller detail would make the whole panel scroll and carry the header away.
    return <div className="flex min-h-0 min-w-0 max-h-[calc(100dvh-88px-2rem-2px)] flex-col">
      <div className="mb-4 flex min-h-8 items-center gap-3 border-b border-panel-border pb-3">
        <button type="button" aria-label={t("Yardımcı bot listesine dön")} onClick={() => {
          setSelectedId(null);
          setActionError("");
        }} className="flex size-6 shrink-0 items-center justify-center text-muted-foreground hover:text-foreground">
          <ArrowLeft aria-hidden="true" size={17} strokeWidth={1.5} />
        </button>
        <AgentAvatar agent={selectedAgent} size={24} />
        <h2 className="min-w-0 flex-1 truncate text-[13px] font-medium">{selectedAgent.name}</h2>
      </div>
      <div className="min-h-0 min-w-0 flex-1 overflow-x-hidden overflow-y-auto pr-1">
        <SubagentQueryNotice status={status} onRefresh={onRefresh} />
        {selected.state === "working" && <>
          <p className="mb-3 text-[12px] tabular-nums text-muted-foreground">
            {selectedStopped ? t("Durduruldu") : selected.awaiting_approval ? t("Onay bekliyor")
              : selected.active_turn_id ? t("{turnstartedat} süredir çalışıyor", { turnstartedat: formatElapsed(selected.turn_started_at, now) }) : t("Başlıyor…")}
          </p>
          <div aria-hidden="true" className="mb-3 h-px bg-composer-surface" />
        </>}
        {selected.state !== "working" && selectedStopped && <p className="mb-3 text-[12px] text-muted-foreground">{t("Durduruldu")}</p>}
        {selected.state === "failed" && <p className="mb-3 text-[12px] text-error">{t("Başarısız")}</p>}
        {selected.task.trim() && (eventStream.status !== "ready"
          || !eventStream.items.some((item) => item.kind === "user")) && <p className="mb-4 whitespace-pre-wrap text-[12px] leading-5 text-muted-foreground">
          {t("Görev: {task}", { task: selected.task })}
        </p>}
        {eventStream.hasEvents && <SubagentTranscript
          items={transcriptItems} agent={selectedAgent} working={selected.state === "working" && !selectedStopped}
          startedAt={subagentTurnStart(selected.turn_started_at)}
          approvalPending={approvalPending} decideApproval={(id, decision) => { void decideSubagentApproval(id, decision); }} />}
        {eventStream.status === "ready" && eventStream.hasEvents && eventStream.items.length === 0
          && <p className="text-[12px] text-muted-foreground">{t("Gösterilecek oturum olayı yok.")}</p>}
        {eventStream.status === "unavailable" && eventStream.hasEvents
          && <p className="mt-2 text-[12px] text-muted-foreground/70">{t("Güncellenemedi, yeniden deneniyor")}</p>}
        {eventStream.status === "loading" && <p className="text-[12px] text-muted-foreground">{t("Yardımcı bot oturumu yükleniyor…")}</p>}
        {showRoomMessages && <div className="space-y-3">
          {messages.map((message) => <article key={message.seq} className="text-[13px] leading-5 text-foreground">
            <MessageResponse>{message.type === "result" ? roomResultMarkdown(message.content) : message.content}</MessageResponse>
          </article>)}
          {messages.length === 0 && <p className="text-[12px] text-muted-foreground">{t("Henüz oda mesajı yok.")}</p>}
        </div>}
      </div>
      {canSend && <form onSubmit={(event) => void sendToSubagent(event)} className="mt-3 border-t border-panel-border pt-3">
        {!selectedStopped && selected.queued.length > 0 && <div className="mb-3 space-y-1.5">
          <p className="text-[12px] text-muted-foreground">{t("Sırada")}</p>
          {selected.queued.map((item) => <div key={item.command_id} className="flex min-w-0 items-start gap-2 text-[12px] leading-4 text-muted-foreground/70">
            <span className="min-w-0 flex-1 whitespace-pre-wrap break-words">{item.prompt}</span>
            <button type="button" aria-label={t("Sıradaki mesajı iptal et: {prompt}", { prompt: item.prompt })} title={t("Kuyruktan çıkar")}
              disabled={busy} onClick={async () => {
                setBusy(true);
                setActionError("");
                try {
                  await apiJson("gateway", "DELETE", `/v1/harness/sessions/${encodeURIComponent(selected.session_id)}/queue/${encodeURIComponent(item.command_id)}`);
                  refreshAfterAction();
                } catch (error) {
                  setActionError(errorMessage(error));
                } finally {
                  setBusy(false);
                }
              }}
              className="flex size-4 shrink-0 items-center justify-center text-muted-foreground/70 hover:text-foreground disabled:opacity-40">
              <X aria-hidden="true" size={12} strokeWidth={1.5} />
            </button>
          </div>)}
        </div>}
        <div className="flex items-center gap-2">
          {selected.state === "working" && !selectedStopped && (selected.active_turn_id || selected.queued_turn_id) && <button type="button" aria-label={busy ? t("Durduruluyor") : t("Durdur")}
            title={t("Durdur")} disabled={busy} onClick={() => void stopSubagent(selected, true)}
            className="flex size-9 shrink-0 items-center justify-center rounded-full bg-foreground text-composer-ink disabled:opacity-40">
            <StopMark />
          </button>}
          <textarea name="subagent-prompt" rows={1}
            disabled={busy || selected.awaiting_approval || (selected.state === "working" && (!selected.active_turn_id || selectedStopped))} aria-label={t("Yardımcı bota mesaj")}
            placeholder={selected.awaiting_approval ? t("Onay bekliyor — yukarıdan karar ver")
              : selected.state === "working" ? (selectedStopped ? t("Durduruldu")
                // Native and Claude Code turns read it at their next tool boundary; Codex turns and messages that
                // cannot join a running turn (attachments, another model, a "/" command) wait for it to end.
                // The view does not know the turn's engine, so one hint covers both.
                : selected.active_turn_id ? t("Çalışan tura iletilir; giremezse tur bitince…") : t("Başlıyor…")) : t("Mesaj gönder…")}
            onKeyDown={(event) => {
              if (event.key !== "Enter" || event.shiftKey || event.nativeEvent.isComposing) return;
              event.preventDefault();
              event.currentTarget.form?.requestSubmit();
            }}
            onChange={() => setActionError("")}
            className="h-9 min-w-0 flex-1 resize-none rounded-md border border-panel-border bg-composer-surface px-3 py-2 text-[12px] leading-4 text-foreground outline-none placeholder:text-text-dim focus-visible:ring-1 focus-visible:ring-ring disabled:opacity-50" />
          <button type="submit" aria-label={t("Gönder")} disabled={busy || selected.awaiting_approval
            || (selected.state === "working" && (!selected.active_turn_id || selectedStopped))}
            className="flex size-9 shrink-0 items-center justify-center rounded-full bg-foreground text-composer-ink disabled:opacity-40">
            <ArrowUpIcon />
          </button>
        </div>
        {actionError && <p role="alert" className="mt-2 text-[12px] text-warning">{actionError}</p>}
      </form>}
    </div>;
  }

  return <div>
    <div className="mb-4 flex min-h-8 items-center gap-3 border-b border-panel-border pb-3">
      <button type="button" aria-label={t("Panel kartlarına dön")} onClick={onClose}
        className="flex size-6 shrink-0 items-center justify-center text-muted-foreground hover:text-foreground">
        <ArrowLeft aria-hidden="true" size={17} strokeWidth={1.5} />
      </button>
      <h2 className="text-[13px] font-medium">{t("Yardımcı botlar")}</h2>
    </div>
    <SubagentQueryNotice status={status} onRefresh={onRefresh} />
    <BoardTasksSection tasks={data.tasks} agents={agents} />
    {(data.subagents.length > 0 || (!status?.error && (!status?.loading || status.lastSuccessAt !== null))) && <div className="space-y-5">
      <section>
        <h3 className="mb-2 text-[12px] text-muted-foreground">{t("Aktif · {activeLength}", { activeLength: active.length })}</h3>
        {active.length === 0 ? <p className="px-1 text-[12px] text-muted-foreground">{t("Aktif yardımcı bot yok")}</p>
          : <SubagentRows label={t("Aktif yardımcı botlar")} subagents={active} agents={agents} now={now} busy={busy}
            stoppedTurns={stoppedTurns}
            onSelect={(subagent) => setSelectedId(subagent.agent_id)}
            onStop={(subagent) => void stopSubagent(subagent, false)} />}
        {listError && <p role="alert" className="mt-2 text-[12px] text-warning">{listError}</p>}
      </section>
      <section>
        <h3 className="mb-2 text-[12px] text-muted-foreground">{t("Sonlanan · {finishedLength}", { finishedLength: finished.length })}</h3>
        {finished.length > 0 && <SubagentRows label={t("Sonlanan yardımcı botlar")} subagents={finished} agents={agents} now={now}
          busy={busy} stoppedTurns={stoppedTurns}
          onSelect={(subagent) => setSelectedId(subagent.agent_id)} />}
        {foldedSearches.length > 0 && <p data-subagent-searches="" className="mt-1 px-1 text-[12px] text-muted-foreground">{t("{foldedSearchesLength} arama", { foldedSearchesLength: foldedSearches.length })}</p>}
      </section>
      {usageTotal && <p data-subagents-usage-total="" className="px-1 text-[12px] leading-4 text-muted-foreground/70">{t("Yardımcı botlar toplamı: {usageTotal}", { usageTotal })}</p>}
    </div>}
  </div>;
}
