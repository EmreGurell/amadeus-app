import { WorkspaceScroll } from "@/components/app/workspace-scroll";
import { WorkspaceWelcome } from "@/components/app/workspace-welcome";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { browserTurn } from "@/lib/chat-browser";
import { computerTurn } from "@/lib/chat-computer";
import { ArrowDown } from "@/components/icons";
import { useStickToBottomContext } from "use-stick-to-bottom";
import { hasNewContent, type ContentSnapshot } from "@/lib/new-content";
import { approvalWaitingLabel } from "@/lib/subagent-status";
import {
  Conversation,
  ConversationContent,
} from "@/components/ai-elements/conversation";
import {
  AssistantTurn,
  groupTranscriptItems,
  UserMessage,
  type AssistantIdentity,
} from "@/components/app/message-parts";
import { splitUserNotices } from "@/components/app/user-notice-line";
import { newestArtifacts } from "@/components/app/user-artifact-line";
import { UserDeliveryLines } from "@/components/app/user-delivery-lines";
import { ChatMessageRail } from "@/components/app/chat-message-rail-view";
import { OffscreenTurns } from "@/components/app/offscreen-turns";
import { TranscriptSelectionActions } from "@/components/app/transcript-selection-actions";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { agentFor } from "@/lib/brand-agent";
import { SubagentApprovals } from "@/components/app/subagent-approvals";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import type { Agent, DashboardSkill } from "@/lib/api";
import type { ApprovalChoice, TranscriptItem } from "@/lib/transcript";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

interface Props {
  workspaceScope?: string;
  historyReady?: boolean;
  projectName?: string;
  items: TranscriptItem[];
  loading: boolean;
  sending: boolean;
  // The chat's context is being compacted (the latest turn's working indicator says "Sıkıştırıyor").
  compacting?: boolean;
  // While compacting: the transcript's item ids when the compaction began (see turnWorkingLabel).
  compactStartIds?: ReadonlySet<string>;
  // When the latest turn began (epoch ms): the working indicator counts from here.
  turnStartedAt?: number | null;
  approvalPending: string[];
  assistant: AssistantIdentity;
  canRetry: boolean;
  canEditMessages: boolean;
  decideApproval: (id: string, decision: ApprovalChoice) => void;
  onRetry: (prompt: string, attachments: AttachmentMetadata[]) => void;
  // A chosen follow-up question (see AssistantTurn's `followUps`), sent through the chat's normal send path.
  onFollowUp?: (text: string) => void;
  // Opens a project source from a context chunk's chip (this chat's project); without it the chip is not a button.
  onOpenProjectSource?: (sourceId: number) => void;
  // Sends a selection action's message (the Selection Actions bar over selected reply or message text); without it,
  // when the chat cannot take a message, no bar is offered.
  onSelectionSend?: (text: string) => void;
  onForkEdit: (items: TranscriptItem[], prompt: string, attachments: AttachmentMetadata[], skillIds: string[]) => void;
  // Branch from a turn: the transcript up to and including it, nothing changed, nothing sent.
  onForkBranch?: (items: TranscriptItem[]) => void;
  // Shown under a forked draft's history (e.g. that the model only gets the newest part of it).
  forkNotice?: string | null;
  agents: Agent[];
  skills?: DashboardSkill[];
  subagents: ChatSubagentsResponse;
  subagentEvents: string[];
  deliveryLimitReached: boolean;
  deliveryDisabled: boolean;
  onDeliverPending: () => void;
  onOpenSubagents: (agentId?: string) => void;
  onEditingChange: (editing: boolean) => void;
  // The bot's browser page as a small live picture (H9.1c), under the last answer that used it.
  browserCard?: ReactNode;
  // What the bot does in an app of this Mac (H9.1h), under the last answer that used one.
  computerCard?: ReactNode;
  // Where the sub-agents' ones go (H9.1f): at the end, with what else they show here.
  subagentCards?: (node: HTMLDivElement | null) => void;
}

// Appears above the composer only when the reader scrolled away and something new arrived;
// a click jumps to the bottom and re-attaches auto-scroll.
function NewMessagePill({ itemCount, lastItemId, lastTextLength }: ContentSnapshot) {
  const { isAtBottom, scrollToBottom } = useStickToBottomContext();
  const [unseen, setUnseen] = useState(false);
  const previous = useRef<ContentSnapshot>({ itemCount, lastItemId, lastTextLength });
  useEffect(() => {
    const next = { itemCount, lastItemId, lastTextLength };
    if (hasNewContent(previous.current, next) && !isAtBottom) setUnseen(true);
    previous.current = next;
  }, [isAtBottom, itemCount, lastItemId, lastTextLength]);
  useEffect(() => {
    if (isAtBottom) setUnseen(false);
  }, [isAtBottom]);
  if (!unseen || isAtBottom) return null;
  return <button type="button" onClick={() => { void scrollToBottom(); }}
    className="absolute bottom-3 left-1/2 flex -translate-x-1/2 items-center gap-1.5 rounded-full border border-panel-border bg-surface-raised px-3 py-1.5 text-[12px] text-foreground shadow-lg hover:bg-surface focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
    {t("Yeni mesaj")}
    <ArrowDown aria-hidden="true" size={13} strokeWidth={1.75} />
  </button>;
}


export function ChatMessages({ workspaceScope, historyReady = true, projectName, items, loading, sending, compacting = false, compactStartIds, turnStartedAt, approvalPending,
  assistant, canRetry, canEditMessages, decideApproval, onRetry, onFollowUp, onOpenProjectSource, onSelectionSend, onForkEdit, onForkBranch, forkNotice, agents,
  skills = [], subagents, subagentEvents, deliveryLimitReached, deliveryDisabled, onDeliverPending,
  onOpenSubagents, onEditingChange, browserCard, computerCard, subagentCards }: Props) {
  const turns = useMemo(() => groupTranscriptItems(items), [items]);
  // Per turn: what AssistantTurn draws, and the model's notices, files and pages to the person, drawn under it (H7.3a, c, d).
  const answers = useMemo(() => turns.map(splitUserNotices), [turns]);
  const artifacts = useMemo(() => newestArtifacts(items), [items]);
  const itemIndexById = useMemo(() => new Map(items.map((item, index) => [item.id, index])), [items]);
  const working = subagents.subagents.filter((subagent) => subagent.state === "working");
  const approvalWaitingSubagent = working.find((subagent) => subagent.awaiting_approval);
  const visible = turns.some((turn) => turn.user || turn.items.some((item) => item.kind !== "done"));
  const latestTurn = turns.length - 1;
  const cardTurn = useMemo(() => browserTurn(turns), [turns]);
  const computerCardTurn = useMemo(() => computerTurn(turns), [turns]);
  const railEntries = useMemo(() => turns.flatMap((turn) => turn.user?.kind === "user"
    ? [{ id: turn.user.id, text: turn.user.text }] : []), [turns]);
  return <Conversation key={workspaceScope} initial="instant" className="min-h-0 flex-1">
    <WorkspaceScroll scope={workspaceScope} loading={loading || !historyReady} />
    <ConversationContent className="mx-auto min-h-full w-full max-w-[1000px] gap-5 px-4 py-6">
      {loading ? <p className="text-[13px] text-text-dim">{t("Sohbet yükleniyor…")}</p>
        : !visible ? <WorkspaceWelcome projectName={projectName} />
          : turns.map((turn, index) => <div key={turn.user?.id ?? turn.items[0]?.id ?? `turn-${index}`}
            data-chat-turn="" data-rail-turn={turn.user?.kind === "user" ? turn.user.id : undefined}
            className="flex w-full flex-col gap-3">
            {turn.user && <UserMessage item={turn.user} agents={agents} skills={skills} onEditingChange={onEditingChange}
              onEdit={canEditMessages && turn.user.kind === "user" ? (prompt, attachments, skillIds) => {
              const index = itemIndexById.get(turn.user!.id);
              if (index !== undefined) onForkEdit(items.slice(0, index), prompt, attachments, skillIds);
              } : undefined}
              onBranch={canEditMessages && onForkBranch && turn.user.kind === "user" ? () => {
                const start = itemIndexById.get(turn.user!.id);
                const last = turn.items.at(-1);
                const end = last ? itemIndexById.get(last.id) : start;
                if (start !== undefined && end !== undefined) onForkBranch(items.slice(0, Math.max(start, end) + 1));
              } : undefined} />}
            {/* An automation's notices come before its result, which the person accepts later (H7.3e-3). */}
            <UserDeliveryLines notices={answers[index]!.notices.filter((item) => item.source)} artifacts={artifacts} />
            {(answers[index]!.turn.items.length > 0 || (index === latestTurn && sending))
              && <AssistantTurn turn={answers[index]!.turn} assistant={assistant} sending={sending}
                latest={index === latestTurn} canRetry={canRetry && turn.user?.kind === "user"}
                approvalPending={approvalPending} decideApproval={decideApproval}
                onRetry={onRetry} onFollowUp={onFollowUp} onOpenProjectSource={onOpenProjectSource}
                compacting={compacting} compactStartIds={compactStartIds} startedAt={turnStartedAt ?? undefined} />}
            <UserDeliveryLines notices={answers[index]!.notices.filter((item) => !item.source)} artifacts={artifacts} />
            {index === cardTurn && browserCard}
            {index === computerCardTurn && computerCard}
          </div>)}
      <OffscreenTurns turnCount={!loading && visible ? turns.length : 0} />
      {onSelectionSend && !loading && <TranscriptSelectionActions onSend={onSelectionSend} />}
      {forkNotice && <p role="status" className="border-t border-panel-border py-1.5 text-[12px] text-text-dim">{forkNotice}</p>}
      {subagentCards && <div ref={subagentCards} data-subagent-browsers="" className="flex min-w-0 flex-wrap gap-3 empty:hidden [&>*]:ml-0" />}
      <SubagentApprovals subagents={subagents.subagents} agents={agents} />
      {working.length > 0 && <button type="button" onClick={() => onOpenSubagents(approvalWaitingSubagent?.agent_id)}
        className="flex w-full items-center gap-2 border-t border-panel-border py-2 text-left hover:text-foreground">
        <span className="flex shrink-0 items-center">
          {working.slice(0, 4).map((subagent, index) => {
            const agent = agentFor(agents, subagent.agent_id);
            return <span key={subagent.agent_id} className={`relative rounded-[4px] border-2 border-background ${index > 0 ? "-ml-1.5" : ""}`}>
              <AgentAvatar agent={agent} size={16} />
            </span>;
          })}
        </span>
        {approvalWaitingSubagent
          ? <><span aria-hidden="true" className="size-1.5 shrink-0 rounded-full bg-warning" />
            <span className="min-w-0 truncate text-[12px] text-warning">{approvalWaitingLabel(working, agents)}</span></>
          : <span className="min-w-0 truncate text-[12px] text-muted-foreground">
            {t("{working} çalışıyor", { working: working.map((subagent) => agentFor(agents, subagent.agent_id).name).join(", ") })}
            {working.some((subagent) => subagent.turn_started_at) && <WorkingElapsed working={working} />}
          </span>}
      </button>}
      {subagentEvents.map((event, index) => <p key={`${index}:${event}`}
        className="border-t border-panel-border py-1.5 text-[12px] text-text-dim">{event}</p>)}
      {deliveryLimitReached && subagents.pending.length > 0 && <div
        className="flex items-center gap-3 border-t border-panel-border py-2 text-[12px]">
        <span className="min-w-0 flex-1 truncate text-muted-foreground">{t("Yardımcı botlardan {pendingLength} yeni mesaj", { pendingLength: subagents.pending.length })}</span>
        <button type="button" disabled={deliveryDisabled} onClick={onDeliverPending}
          className="shrink-0 rounded-md border border-panel-border px-2.5 py-1 text-foreground hover:bg-surface disabled:cursor-not-allowed disabled:opacity-40">
          {t("Gönder")}
        </button>
      </div>}
    </ConversationContent>
    {!loading && <ChatMessageRail entries={railEntries} />}
    <NewMessagePill itemCount={items.length} lastItemId={items.at(-1)?.id ?? null}
      lastTextLength={items.at(-1)?.text?.length ?? 0} />
  </Conversation>;
}

// Owns the one-second clock so only this label re-renders, not the whole transcript.
// The tick is skipped while the window is hidden; the label catches up on the next one.
function WorkingElapsed({ working }: { working: ChatSubagentsResponse["subagents"] }) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = window.setInterval(() => { if (!document.hidden) setNow(Date.now()); }, 1_000);
    return () => window.clearInterval(timer);
  }, []);
  return <>{` · ${formatWorkingElapsed(working, now)}`}</>;
}

function formatWorkingElapsed(working: ChatSubagentsResponse["subagents"], now: number): string {
  const starts = working.map((subagent) => subagent.turn_started_at ? Date.parse(subagent.turn_started_at) : Number.NaN)
    .filter(Number.isFinite);
  if (starts.length === 0) return "";
  const seconds = Math.max(0, Math.floor((now - Math.min(...starts)) / 1_000));
  if (seconds < 60) return t("{seconds} sn", { seconds });
  if (seconds < 3_600) return t("{minutes} dk", { minutes: Math.floor(seconds / 60) });
  const hours = Math.floor(seconds / 3_600);
  const minutes = Math.floor((seconds % 3_600) / 60);
  return minutes ? t("{hours} sa {minutes} dk", { hours, minutes }) : t("{hours} sa", { hours });
}
