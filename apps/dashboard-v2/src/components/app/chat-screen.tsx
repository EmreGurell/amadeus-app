import { createComposerTransferSeed, readRestoredComposerTransferSeed, forgetRestoredComposerTransferSeed } from "@/lib/composer-transfer";
import { registerChatWindowSnapshot, setChatWindowBusy } from "@/lib/chat-window-client";
import { BotWelcome } from "@/components/app/bot-welcome";
import { WorkspaceWelcome, type WelcomeProjectMenu } from "@/components/app/workspace-welcome";
import { readWorkspaceDraft, writeWorkspaceDraft, moveWorkspaceDraft, showWorkspaceStart, resultDraftForScope } from "@/lib/chat-workspace";
import { useChatPermissionPreset } from "@/hooks/use-chat-permission-preset";
import { useChatGoal } from "@/hooks/use-chat-goal";
import { GoalCard } from "@/components/app/goal-card";
import { WakeupStrip } from "@/components/app/wakeup-strip";
import { BrowserCard, BrowserLarge, browserParts, useBrowserPlace } from "@/components/app/browser-strip";
import { ComputerCard, SubagentComputers } from "@/components/app/computer-card";
import { useChatComputer } from "@/hooks/use-chat-computer";
import { useChatBrowser } from "@/hooks/use-chat-browser";
import { browserCalls } from "@/lib/chat-browser";
import { useChatWakeup } from "@/hooks/use-chat-wakeup";
import { defaultChatApprovalMode } from "@/lib/chat-approval-default";
import { ChatPlanModeScopeProvider } from "@/hooks/use-chat-plan-mode";
import { PermissionPresetPicker } from "@/components/app/permission-preset-picker";
import { ComposerContextIndicator } from "@/components/app/context-gauge";
import { compactDisabledReason, turnContextReport, type ContextReport } from "@/lib/context-usage";
import type { ContextCompactControl } from "@/components/app/context-gauge";
import type { ApprovalMode, PermissionPreset } from "@/lib/api";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState,
  type ChangeEvent, type ClipboardEvent, type DragEvent, type ReactNode } from "react";
import { motion } from "motion/react";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { ComposerBeam } from "@/components/app/composer-beam";
import { Mic, MicOff, Volume2, VolumeX, WandSparkles, X } from "@/components/icons";
import { VoiceBeam } from "voice-glow";
import { ChatBackground, useChatBackground } from "@/components/app/chat-background";
import { ChatMessages } from "@/components/app/chat-messages";
import { UsageLimitDock } from "@/components/app/usage-limit-dock";
import { useChatAccountMove } from "@/hooks/use-chat-account-move";
import { UsageLimitServerDock } from "@/components/app/usage-limit-server-dock";
import { recoverChatTurns } from "@/lib/chat-turn-recovery";
import { catchUpServerResumes } from "@/lib/chat-resume-catchup";
import { limitWasServerOwned, rememberServerOwnedLimit, serverResumeKnown } from "@/lib/chat-resume-server";
import { AUTO_RESUME_INPUT_KEY, findActiveUsageLimit, usageLimitOf } from "@/lib/usage-limit";
import { CONTINUE_PROMPT, decideResumeFire, dropAccountResumes, dropSupersededResumes, failResume, isOpen,
  markResumeFired, rescheduleResume, resumeAccountKey, staleResume, type ResumeKind } from "@/lib/usage-limit-resume";
import { useMountedResumeChat, useResumeIntents, useServerOwnsResume } from "@/hooks/use-usage-limit-resume";
import type { AccountsUsage } from "@/lib/provider-usage";
import { RIGHT_PANEL_BREAKPOINT, WorkspaceRightPanel, useWorkspaceWidth, useWorkspaceInfoGutter } from "@/components/app/workspace-columns";
import { ChatRightPanel } from "@/components/app/chat-right-panel";
import { ChatSkillRemovalNotice } from "@/components/app/chat-skill-removal-notice";
import { SubagentsView } from "@/components/app/subagents-view";
import type { AssistantIdentity } from "@/components/app/message-parts";
import { ArrowUpIcon, ChevronDownIcon, ComposerPlusIcon,
  ContextBranchIcon, ContextLocalIcon, ContextProjectIcon, VoiceWaveIcon } from "@/components/app/icons";
import { DictationFooter } from "@/components/app/dictation-footer";
import { ComposerAttachmentStrip } from "@/components/app/attachment-views";
import { LiveVoiceOrb } from "@/components/app/live-voice-orb";
import { MessageQueue, claimMessageQueuePump, getMessageQueueState, messageQueueKey,
  moveMessageQueue, releaseMessageQueuePump, sameMessageQueue, updateMessageQueue, useMessageQueue,
  type QueuedMessage } from "@/components/app/message-queue";
import { PromptInput, PromptInputBody, PromptInputButton,
  PromptInputTextarea, PromptInputTools } from "@/components/ai-elements/prompt-input";
import { SlashMenu } from "@/components/app/slash-menu";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem,
  DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { ModelPicker, brandTarget, isTargetAvailable, persistStoredTarget, readStoredTarget, storedTarget,
  selectPickerEnv, targetChipLabel, useModelPickerCatalog, useSelectedModelCatalog, type ChatTarget, type StoredChatTarget,
  agentTarget, usableAgentEffort } from "@/components/app/model-picker";
import type { SettingsSection } from "@/components/app/settings-dialog";
import { contextTruncation } from "@/lib/chat-session-context.mjs";
import { forkAnchorFor, forkTruncationNoticeVisible } from "@/lib/chat-fork";
import { COMPACT_FAILED_TEXT, readStoredSessionTarget, useChatSession, type ChatForkSeed, type ChatSendOptions, type ChatSendResult } from "@/hooks/use-chat-session";
import { useAgentSources } from "@/hooks/use-agent-sources";
import { useGitStatus } from "@/hooks/use-git-status";
import { useSubagents, type ChatPendingRoomMessage } from "@/hooks/use-subagents";
import { useSubagentNoticeAlerts } from "@/hooks/use-subagent-notice-alerts";
import { SubagentApprovalStrip } from "@/components/app/subagent-approval-strip";
import { SubagentNoticeStrip } from "@/components/app/subagent-notice-strip";
import { ResultReviewNote } from "@/components/app/result-review-note";
import type { ReviewRoute } from "@/components/app/review/review-page";
import { revealSubagentApproval } from "@/lib/subagent-approval-status";
import { useDictationComposerGuard } from "@/hooks/use-dictation-composer-guard";
import { useLiveVoice, type LiveVoiceController } from "@/hooks/use-live-voice";
import { useVoiceDictationSupported } from "@/hooks/use-voice-dictation-support";
import { useAttachments } from "@/hooks/use-attachments";
import { apiJson, onBackendReady, type Agent, type ChatProject, type ChatSession, type DashboardSkill, type Project } from "@/lib/api";
import { attachmentCapabilitiesPath, deleteAttachment, fetchAttachmentCapabilities } from "@/lib/attachment-api";
import { chatPlanAvailable, isNativeOnlyBrand, runsOnNativeLoop } from "@/lib/provider-brands";
import { deleteUnboundOrQueueAttachments, queueAbandonedDraftAttachments,
  queueUnpersistedMessageAttachments } from "@/lib/chat-attachment-cleanup";
import {
  canSubmitAttachments, forkAttachmentsForComposer, queuedMessage, transcriptAttachmentIds,
  createReadyAttachment, unsupportedAttachmentMessage,
  type AttachmentCapabilities, type AttachmentMetadata, type AttachmentStateItem,
} from "@/lib/attachment-state.mjs";
import { AGENTS_CHANGED_EVENT } from "@/lib/agent-events";
import { canUseChatDictation, resolveDictationDispatch } from "@/lib/dictation-state.mjs";
import { beginLiveVoiceReplyTracking, createLiveVoiceScopeTracker, endLiveVoiceReplyTracking,
  composerBorderBeamActive, finishLiveVoiceReplyAttempt, liveVoiceComposerMode, resolveLiveVoiceScope, selectLiveVoiceReplies,
  type LiveVoiceComposerMode } from "@/lib/live-voice-state.mjs";
import { resolveQuickChatTarget, type QuickChatSubmission } from "@/lib/quick-chat-flow";
import { useQuickChatLiveVoiceHandoff } from "@/hooks/use-quick-chat-live-voice-handoff";
import { useQuickChatTextHandoff } from "@/hooks/use-quick-chat-text-handoff";
import { isMidTurnUser, shownNoticeText, type TranscriptItem } from "@/lib/transcript";
import { feedTurnInput, processedQueueIds } from "@/lib/chat-turn-input";
import { midTurnCandidate, queueHeadDelivered } from "@/lib/message-queue-state.mjs";
import { addChatSkill, availableChatSkills, backspaceChatSkillId, chatSkillRemovalNotice,
  prepareChatPrompt, resolveChatSkillSelection } from "@/lib/chat-skills";
import { useChatSkills } from "@/hooks/use-chat-skills";
import { LOCAL_ENV, useServers, type ServerView } from "@/lib/connection-client";
import { resolveChatEnvironment } from "@/lib/chat-environment";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { getManagedChatTurn } from "@/lib/chat-turn-manager";
import { apiTargetOf, bodylessTargetTail, decodeSessionId } from "@/lib/session-ref";
import { backfillAgentAvatars } from "@/lib/avatar-backfill";
import { useChatSlashMenu } from "@/hooks/use-chat-slash-menu";
import { chatProjectIdForChat } from "@/lib/chat-project-draft";
import { folderName } from "@/lib/project-path";
import { addFolderFromComputer, useFolders } from "@/lib/add-folder";
import { locale, t, tServer } from "@amadeus/chat-core/i18n";

interface Props {
  sessionId: number | null;
  draftId: number;
  chatProjectId?: number | null;
  initialProjectId?: number | null;
  projectComposerOnly?: boolean;
  composerPlaceholder?: string;
  onProjectChatStart?: (submission: ProjectChatHandoff, draftId: number) => boolean;
  fork?: ChatForkSeed;
  sessions: ChatSession[];
  projects: Project[];
  onSessionCreated: (row: ChatSession, source?: { sessionId: number | null; draftId: number }) => void;
  onTranscriptAttachmentIdsChanged: (sessionId: number, ids: ReadonlySet<string>) => void;
  onSessionsChanged: () => void;
  onForkEdit: (parentSessionId: number, items: TranscriptItem[], prompt: string, attachments: AttachmentMetadata[], skillIds: string[]) => void;
  onForkBranch: (parentSessionId: number, items: TranscriptItem[]) => void;
  onResultContinue?: (parentSessionId: number, text: string) => void;
  onOpenReview?: (route: ReviewRoute) => void;
  onForkAutoSendStarted: (draftId: number) => boolean;
  openSettings: (section?: SettingsSection) => void;
  rightPanelOpen: boolean;
  onOpenRightPanel: () => void;
  onOpenCustomize: () => void;
  onChatProjectChange?: (sessionId: number | null, draftId: number, chatProjectId: number | null) => void;
  onNewChat?: () => void;
  paneFocused?: boolean;
  voiceControlsEnabled?: boolean;
  transferFrozen?: boolean;
  onWorkdirChange?: (workdir: string | null) => void;
  chatProjects?: ChatProject[];
  quickChatSubmission?: (QuickChatSubmission & { chatProjectId?: number; projectId?: number | null; attachments?: AttachmentMetadata[] }) | null;
  onQuickChatSubmissionConsumed?: (submissionId: number) => void;
  // Opens a source of a chat project in that project's sources panel (a context chunk's chip in the transcript).
  onOpenProjectSource?: (chatProjectId: number, sourceId: number) => void;
}

export type ProjectChatHandoff = {
  approvalMode?: ApprovalMode;
  text: string;
  target: ChatTarget;
  chatProjectId: number;
  projectId?: number | null;
  attachments?: AttachmentMetadata[];
  skillIds?: string[];
};

const AUTO_DELIVERY_RETRY_MS = 15_000;
// How long a failed compaction's notice stays under the composer.
const COMPACT_NOTICE_MS = 6_000;
const DELIVERY_ACK_RETRY_DELAYS_MS = [5_000, 15_000, 60_000] as const;
const DELIVERY_ACK_WAITING_NOTICE = t("Yardımcı bot mesajları kaydedildi, teslim onayı bekleniyor");
const MAX_AUTO_SUBAGENT_DELIVERY_CHARS = 24_000;
const DELIVERY_PROMPT_PREFIX = "Yardımcı botlardan gelen mesajlar:\n\n";
const DELIVERY_PROMPT_SUFFIX = "\n\nBunları değerlendirip kullanıcıya devam et.";
const DELIVERY_TRUNCATION_SUFFIX = "… (kısaltıldı)";

function attachmentModelName(target: ChatTarget | null): string {
  if (!target) return "";
  return target.kind === "brand" ? target.model ?? target.brand : target.agent.engine ?? target.agent.name;
}

function deleteAttachmentIds(ids: string[], referencedIds: ReadonlySet<string>): void {
  void deleteUnboundOrQueueAttachments(ids, referencedIds, {
    deleteUnbound: deleteAttachment,
    queueRelease: (releaseIds) => apiJson("backend", "POST", "/chat/attachments/release-queue", { ids: releaseIds }),
    onError: (id, error) => console.warn(`Bekleyen ek temizlenemedi (${id}):`, error),
  });
}

function deletePendingAttachments(items: AttachmentStateItem[], referencedIds: ReadonlySet<string>): void {
  deleteAttachmentIds(items.flatMap((item) => item.metadata ? [item.metadata.id] : []), referencedIds);
}

export const COMPOSER_CLASSES = {
  promptInput: "composer-glass relative z-10 [&_[data-slot=input-group]]:min-h-[100px] [&_[data-slot=input-group]]:rounded-[22px] [&_[data-slot=input-group]]:border [&_[data-slot=input-group]]:border-panel-border [&_[data-slot=input-group]]:bg-composer-surface [&_[data-slot=input-group]]:shadow-none [&_[data-slot=input-group]]:has-disabled:opacity-100 [&_[data-slot=input-group]]:has-disabled:border-panel-border dark:[&_[data-slot=input-group]]:has-disabled:border-panel-border [&_[data-slot=input-group]]:has-disabled:bg-composer-surface dark:[&_[data-slot=input-group]]:has-disabled:bg-composer-surface",
  textarea: "min-h-[58px] resize-none px-4 pt-3 text-sm text-foreground placeholder:text-text-dim",
  footer: "px-3 pb-2",
  button: "flex size-9 shrink-0 items-center justify-center rounded-full bg-foreground text-composer-ink disabled:opacity-40",
} as const;

type ComposerTheme = "dark" | "light";

function resolveComposerTheme(): ComposerTheme {
  let current: HTMLElement | null = document.documentElement;
  while (current) {
    if (current.dataset.theme === "dark" || current.classList.contains("dark")) return "dark";
    if (current.dataset.theme === "light" || current.classList.contains("light")) return "light";
    current = current.parentElement;
  }
  const colorScheme = window.getComputedStyle(document.documentElement).colorScheme;
  if (colorScheme.includes("light") && !colorScheme.includes("dark")) return "light";
  if (colorScheme.includes("dark")) return "dark";
  return typeof window.matchMedia === "undefined" || window.matchMedia("(prefers-color-scheme: dark)").matches
    ? "dark" : "light";
}

function useComposerTheme(): ComposerTheme {
  const [theme, setTheme] = useState<ComposerTheme>(() =>
    typeof document === "undefined" ? "dark" : resolveComposerTheme(),
  );

  useEffect(() => {
    const updateTheme = () => setTheme(resolveComposerTheme());
    const observer = new MutationObserver(updateTheme);
    const colorScheme = window.matchMedia("(prefers-color-scheme: dark)");
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["class", "data-theme"],
      subtree: true,
    });
    colorScheme.addEventListener("change", updateTheme);
    updateTheme();
    return () => {
      observer.disconnect();
      colorScheme.removeEventListener("change", updateTheme);
    };
  }, []);

  return theme;
}

export function ComposerEffects({ children, turnActive, turnStopping = false, liveVoiceActive = false,
  liveVoiceLevel = 0 }: {
  children: ReactNode;
  turnActive: boolean;
  turnStopping?: boolean;
  liveVoiceActive?: boolean;
  liveVoiceLevel?: number | (() => number);
}) {
  const theme = useComposerTheme();
  const borderActive = composerBorderBeamActive({ turnActive, turnStopping, liveVoiceActive });

  return <VoiceBeam active={liveVoiceActive} colorVariant="mono" theme={theme} level={liveVoiceLevel}
    idle={0} borderRadius={22} className="relative z-10 [&_form]:!z-0">
    <ComposerBeam active={borderActive}>{children}</ComposerBeam>
  </VoiceBeam>;
}

interface SubagentDeliveryBatch {
  messages: ChatPendingRoomMessage[];
  prompt: string;
  seq: number;
}

type DeliveryAckIdentity = { cli_session_id: string; seq: number }
  | { session_id: string; seq: number };

interface PendingDeliveryAck {
  roomKey: string;
  seq: number;
  identity: DeliveryAckIdentity | null;
  retryIndex: number;
  retryOnPoll: boolean;
  inFlight: boolean;
  failed: boolean;
}

interface PendingSendAttachmentReservation {
  items: AttachmentStateItem[];
  retainedIds: ReadonlySet<string>;
}

function releaseTemporaryDraftAttachments(items: AttachmentStateItem[], retainedIds: ReadonlySet<string>): void {
  void queueAbandonedDraftAttachments(items, retainedIds, {
    queueRelease: (ids) => apiJson("backend", "POST", "/chat/attachments/release-queue", { ids }),
    onError: (id, error) => console.warn(`Taslak eki serbest bırakılamadı (${id}):`, error),
  });
}

function reservePendingAttachments(
  reservations: Map<string, PendingSendAttachmentReservation>, scope: string,
  items: AttachmentStateItem[], retainedIds: ReadonlySet<string>,
): PendingSendAttachmentReservation {
  const previous = reservations.get(scope);
  const byId = new Map((previous?.items ?? []).map((item) => [item.id, item]));
  for (const item of items) byId.set(item.id, item);
  const reservation = {
    items: [...byId.values()],
    retainedIds: previous?.retainedIds ?? new Set(retainedIds),
  };
  if (reservation.items.length > 0) reservations.set(scope, reservation);
  return reservation;
}

function completePendingAttachments(
  reservations: Map<string, PendingSendAttachmentReservation>,
  reservation: PendingSendAttachmentReservation, sentIds: string[],
): void {
  const scope = [...reservations].find(([, candidate]) => candidate === reservation)?.[0];
  if (!scope) return;
  const completed = reservations.get(scope);
  reservations.delete(scope);
  if (!completed) return;
  const retainedIds = new Set([...completed.retainedIds, ...sentIds]);
  releaseTemporaryDraftAttachments(completed.items, retainedIds);
}

function truncateDeliveryContent(content: string, maxChars: number): string {
  if (content.length <= maxChars) return content;
  if (maxChars <= DELIVERY_TRUNCATION_SUFFIX.length) return DELIVERY_TRUNCATION_SUFFIX.slice(0, maxChars);
  let prefix = content.slice(0, maxChars - DELIVERY_TRUNCATION_SUFFIX.length);
  const lastCodeUnit = prefix.charCodeAt(prefix.length - 1);
  if (lastCodeUnit >= 0xD800 && lastCodeUnit <= 0xDBFF) prefix = prefix.slice(0, -1);
  return `${prefix}${DELIVERY_TRUNCATION_SUFFIX}`;
}

function buildSubagentDeliveryBatch(pending: ChatPendingRoomMessage[]): SubagentDeliveryBatch {
  const selected: ChatPendingRoomMessage[] = [];
  const lines: string[] = [];
  const ordered = [...pending].sort((left, right) => left.seq - right.seq);
  let usedChars = DELIVERY_PROMPT_PREFIX.length + DELIVERY_PROMPT_SUFFIX.length;

  for (const message of ordered) {
    const label = `[${message.agent_id}] `;
    const line = `${label}${message.content}`;
    const separatorChars = lines.length > 0 ? 1 : 0;
    const remainingChars = MAX_AUTO_SUBAGENT_DELIVERY_CHARS - usedChars - separatorChars;
    if (line.length > remainingChars && selected.length > 0) break;

    if (line.length > remainingChars) {
      const content = truncateDeliveryContent(message.content, remainingChars - label.length);
      selected.push({ ...message, content, truncated: true });
      lines.push(`${label}${content}`);
      break;
    }

    selected.push(message);
    lines.push(line);
    usedChars += separatorChars + line.length;
  }

  const seq = selected.at(-1)?.seq ?? 0;
  const prompt = selected.length > 0
    ? `${DELIVERY_PROMPT_PREFIX}${lines.join("\n")}${DELIVERY_PROMPT_SUFFIX}` : "";
  return { messages: selected, prompt, seq };
}

const NO_SKILLS: DashboardSkill[] = [];
const NO_PROJECTS: Project[] = [];

// Where a chat runs: this Mac, or one of the saved servers. A server whose
// sign-in lapsed is listed but cannot be picked; its row leads to the sign-in.
export interface EnvironmentChip {
  value: string;
  // The chat has started (its first answer may still be coming): it stays where it is.
  locked?: boolean;
  servers: ServerView[];
  onChange: (env: string) => void;
  onSignIn: () => void;
}

// The reason stays readable under the short notice (one clipped line, all of it on hover): a bare
// "could not be saved" once hid the cause of a live failure. `error` is already a safe summary (describeError),
// never a raw response body.
export function PersistErrorNotice({ error }: { error: string }) {
  const shown = shownNoticeText(error);
  return <div role="status" className="mb-2 text-xs text-text-dim">
    <p>{t("Sohbet kaydedilemedi")}</p>
    <p data-persist-error="" className="mt-0.5 truncate text-[11px] leading-[14px]" title={shown}>{shown}</p>
  </div>;
}

export function ContextBar({ project, projects, adhocWorkdir, branch, locked, missingProject, onProject, environment }: {
  project: Project | null; projects: Project[]; branch: string | null;
  adhocWorkdir: string | null; locked: boolean; missingProject: boolean;
  onProject: (project: Project | null) => void;
  environment?: EnvironmentChip;
}) {
  const current = environment?.servers.find((server) => server.id === environment.value);
  const environmentName = environment && environment.value !== LOCAL_ENV ? current?.name ?? t("Sunucu") : t("Yerel");
  const choices = environment?.servers ?? [];
  const projectName = missingProject ? t("Proje silinmiş") : project?.name ?? (locked && adhocWorkdir
    ? folderName(adhocWorkdir) : null);
  const [folderError, setFolderError] = useState<string | null>(null);
  const choose = (option: Project | null) => { setFolderError(null); onProject(option); };
  const addFolder = async () => {
    setFolderError(null);
    try {
      const added = await addFolderFromComputer(projects);
      if (added) onProject(added);
    } catch (reason) { setFolderError(reason instanceof Error ? reason.message : t("Klasör eklenemedi.")); }
  };
  return <>
  {folderError && <p role="alert" className="mx-5 mb-2 text-xs text-error">{folderError}</p>}
  <div className="composer-context-glass relative z-0 mx-5 -mb-3 flex h-11 items-start gap-4 rounded-t-xl bg-surface-raised px-4 pt-2.5 text-xs">
    <DropdownMenu>
      <DropdownMenuTrigger disabled={locked} className={`flex items-center gap-2 ${projectName && !missingProject ? "text-foreground" : "text-text-dim"}`}>
        <ContextProjectIcon />{projectName ?? t("Klasör seç")}{!locked && <ChevronDownIcon size={12} />}
      </DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuItem onSelect={() => choose(null)}>{t("Klasörsüz")}</DropdownMenuItem>
        {projects.map((option) => <DropdownMenuItem key={option.id} onSelect={() => choose(option)}>{option.name}</DropdownMenuItem>)}
        {/* A server's chats work in the server's folders. */}
        {(!environment || environment.value === LOCAL_ENV)
          && <DropdownMenuItem onSelect={() => { void addFolder(); }}>{t("Bilgisayardan klasör seç")}</DropdownMenuItem>}
      </DropdownMenuContent>
    </DropdownMenu>
    {environment && (choices.length > 0 || environment.value !== LOCAL_ENV)
      ? <DropdownMenu>
        <DropdownMenuTrigger disabled={locked || environment.locked} aria-label={t("Ortam")} data-environment={environment.value}
          className="flex items-center gap-2 text-muted-foreground">
          <ContextLocalIcon />{environmentName}{!(locked || environment.locked) && <ChevronDownIcon size={12} />}
        </DropdownMenuTrigger>
        <DropdownMenuContent>
          <DropdownMenuItem onSelect={() => environment.onChange(LOCAL_ENV)}>{t("Bu bilgisayar")}</DropdownMenuItem>
          {choices.map((server) => server.signed_in
            ? <DropdownMenuItem key={server.id} onSelect={() => environment.onChange(server.id)}>{server.name}</DropdownMenuItem>
            : <DropdownMenuItem key={server.id} onSelect={() => environment.onSignIn()}>
              {t("{serverName} — giriş yap", { serverName: server.name })}</DropdownMenuItem>)}
        </DropdownMenuContent>
      </DropdownMenu>
      : <span className="flex items-center gap-2 text-muted-foreground"><ContextLocalIcon />{t("Yerel")}</span>}
    {branch && <span className="flex min-w-0 items-center gap-2 text-muted-foreground"><ContextBranchIcon />
      <span className="truncate">{branch}</span></span>}
  </div>
  </>;
}

// What stops a new chat for want of an account, or null. Quiet until the accounts are known.
export function composerAccountHint(target: ChatTarget | null, catalog: Pick<ReturnType<typeof useModelPickerCatalog>, "providers" | "accounts" | "loaded" | "accountsLoaded">, remote = false): string | null {
  if (!catalog.loaded || !catalog.accountsLoaded) return null;
  if (!catalog.accounts.some((account) => account.active)) return remote ? t("Bu sunucuda bağlı bir hesap yok.") : t("Botların yanıt verebilmesi için bir hesap bağla.");
  if (target?.kind === "brand" && !isTargetAvailable(target, catalog.providers, catalog.accounts)) return t("Seçili modelin hesabı bağlı değil. Başka bir model seç ya da hesabını bağla.");
  return null;
}

function Composer({ env, permissionPreset, onPermissionPreset, permissionPresetError, planAvailable, text, onTextChange, sending, stopping, saving, canSend, canQueue, target, agents, catalog, locked, scopeKey,
  placeholder = t("İstediğini yaptır"),
  attachments, attachmentsReady, attachmentWarnings, attachmentsRefused = null, capabilityChecking, gatewayWaiting, onAddFiles, onRemoveAttachment,
  liveVoiceEnabled, liveVoice, liveVoiceMode, paneFocused = true, voiceControlsEnabled = true, onTarget, openSettings, onSend, onQueue, onStop,
  slashEnabled, skills, selectedSkills, selectedSkillIds, onSkillSelect, onSkillRemove,
  chatProjects, chatProjectId, onChatProjectSelect, onNewChat, refreshSkillsIfStale, skillRemovalNotice, onDictationBusyChange, modelPickerRequest, onOpenModelPicker, contextReport, compacting, compact, compactNotice }: {
  env: string;
  contextReport?: ContextReport;
  compacting?: boolean;
  compact?: ContextCompactControl;
  compactNotice?: string | null;
  modelPickerRequest: number;
  onOpenModelPicker: () => void;
  paneFocused?: boolean;
  voiceControlsEnabled?: boolean;
  onDictationBusyChange?: (busy: boolean) => void;
  permissionPreset: PermissionPreset; onPermissionPreset: (preset: PermissionPreset) => void; permissionPresetError: string | null;
  planAvailable: boolean;
  text: string; onTextChange: (text: string) => void; sending: boolean; stopping: boolean; saving: boolean; canSend: boolean; canQueue: boolean;
  target: ChatTarget | null; agents: Agent[]; catalog: ReturnType<typeof useModelPickerCatalog>; locked: boolean; scopeKey: string;
  placeholder?: string;
  attachments: AttachmentStateItem[]; attachmentsReady: boolean; attachmentWarnings: string[]; capabilityChecking: boolean; gatewayWaiting: boolean;
  // Why the target takes no attachments at all (its capabilities say none), or null: the add button stays, dimmed.
  attachmentsRefused?: string | null;
  onAddFiles: (files: File[]) => void; onRemoveAttachment: (id: string) => void;
  liveVoiceEnabled: boolean; liveVoice: LiveVoiceController; liveVoiceMode: LiveVoiceComposerMode;
  onTarget: (target: ChatTarget) => void; openSettings: (section?: SettingsSection) => void;
  onSend: (text: string, skillIds: string[]) => void; onQueue: (text: string, skillIds: string[]) => void; onStop: () => void;
  slashEnabled: boolean; skills: DashboardSkill[]; selectedSkills: DashboardSkill[]; selectedSkillIds: string[];
  onSkillSelect: (skill: DashboardSkill) => void; onSkillRemove: (skillId: string) => void;
  refreshSkillsIfStale: () => void; skillRemovalNotice: string | null;
  chatProjects: ChatProject[]; chatProjectId?: number | null;
  onChatProjectSelect?: (projectId: number | null) => void; onNewChat?: () => void;
}) {
  const dictationGuard = useDictationComposerGuard();
  const dictationStateChanged = useCallback((pending: boolean, active: boolean, finishing: boolean) => {
    dictationGuard.update(pending, active, finishing);
    onDictationBusyChange?.(pending || active || finishing);
  }, [dictationGuard.update, onDictationBusyChange]);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  // The indicator's trigger leaves the DOM while compacting; focus goes back to where the user types.
  const composerCompact = compact && { ...compact, returnFocus: () => textareaRef.current?.focus() };
  const dragDepthRef = useRef(0);
  const [draggingFiles, setDraggingFiles] = useState(false);
  const [approvalPickerRequest, setApprovalPickerRequest] = useState(0);
  const messageCanSend = canSend && attachmentsReady;
  const accountHint = locked ? null : composerAccountHint(target, catalog, env !== LOCAL_ENV);
  const messageCanQueue = canQueue && attachmentsReady;
  const canSendRef = useRef(canSend);
  canSendRef.current = messageCanSend;
  const canQueueRef = useRef(canQueue);
  canQueueRef.current = messageCanQueue;
  const onSendRef = useRef(onSend);
  onSendRef.current = onSend;
  const onQueueRef = useRef(onQueue);
  onQueueRef.current = onQueue;
  const canUseDictation = voiceControlsEnabled && paneFocused && canUseChatDictation(messageCanSend, messageCanQueue);
  const liveVoiceActive = liveVoiceMode === "active";
  const liveVoiceStarting = liveVoiceMode === "starting";
  const canAddFiles = !liveVoiceActive && !liveVoiceStarting && !attachmentsRefused;
  const slashMenu = useChatSlashMenu({ text, enabled: slashEnabled, readOnly: dictationGuard.blocked,
    locked, target, catalog, skills, selectedSkillIds, chatProjects, chatProjectId,
    onTextChange, onTarget, onSkillSelect, onProjectSelect: onChatProjectSelect, onNewChat,
    refreshSkillsIfStale,
    onAttach: canAddFiles ? () => fileInputRef.current?.click() : undefined,
    onOpenApprovalPicker: () => setApprovalPickerRequest((request) => request + 1),
    onOpenModelPicker });
  const selectedSkillIdsRef = useRef(selectedSkillIds);
  selectedSkillIdsRef.current = selectedSkillIds;
  const hasFileTransfer = (event: DragEvent<HTMLFormElement>) => Array.from(event.dataTransfer.types).includes("Files");
  const acceptFiles = (files: File[]) => { if (files.length > 0 && canAddFiles) onAddFiles(files); };
  const onFileChange = (event: ChangeEvent<HTMLInputElement>) => {
    acceptFiles(Array.from(event.currentTarget.files ?? []));
    event.currentTarget.value = "";
  };
  const onPaste = (event: ClipboardEvent<HTMLTextAreaElement>) => {
    if (!canAddFiles) return;
    const files = Array.from(event.clipboardData.items)
      .filter((item) => item.kind === "file")
      .map((item) => item.getAsFile())
      .filter((file): file is File => file !== null);
    if (files.length > 0) {
      event.preventDefault();
      acceptFiles(files);
    }
  };
  return <>
  {(liveVoiceActive || liveVoiceStarting) && <LiveVoiceOrb level={liveVoiceStarting ? 0 : liveVoice.speaking
    ? liveVoice.levels.speech : liveVoice.levels.mic} speaking={!liveVoiceStarting && liveVoice.speaking}
    userSpeaking={!liveVoiceStarting && liveVoice.userSpeaking} />}
  {/* The menu lives OUTSIDE ComposerEffects: ComposerBeam's frame is overflow:hidden and
      clipped the menu above the composer, so typing "/" showed nothing. */}
  <div className="relative w-full">
  {slashMenu.open && <SlashMenu groups={slashMenu.groups} activeIndex={slashMenu.activeIndex}
    onActiveChange={slashMenu.onActiveChange} onChoose={slashMenu.onChoose}
    submenuTitle={slashMenu.submenuTitle} onBack={slashMenu.back} />}
  <ComposerEffects turnActive={sending} turnStopping={stopping} liveVoiceActive={liveVoiceActive}
    liveVoiceLevel={() => liveVoiceMode === "active"
      ? liveVoice.speaking ? liveVoice.levels.speech : liveVoice.levels.mic : 0}>
  <div className="relative w-full">
  <PromptInput disableFileDrop onDragEnter={(event) => {
    if (!canAddFiles || !hasFileTransfer(event)) return;
    event.preventDefault();
    dragDepthRef.current += 1;
    setDraggingFiles(true);
  }} onDragOver={(event) => {
    if (!canAddFiles || !hasFileTransfer(event)) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "copy";
  }} onDragLeave={(event) => {
    if (!hasFileTransfer(event)) return;
    event.preventDefault();
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
    if (dragDepthRef.current === 0) setDraggingFiles(false);
  }} onDrop={(event) => {
    if (!hasFileTransfer(event)) return;
    event.preventDefault();
    dragDepthRef.current = 0;
    setDraggingFiles(false);
    acceptFiles(Array.from(event.dataTransfer.files));
  }} onSubmit={({ text: submitted }) => {
    if (!dictationGuard.canSubmit() || !attachmentsReady) return;
    if (!submitted.trim()) return;
    const skillIds = selectedSkillIdsRef.current;
    if (messageCanQueue) { onQueue(submitted, skillIds); return; }
    if (messageCanSend) onSend(submitted, skillIds);
  }} className={COMPOSER_CLASSES.promptInput}>
    <input ref={fileInputRef} aria-label={t("Eklenecek dosyalar")} className="hidden" type="file" multiple
      accept=".png,.jpg,.jpeg,.webp,.gif,.pdf,.md,.txt,.json,.yaml,.yml,.toml,.csv,.go,.ts,.tsx,.js,.jsx,.mjs,.cjs,.py,.rs,.swift,.dart,.java,.kt,.c,.h,.cc,.cpp,.hpp,.sh,.sql,.html,.htm,.css,.xml,.svg,.ini,.conf,.log,.env,.env.example,.env.local,.properties,.gradle,.makefile,.dockerfile,Dockerfile,Makefile"
      disabled={!canAddFiles} onChange={onFileChange} />
    <PromptInputBody>
      <ComposerAttachmentStrip items={attachments} onRemove={onRemoveAttachment} />
      {selectedSkills.length > 0 && <div className="flex w-full flex-wrap items-center gap-2 px-4 pt-2">
        {selectedSkills.map((skill) => <span key={skill.id} data-chat-skill-chip="" className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-full border border-success/30 bg-success/10 px-2 text-[12px] text-success">
          <WandSparkles aria-hidden="true" className="size-3.5 shrink-0" />
          <span className="truncate font-mono">{skill.name}</span>
          <button type="button" aria-label={t("{skillName} becerisini kaldır", { skillName: skill.name })} onClick={() => onSkillRemove(skill.id)}
            className="flex size-4 shrink-0 items-center justify-center rounded-full text-success/80 hover:bg-success/15 hover:text-success">
            <X aria-hidden="true" className="size-3" />
          </button>
        </span>)}
      </div>}
      <PromptInputTextarea ref={textareaRef} value={text} readOnly={dictationGuard.blocked}
        aria-controls={slashMenu.open ? "slash-menu-list" : undefined}
        aria-activedescendant={slashMenu.activeDescendant}
        aria-autocomplete={slashMenu.open ? "list" : undefined}
        onChange={(event) => slashMenu.updateText(event.target.value)}
        onPaste={onPaste}
        onKeyDown={(event) => {
          if (dictationGuard.preventEnter(event)) return;
          slashMenu.onKeyDown(event);
          if (event.defaultPrevented) return;
          const skillToRemove = event.key === "Backspace"
            ? backspaceChatSkillId(text, selectedSkillIdsRef.current) : null;
          if (skillToRemove) {
            event.preventDefault();
            onSkillRemove(skillToRemove);
            return;
          }
          if (!messageCanSend && !messageCanQueue && event.key === "Enter" && !event.shiftKey) event.preventDefault();
        }}
        placeholder={placeholder} className={COMPOSER_CLASSES.textarea} />
    </PromptInputBody>
  <DictationFooter enabled={voiceControlsEnabled} focused={paneFocused} text={text} onTextChange={slashMenu.updateText} disabled={!canUseDictation || liveVoiceActive || liveVoiceStarting}
      sendDisabled={!canUseDictation || !attachmentsReady || liveVoiceActive || liveVoiceStarting} scopeKey={scopeKey}
      onDictationStateChange={dictationStateChanged}
      footerClassName={COMPOSER_CLASSES.footer} onSend={(dictated) => {
        const action = resolveDictationDispatch(dictated, {
          canSend: canSendRef.current,
          canQueue: canQueueRef.current,
        });
        if (action === "queue") onQueueRef.current(dictated, selectedSkillIdsRef.current);
        if (action === "send") onSendRef.current(dictated, selectedSkillIdsRef.current);
      }}>{(microphone) => <>
      <PromptInputTools>
        {canAddFiles && <PromptInputButton aria-label={t("Ekle")} className="text-muted-foreground"
          onClick={() => fileInputRef.current?.click()}><ComposerPlusIcon /></PromptInputButton>}
        {attachmentsRefused && !liveVoiceActive && !liveVoiceStarting && <PromptInputButton aria-label={t("Ekle")}
          aria-disabled="true" data-attachments-refused="" title={attachmentsRefused}
          className="cursor-default text-muted-foreground opacity-40 hover:bg-transparent"><ComposerPlusIcon /></PromptInputButton>}
        <PermissionPresetPicker value={permissionPreset} onChange={onPermissionPreset} planAvailable={planAvailable}
          openPickerRequest={approvalPickerRequest} />
        {permissionPresetError && <span role="alert" className="text-xs text-destructive">{permissionPresetError}</span>}
      </PromptInputTools>
      <PromptInputTools className="shrink-0">
        <ComposerContextIndicator report={contextReport} compacting={compacting} compact={composerCompact} />
        <ModelPicker agents={agents} catalog={catalog} value={target} disabled={locked} env={env}
          onChange={onTarget} onOpenSettings={() => openSettings("accounts")} openPickerRequest={modelPickerRequest} />
        {liveVoiceActive ? <>
          <button type="button" aria-label={liveVoice.readReplies ? t("Yanıtları sesli oku") : t("Yanıtları sessize al")}
            aria-pressed={liveVoice.readReplies} disabled={liveVoice.stopping} onClick={() => { void liveVoice.toggleReadReplies(); }}
            className="flex size-9 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground">
            {liveVoice.readReplies ? <Volume2 aria-hidden="true" size={17} strokeWidth={1.5} />
              : <VolumeX aria-hidden="true" size={17} strokeWidth={1.5} />}
          </button>
          <button type="button" aria-label={liveVoice.muted ? t("Mikrofonu aç") : t("Mikrofonu sustur")}
            aria-pressed={!liveVoice.muted} disabled={liveVoice.stopping} onClick={() => { void liveVoice.toggleMicrophone(); }}
            className="flex size-9 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground">
            {liveVoice.muted ? <MicOff aria-hidden="true" size={17} strokeWidth={1.5} />
              : <Mic aria-hidden="true" size={17} strokeWidth={1.5} />}
          </button>
          <button type="button" aria-label={liveVoice.stopping ? t("Canlı sohbet bitiriliyor") : t("Canlı sohbeti bitir")}
            disabled={liveVoice.stopping} onClick={() => { void liveVoice.stop(); }}
            className={COMPOSER_CLASSES.button}><X aria-hidden="true" size={18} strokeWidth={1.5} /></button>
        </> : liveVoiceStarting ? <button type="button"
          aria-label={liveVoice.stopping ? t("Canlı sohbet bitiriliyor") : t("Canlı sesli sohbeti iptal et")}
          disabled={liveVoice.stopping} onClick={() => { void liveVoice.stop(); }}
          className={COMPOSER_CLASSES.button}><X aria-hidden="true" size={18} strokeWidth={1.5} /></button> : <>
          {microphone}
          {sending ? saving ? <div className="flex items-center gap-2">
            <button type="button" disabled aria-label={t("Kaydediliyor")}
              className="rounded-lg bg-foreground px-3 py-2 text-xs text-composer-ink opacity-40">{t("Kaydediliyor…")}</button>
            {!text.trim() && attachments.length === 0 && liveVoiceEnabled && target && <button type="button" aria-label={t("Canlı sesli sohbeti başlat")}
              onClick={() => { void liveVoice.start(); }} disabled={dictationGuard.blocked}
              className={COMPOSER_CLASSES.button}><VoiceWaveIcon /></button>}
          </div>
            : <div className="flex items-center gap-2">
              <button type="button" aria-label={stopping ? t("Durduruluyor") : t("Durdur")}
                onClick={onStop} disabled={stopping}
                className={COMPOSER_CLASSES.button}><span className="size-3 rounded-[2px] bg-composer-ink" /></button>
              {text.trim() && canQueue && <button type="button" disabled={!messageCanQueue} onClick={() => onQueue(text, selectedSkillIdsRef.current)}
                className="flex h-8 items-center gap-1.5 rounded-lg border border-panel-border px-3 text-[12px] text-muted-foreground hover:text-foreground">
                <ArrowUpIcon size={13} />{t("Sıraya ekle")}
              </button>}
              {!text.trim() && attachments.length === 0 && liveVoiceEnabled && target && <button type="button" aria-label={t("Canlı sesli sohbeti başlat")}
                onClick={() => { void liveVoice.start(); }} disabled={dictationGuard.blocked}
                className={COMPOSER_CLASSES.button}><VoiceWaveIcon /></button>}
            </div>
            : text.trim() ? <button type="submit" aria-label={t("Gönder")} disabled={!messageCanSend}
              className={COMPOSER_CLASSES.button}><ArrowUpIcon /></button>
              : attachments.length === 0 && liveVoiceEnabled && target && <button type="button" aria-label={t("Canlı sesli sohbeti başlat")}
                onClick={() => { void liveVoice.start(); }} disabled={dictationGuard.blocked || (!messageCanSend && !messageCanQueue)}
                className={COMPOSER_CLASSES.button}><VoiceWaveIcon /></button>}
        </>}
      </PromptInputTools>
    </>}</DictationFooter>
    {draggingFiles && <div aria-hidden="true"
      className="pointer-events-none absolute inset-[1px] z-20 flex flex-col items-center justify-center rounded-[21px] border-2 border-dashed border-border-strong bg-composer-surface/95 text-center">
      <span className="text-sm font-medium text-foreground">{t("Dosyaları buraya bırak")}</span>
      <span className="mt-1 text-xs text-muted-foreground">{t("Görsel, PDF, metin ve kod · en fazla 10 dosya, her biri 20 MB")}</span>
    </div>}
  </PromptInput>
  </div>
  </ComposerEffects>
  </div>
  {/* Without this the send button is only grey, and a new person has nothing to go by. */}
  {accountHint && <p role="status" data-account-hint="" className="mx-4 mt-2 text-xs text-text-dim">{accountHint}
    {/* The settings are this computer's; a server's accounts are connected there. */}
    {env === LOCAL_ENV && <>{" "}<button type="button" className="text-foreground underline underline-offset-2" onClick={() => openSettings("accounts")}>{t("Hesap bağla")}</button></>}</p>}
  <ChatSkillRemovalNotice message={skillRemovalNotice} />
  {/* Always in the DOM: screen readers announce a live region's change, not a region that appears with its text. */}
  <p role="status" data-compact-notice="" className={`mx-4 text-xs text-text-dim${compactNotice ? " mt-2" : ""}`}>{compactNotice}</p>
  {liveVoice.status === "starting" && !liveVoice.stopping && <p role="status" className="mx-4 mt-2 text-center text-xs text-text-dim">
    {liveVoice.installing ? t("Dil paketi indiriliyor…") : t("Hazırlanıyor…")}
  </p>}
  {liveVoice.error && <p role="alert" className="mx-4 mt-2 text-xs text-error">{liveVoice.error}</p>}
  {liveVoice.fallback && liveVoiceActive && <p role="status" className="mx-4 mt-2 text-xs text-text-dim">
    {t("Whisper hazır değil; canlı ses Apple ile çalışıyor.")}
  </p>}
  {gatewayWaiting ? <p role="status" className="mx-4 mt-2 text-xs text-text-dim">{t("Amadeus hazırlanıyor…")}</p>
    : capabilityChecking && <p role="status" className="mx-4 mt-2 text-xs text-text-dim">{t("Ek yetenekleri denetleniyor…")}</p>}
  {attachmentWarnings.map((message, index) => <p key={`${index}:${message}`} role="alert"
    className="mx-4 mt-2 text-xs text-error">{message}</p>)}
  {liveVoice.droppedUtterances > 0 && <p role="status" className="mx-4 mt-2 text-xs text-text-dim">
    {t("Bir söz atlandı: yazıya dökme geride kaldı.")}
  </p>}
  </>;
}

export function resolvePreferredTarget(preference: StoredChatTarget | null, agents: Agent[], accounts: ReturnType<typeof useModelPickerCatalog>["accounts"]): ChatTarget | null {
  const enabled = agents.filter((agent) => !agent.disabled);
  if (preference?.kind === "brand") {
    const accountId = preference.brand === "ollama"
      ? preference.accountId ?? (preference.model
        ? accounts.find((account) => account.brand === "ollama" && account.active && account.model === preference.model)?.id
        : undefined)
      : preference.model ? preference.accountId : undefined;
    return brandTarget(preference.brand, { accountId, model: preference.model, effort: preference.effort, fast: preference.fast });
  }
  if (preference?.kind === "agent") {
    const saved = enabled.find((agent) => agent.id === preference.agentId);
    if (saved) return agentTarget(saved, preference.effort);
  }
  return enabled[0] ? { kind: "agent", agent: enabled[0] } : null;
}

function resolveSessionTarget(row: ChatSession | null, agents: Agent[]): ChatTarget | null {
  if (!row) return null;
  if (!row.agent_id) {
    if (!row.brand) return null;
    const legacy = readStoredSessionTarget(row.id);
    return brandTarget(row.brand, {
      model: row.model || legacy.model,
      accountId: row.account_id || legacy.accountId,
      effort: row.effort || legacy.effort,
      fast: row.fast ?? legacy.fast ?? false,
    });
  }
  const agent = agents.find((option) => option.id === row.agent_id);
  // A native agent's chat keeps its effort on its row (H3.6d).
  return agent ? agentTarget(agent, row.effort ?? undefined) : null;
}

function resolveForkTarget(row: ChatSession | null, agents: Agent[]): ChatTarget | null {
  return resolveSessionTarget(row, agents);
}

function pauseQueue(key: string, message?: QueuedMessage): void {
  if (message) updateMessageQueue(key, { type: "restore", message });
  updateMessageQueue(key, { type: "pause" });
}

// Centered-column side space (1000px column). The info panel only claims the right side, so the
// column keeps its centered left edge and shrinks from the right when there is not enough room.
const CHAT_CENTER_GUTTER = "max(0px, calc((100% - 1000px) / 2))";

export function ChatScreen({ sessionId, draftId, chatProjectId, initialProjectId, projectComposerOnly = false, composerPlaceholder,
  onProjectChatStart, fork, sessions, projects: listedProjects, onSessionCreated, onTranscriptAttachmentIdsChanged, onSessionsChanged,
  onForkEdit, onForkBranch, onResultContinue, onOpenReview, onForkAutoSendStarted, openSettings, rightPanelOpen, onOpenRightPanel, onOpenCustomize,
  onChatProjectChange, onNewChat, onWorkdirChange, chatProjects, paneFocused = true, transferFrozen = false, voiceControlsEnabled = true,
  quickChatSubmission, onQuickChatSubmissionConsumed, onOpenProjectSource }: Props) {
  const projects = useFolders(listedProjects);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [agentsLoading, setAgentsLoading] = useState(true);
  const [modelPickerRequest, setModelPickerRequest] = useState(0);
  const openModelPicker = useCallback(() => setModelPickerRequest((request) => request + 1), []);
  const workspaceScope = sessionId === null ? `draft:${draftId}` : `session:${sessionId}`;
  const [restoredTransfer] = useState(() => readRestoredComposerTransferSeed(workspaceScope));
  useEffect(() => {
    if (restoredTransfer) forgetRestoredComposerTransferSeed(restoredTransfer.scopeKey, restoredTransfer.scopeRevision);
  }, [restoredTransfer]);
  const [selectedSkillIds, setSelectedSkillIds] = useState<string[]>(() => readWorkspaceDraft(workspaceScope)?.skillIds ?? []);
  const [skillRemovalNotice, setSkillRemovalNotice] = useState<string | null>(null);
  const selectedSkillSnapshotsRef = useRef(new Map<string, DashboardSkill>());
  const approvalModeRef = useRef<ApprovalMode>("ask");
  const planModeRef = useRef(false);
  const planAvailableRef = useRef(false);
  const [targetPreference, setTargetPreference] = useState<StoredChatTarget | null>(() => readWorkspaceDraft(workspaceScope)?.target ?? readStoredTarget());
  const [quickChatSeed, setQuickChatSeed] = useState<QuickChatSubmission & {
    attachments?: AttachmentMetadata[]; chatProjectId?: number; projectId?: number | null;
  } | null>(() => quickChatSubmission ?? null);
  const [quickChatTarget, setQuickChatTarget] = useState<ChatTarget | null>(() => quickChatSubmission?.target ?? null);
  const quickChatSessionIdRef = useRef<number | null>(null);
  const quickChatRouteWasActiveRef = useRef(false);
  const quickChatSubmissionConsumedRef = useRef(false);
  const isQuickChatRoute = quickChatSeed !== null && (sessionId === null
    ? draftId === quickChatSeed.id : sessionId === quickChatSessionIdRef.current);
  const { list: serverList } = useServers();
  const [draftEnvs, setDraftEnvs] = useState<Record<number, string>>(() => {
    const saved = readWorkspaceDraft(workspaceScope)?.env;
    return saved ? { [draftId]: saved } : {};
  });
  const [remoteAttachNotice, setRemoteAttachNotice] = useState(false);
  // A chat's environment is fixed by where it was started; only a new chat picks one.
  // Chat projects, the project page and Quick Chat belong to this Mac, as does
  // everything that is Quick Chat's by identity (not by the hand-off prop, which is
  // consumed before a voice turn is sent).
  const env = resolveChatEnvironment({
    sessionId, forkParentId: fork ? fork.parentSessionId : null,
    startedEnv: sessionId === null ? getManagedChatTurn(`draft:${draftId}`)?.env ?? null : null,
    forceLocal: projectComposerOnly || chatProjectId != null || isQuickChatRoute,
    draftChoice: draftEnvs[draftId], defaultEnv: serverList?.default_env, servers: serverList?.servers,
  });
  const remote = env !== LOCAL_ENV;
  if (paneFocused) selectPickerEnv(env);
  const { skills: localSkills, status: chatSkillsStatus, refreshIfStale: refreshChatSkillsIfStale } = useChatSkills();
  // Skills and projects are this Mac's; a server's own are not offered yet.
  const skills = remote ? NO_SKILLS : localSkills;
  const consumeQuickChatSubmission = useCallback((submissionId: number) => {
    if (quickChatSeed?.id !== submissionId || quickChatSubmissionConsumedRef.current) return;
    quickChatSubmissionConsumedRef.current = true;
    onQuickChatSubmissionConsumed?.(submissionId);
  }, [onQuickChatSubmissionConsumed, quickChatSeed]);
  const [projectId, setProjectId] = useState<number | null>(() => initialProjectId ?? quickChatSubmission?.projectId ?? null);
  const [measuredMainWidth, setMainWidth] = useState(0);
  const workspaceWidth = useWorkspaceWidth();
  const infoGutter = useWorkspaceInfoGutter();
  const backgroundChoice = useChatBackground();
  const reducedPanelMotion = useReducedAppMotion();
  const mainWidth = workspaceWidth ?? measuredMainWidth;
  const [subagentsExpanded, setSubagentsExpanded] = useState(false);
  const [subagentsOverlayOpen, setSubagentsOverlayOpen] = useState(false);
  const [subagentsOpenAgentId, setSubagentsOpenAgentId] = useState<string | null>(null);
  const [editingMessage, setEditingMessage] = useState(false);
  const clearSubagentsOpenAgentId = useCallback(() => setSubagentsOpenAgentId(null), []);
  const onOpenSubagents = useCallback((agentId?: string) => {
    setSubagentsOpenAgentId(agentId ?? null);
    if (mainWidth < RIGHT_PANEL_BREAKPOINT) setSubagentsOverlayOpen(true);
    else { setSubagentsExpanded(true); onOpenRightPanel(); }
  }, [mainWidth, onOpenRightPanel]);
  const mainRef = useRef<HTMLElement>(null);
  const [text, setText] = useState(() => quickChatSubmission?.text ?? readWorkspaceDraft(workspaceScope)?.text ?? "");
  const workspaceSnapshotRef = useRef({ scope: workspaceScope,
    draft: { text, skillIds: selectedSkillIds, skills: [] as DashboardSkill[], projectId, target: targetPreference, env } });
  // A new route renders before the old scope's effect cleanup. Keep that
  // cleanup's last complete snapshot instead of mixing in the new route's env.
  if (workspaceSnapshotRef.current.scope === workspaceScope) {
    workspaceSnapshotRef.current.draft = { text, skillIds: selectedSkillIds,
      skills: [...selectedSkillSnapshotsRef.current.values()], projectId, target: targetPreference, env };
  }
  useEffect(() => {
    workspaceSnapshotRef.current.scope = workspaceScope;
    return () => writeWorkspaceDraft(workspaceScope, workspaceSnapshotRef.current.draft);
  }, [workspaceScope]);
  const selectedSkills = useMemo(() => selectedSkillIds.flatMap((id) => {
    const skill = skills.find((candidate) => candidate.id === id) ?? selectedSkillSnapshotsRef.current.get(id);
    return skill ? [skill] : [];
  }), [selectedSkillIds, skills]);
  useEffect(() => {
    for (const id of selectedSkillIds) {
      const skill = skills.find((candidate) => candidate.id === id);
      if (skill) selectedSkillSnapshotsRef.current.set(id, skill);
    }
  }, [selectedSkillIds, skills]);
  const reportRemovedSkillIds = useCallback((missingIds: string[]) => {
    if (missingIds.length === 0) return;
    setSelectedSkillIds((current) => current.filter((id) => !missingIds.includes(id)));
    setSkillRemovalNotice(missingIds.map((id) => {
      const name = selectedSkillSnapshotsRef.current.get(id)?.name ?? id;
      return chatSkillRemovalNotice(name);
    }).join(" "));
  }, []);
  const [restoredQuickChatAttachmentId, setRestoredQuickChatAttachmentId] = useState<number | null>(null);
  const queueKey = messageQueueKey(sessionId, draftId);
  const queueState = useMessageQueue(queueKey);
  const attachmentScopeKey = sessionId === null ? `draft:${draftId}` : `session:${sessionId}`;
  const transcriptAttachmentIdsRef = useRef<ReadonlySet<string>>(new Set());
  const getTranscriptAttachmentIds = useCallback(() => transcriptAttachmentIdsRef.current, []);
  const attachmentDraft = useAttachments(attachmentScopeKey, getTranscriptAttachmentIds, { retainOnScopeChange: true });
  const attachmentScopeRef = useRef(attachmentScopeKey);
  attachmentScopeRef.current = attachmentScopeKey;
  const pendingSendAttachmentsRef = useRef(new Map<string, PendingSendAttachmentReservation>());
  useEffect(() => () => {
    for (const [scope, reservation] of pendingSendAttachmentsRef.current) {
      if (getManagedChatTurn(scope)?.sending) continue;
      if (scope.startsWith("draft:")) {
        releaseTemporaryDraftAttachments(reservation.items, reservation.retainedIds);
      } else {
        deletePendingAttachments(reservation.items, transcriptAttachmentIdsRef.current);
      }
    }
    for (const scope of pendingSendAttachmentsRef.current.keys()) {
      if (!getManagedChatTurn(scope)?.sending) pendingSendAttachmentsRef.current.delete(scope);
    }
  }, []);
  const [attachmentCapabilityState, setAttachmentCapabilityState] = useState<{
    targetKey: string; value: AttachmentCapabilities;
  } | null>(null);
  const [attachmentCapabilityError, setAttachmentCapabilityError] = useState<string | null>(null);
  const [attachmentCapabilityWaiting, setAttachmentCapabilityWaiting] = useState(false);
  const queueKeyRef = useRef(queueKey);
  queueKeyRef.current = queueKey;
  const aliveRef = useRef(true);
  const pumpClaimReleasesRef = useRef(new Map<string, () => void>());
  const stoppedQueueKeyRef = useRef<string | null>(null);
  const autoDeliveryCountsRef = useRef(new Map<string, number>());
  const attemptedDeliverySeqRef = useRef(new Map<string, number>());
  const awaitingDeliveryAckSeqRef = useRef(new Map<string, number>());
  const pendingDeliveryAcksRef = useRef(new Map<string, PendingDeliveryAck>());
  const deliveryAckRetryTimersRef = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  const failedAutoDeliveryAttemptsRef = useRef(new Map<string, number>());
  const pausedAutoDeliveryRef = useRef(new Set<string>());
  const autoDeliveryRetryAtRef = useRef(new Map<string, number>());
  const autoDeliveryRetryRoomRef = useRef<string | null>(null);
  const autoDeliveryRetryTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const autoDeliveryInFlightRef = useRef(false);
  const autoDeliveryAttemptRef = useRef(0);
  const stoppedDeliveryAttemptRef = useRef(0);
  const [deliveryCountRevision, setDeliveryCountRevision] = useState(0);
  const [deliveryAckRevision, setDeliveryAckRevision] = useState(0);
  const editVersionRef = useRef(0);
  const forkStartEditVersionRef = useRef<{ draftId: number; version: number } | null>(null);
  const conversationVersionRef = useRef(0);
  const [voiceScopeVersion, setVoiceScopeVersion] = useState(0);
  const liveReplyTrackingRef = useRef<ReturnType<typeof beginLiveVoiceReplyTracking> | null>(null);
  const selectionRef = useRef({ sessionId, draftId });
  const forkParent = fork ? sessions.find((session) => session.id === fork.parentSessionId) ?? null : null;
  const [remoteResultProject, setRemoteResultProject] = useState<{ key: string; project: Project | null } | null>(null);
  const [remoteResultProjectError, setRemoteResultProjectError] = useState<string | null>(null);
  const resultProjectKey = fork?.resultDraft && remote ? `${env}:${fork.parentSessionId}` : null;
  useEffect(() => {
    if (!resultProjectKey || !fork) return;
    let live = true;
    setRemoteResultProject(null); setRemoteResultProjectError(null);
    void Promise.all([apiJson<ChatSession[]>("backend", "GET", "/chat/sessions", ...bodylessTargetTail(env)), apiJson<Project[]>("backend", "GET", "/projects", ...bodylessTargetTail(env))]).then(([rows, projects]) => {
      const parent = rows.find((row) => row.id === decodeSessionId(fork.parentSessionId).id);
      if (!parent) throw new Error(t("Sonuç sohbeti bulunamadı"));
      const project = parent.project_id == null ? null : projects.find((item) => item.id === parent.project_id);
      if (parent.project_id != null && !project) throw new Error(t("Sonuç projesi bulunamadı"));
      if (live) setRemoteResultProject({ key: resultProjectKey, project: project ?? null });
    }).catch(() => { if (live) { setRemoteResultProject(null); setRemoteResultProjectError(t("Sonuç sohbetinin sunucu ve proje bilgisi doğrulanamadı. Girişinizi ve projenin varlığını kontrol edin.")); } });
    return () => { live = false; };
  }, [env, fork, resultProjectKey]);
  const forkTarget = useMemo(() => resolveForkTarget(forkParent, agents), [agents, forkParent]);
  const handleSessionCreated = useCallback((row: ChatSession) => {
    if (sessionId === null) {
      if (quickChatSeed?.id === draftId) quickChatSessionIdRef.current = row.id;
      moveMessageQueue(messageQueueKey(null, draftId), messageQueueKey(row.id, 0));
      attachmentDraft.adoptScope(`session:${row.id}`);
      const draftScope = `draft:${draftId}`;
      const reservation = pendingSendAttachmentsRef.current.get(draftScope);
      if (reservation) {
        pendingSendAttachmentsRef.current.delete(draftScope);
        pendingSendAttachmentsRef.current.set(`session:${row.id}`, reservation);
      }
    }
    onSessionCreated(row, { sessionId, draftId });
  }, [attachmentDraft.adoptScope, draftId, onSessionCreated, quickChatSeed, sessionId]);
  useEffect(() => {
    if (!quickChatSeed) return;
    if (isQuickChatRoute) {
      quickChatRouteWasActiveRef.current = true;
      return;
    }
    if (!quickChatRouteWasActiveRef.current) return;
    quickChatRouteWasActiveRef.current = false;
    setQuickChatSeed(null);
    consumeQuickChatSubmission(quickChatSeed.id);
  }, [consumeQuickChatSubmission, isQuickChatRoute, quickChatSeed]);
  useEffect(() => {
    if (isQuickChatRoute) return;
    quickChatSessionIdRef.current = null;
    setQuickChatTarget(null);
  }, [isQuickChatRoute]);
  // Read at send time: the catalog below is the screen's (H3.6d).
  const agentEffortRef = useRef<(agentId: string, effort: string | null | undefined) => string | undefined>((_id, effort) => effort || undefined);
  const agentEffort = useCallback((agentId: string, effort: string | null | undefined) => agentEffortRef.current(agentId, effort), []);
  const chat = useChatSession({ approvalModeRef, planModeRef, planAvailableRef, sessionId, draftId, chatProjectId, env, sessions, projects: resultProjectKey && remoteResultProject?.key === resultProjectKey && remoteResultProject.project ? [remoteResultProject.project] : projects, fork,
    forkWorkdir: forkParent?.adhoc_workdir, onSessionCreated: handleSessionCreated, onSessionPersisted: handleSessionCreated, onSessionsChanged, agentEffort });
  transcriptAttachmentIdsRef.current = transcriptAttachmentIds([...chat.items, ...queueState.items]);
  useEffect(() => {
    if (sessionId !== null) onTranscriptAttachmentIdsChanged(sessionId, transcriptAttachmentIds(chat.items));
  }, [chat.items, onTranscriptAttachmentIdsChanged, sessionId]);
  const voiceDictationSupported = useVoiceDictationSupported(voiceControlsEnabled);
  const catalog = useModelPickerCatalog(env);
  agentEffortRef.current = (agentId, effort) => {
    const agent = agents.find((option) => option.id === agentId);
    return agent ? usableAgentEffort(agent, effort, catalog.accounts, catalog.providers, env) : effort || undefined;
  };
  // The first turn is on its way: whatever the settings do now, this draft stays where it started.
  useEffect(() => {
    if (sessionId !== null || !chat.sending) return;
    setDraftEnvs((current) => current[draftId] === env ? current : { ...current, [draftId]: env });
  }, [chat.sending, draftId, env, sessionId]);
  const row = sessions.find((session) => session.id === sessionId) ?? null;
  const accountMove = useChatAccountMove({ remote, row, onSessionsChanged });
  const resultReadOnly = Boolean(row?.cli_session_id?.startsWith("routine-result:"));
  const menuChatProjectId = chatProjectIdForChat(sessionId, sessions, chatProjectId);
  // A context chunk's project source opens in this chat's own project; a remote chat's sources live on its server.
  const openChatProjectSource = useMemo(() => !remote && menuChatProjectId != null && onOpenProjectSource
    ? (sourceId: number) => onOpenProjectSource(menuChatProjectId, sourceId) : undefined,
  [menuChatProjectId, onOpenProjectSource, remote]);
  // A Claude branch with a branch point is first offered the parent's real session (H2.8c): the history is cut only
  // when the gateway falls back to the rebuilt text, so the notice waits for the gateway's answer.
  const forkOffersSession = Boolean(fork && forkAnchorFor(forkParent, fork.items));
  const forkContextMode = chat.forkContextMode;
  const forkContextNotice = useMemo(() => {
    const truncation = fork ? contextTruncation(fork.items) : null;
    if (!truncation || !forkTruncationNoticeVisible(truncation.truncated, forkOffersSession, forkContextMode)) return null;
    return t("Uzun geçmiş kısaltıldı: yeni sohbetin ilk mesajıyla modele geçmişin yalnız son {kept} karakteri gider. Eski kısım burada görünür ama modelin bağlamında yok.", { kept: truncation.kept.toLocaleString(locale()) });
  }, [fork, forkContextMode, forkOffersSession]);
  const contextRow = fork ? forkParent : row;
  const locked = sessionId !== null || Boolean(fork) || chat.targetLocked;
  const enabledAgents = useMemo(() => agents.filter((option) => !option.disabled), [agents]);
  const lockedTarget = chat.lockedTarget?.kind === "brand"
    ? brandTarget(chat.lockedTarget.brand, chat.lockedTarget) : chat.lockedTarget;
  const fallbackTarget = sessionId === null
    ? fork ? forkTarget : resolvePreferredTarget(targetPreference, enabledAgents, catalog.accounts)
    : resolveSessionTarget(row, agents);
  const target = lockedTarget ?? resolveQuickChatTarget(isQuickChatRoute, quickChatTarget, fallbackTarget);
  const eligibleSkills = useMemo(() => availableChatSkills(skills, target), [skills, target]);
  const skillEligibilityReady = chatSkillsStatus === "ready" && !agentsLoading && target !== null;
  useEffect(() => {
    if (!skillEligibilityReady) return;
    const { missingIds } = resolveChatSkillSelection(eligibleSkills, selectedSkillIds);
    reportRemovedSkillIds(missingIds);
  }, [eligibleSkills, reportRemovedSkillIds, selectedSkillIds, skillEligibilityReady]);
  const preparePrompt = useCallback((skillIds: string[], prompt: string) => {
    const prepared = prepareChatPrompt(eligibleSkills, skillIds, prompt, {
      catalogLoaded: skillEligibilityReady,
      knownSkills: [...selectedSkillSnapshotsRef.current.values(), ...skills],
    });
    reportRemovedSkillIds(prepared.missingIds);
    return prepared;
  }, [eligibleSkills, reportRemovedSkillIds, skillEligibilityReady, skills]);
  const approvalScope = sessionId === null ? `draft:${draftId}` : `session:${sessionId}`;
  const defaultApprovalMode = defaultChatApprovalMode({
    transferred: restoredTransfer?.scopeKey === workspaceScope ? restoredTransfer.composer.approvalMode : undefined,
    saved: row?.approval_mode,
    branch: Boolean(fork && !fork.resultDraft), parent: forkParent?.approval_mode,
    quickChat: isQuickChatRoute ? quickChatSeed?.approvalMode : undefined,
    agent: target?.kind === "agent" ? target.agent.approval_mode : undefined,
  });
  const planAvailable = chatPlanAvailable(target, catalog.providers);
  // One picker for Plan and the approval mode (H5.1f); the turn sends the mode under Plan with plan_mode.
  const permission = useChatPermissionPreset({ scope: approvalScope, sessionId, defaultMode: defaultApprovalMode, onSessionsChanged,
    gatewaySessionId: chat.gatewaySessionId, cliSessionId: row?.cli_session_id ?? null, planAvailable, turnActive: chat.sending });
  // The chat's goal (H7.1c). A goal turn the gateway starts by itself is joined the way any turn this window did not
  // send is: the turn recovery finds it in the gateway's running turns and attaches it to this chat.
  const chatGoal = useChatGoal({ scope: approvalScope, sessionId, gatewaySessionId: chat.gatewaySessionId,
    cliSessionId: row?.cli_session_id ?? null, turnActive: chat.sending,
    onGoalTurn: () => { void recoverChatTurns(row ? [row] : []).catch(() => { /* the next goal read or list load tries again */ }); } });
  // The chat's pending wakeup (H7.2e): read when the chat opens, when its turn ends and when a notice reaches it.
  const chatWakeup = useChatWakeup({ sessionId, gatewaySessionId: chat.gatewaySessionId, cliSessionId: row?.cli_session_id ?? null,
    turnActive: chat.sending });
  // The page the chat's bot has open in its own browser (H9.1c): asked only once the transcript has a browser call.
  const browserUses = useMemo(() => browserCalls(chat.items), [chat.items]);
  const chatBrowser = useChatBrowser({ sessionId, gatewaySessionId: chat.gatewaySessionId, cliSessionId: row?.cli_session_id ?? null,
    turnActive: chat.sending, calls: browserUses, shown: paneFocused });
  const chatComputer = useChatComputer({ sessionId, gatewaySessionId: chat.gatewaySessionId, cliSessionId: row?.cli_session_id ?? null,
    turnActive: chat.sending, items: chat.items, shown: paneFocused });
  const approvalMode = permission.mode;
  approvalModeRef.current = approvalMode;
  planModeRef.current = permission.plan;
  planAvailableRef.current = planAvailable;
  useSelectedModelCatalog(target, catalog.accounts, env, catalog.providers);
  // A native agent's image support follows the model its chat runs (its own), which then keys the answer (H3.6b).
  const nativeAgentModel = target?.kind === "agent" && isNativeOnlyBrand(target.agent.brand, catalog.providers)
    ? target.agent.model : null;
  const capabilityPath = remote ? null : attachmentCapabilitiesPath(target, null, nativeAgentModel);
  const capabilityKey = capabilityPath;
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setAttachmentCapabilityState(null);
    setAttachmentCapabilityError(null);
    setAttachmentCapabilityWaiting(false);
    if (!capabilityPath) return () => { active = false; controller.abort(); };
    fetchAttachmentCapabilities(capabilityPath, {
      signal: controller.signal,
      onWaiting: () => { if (active) setAttachmentCapabilityWaiting(true); },
    })
      .then((value) => { if (active) setAttachmentCapabilityState({ targetKey: capabilityPath, value }); })
      .catch((error: unknown) => {
        if (active) setAttachmentCapabilityError(tServer(error instanceof Error ? error.message : String(error)));
      }).finally(() => { if (active) setAttachmentCapabilityWaiting(false); });
    return () => { active = false; controller.abort(); };
  }, [capabilityKey, capabilityPath]);
  const attachmentCapabilities = attachmentCapabilityState?.targetKey === capabilityKey
    ? attachmentCapabilityState.value : null;
  const attachmentsReady = canSubmitAttachments(attachmentDraft.items, attachmentCapabilities);
  // A target that takes no kind of attachment (the gateway says so, with its reason): nothing can be added.
  const attachmentsRefused = attachmentCapabilities && !attachmentCapabilities.image && !attachmentCapabilities.pdf
    && !attachmentCapabilities.text ? attachmentCapabilities.reason || t("Bu model ek kabul etmiyor.") : null;
  useEffect(() => {
    if (!quickChatSubmission?.attachments?.length || !isQuickChatRoute
      || restoredQuickChatAttachmentId === quickChatSubmission.id) return;
    attachmentDraft.restore(quickChatSubmission.attachments.map((attachment) =>
      createReadyAttachment(attachment.id, attachment)));
    setRestoredQuickChatAttachmentId(quickChatSubmission.id);
  }, [attachmentDraft.restore, isQuickChatRoute, quickChatSubmission, restoredQuickChatAttachmentId]);
  const unsupportedAttachment = attachmentDraft.items.find((item) => item.status === "ready"
    && attachmentCapabilities?.[item.kind] === false);
  const capabilityChecking = attachmentDraft.items.length > 0 && !attachmentCapabilities
    && !attachmentCapabilityError && Boolean(capabilityKey);
  const attachmentWarnings = [attachmentDraft.notice,
    remote && remoteAttachNotice ? t("Sunucudaki sohbetlere dosya eklenemiyor; şimdilik yalnız bu bilgisayardaki sohbetlerde.") : null,
    ...attachmentDraft.items.filter((item) => item.status === "error")
      .map((item) => `${item.fileName}: ${item.error ?? t("Yükleme başarısız oldu.")}`),
    attachmentDraft.items.length > 0 && !capabilityKey ? t("Ekleri göndermek için bir model seç.") : null,
    unsupportedAttachment && attachmentCapabilities
      ? unsupportedAttachmentMessage(unsupportedAttachment.kind, attachmentModelName(target), attachmentCapabilities.reason)
      : null,
    attachmentCapabilityError && attachmentDraft.items.length > 0
      ? t("Ek yetenekleri alınamadı. Gönderim durduruldu: {attachmentCapabilityError}", { attachmentCapabilityError }) : null]
    .filter((message): message is string => Boolean(message));
  // A server's agents are not this Mac's: nothing here reads their sources or sub-agents.
  const panelAgentId = remote ? null : target?.kind === "agent" ? target.agent.id : null;
  const { data: subagents, refresh: refreshSubagents, ...subagentsStatus } = useSubagents({
    agentId: target?.kind === "brand" ? `brand:${target.brand}` : panelAgentId,
    agentBrand: target?.kind === "brand" ? target.brand : target?.kind === "agent" ? target.agent.brand : null,
    cliSessionId: remote ? null : row?.cli_session_id ?? null,
    heartbeatSessionId: remote ? null : chat.heartbeatSessionId,
    turnActive: chat.sending,
  });
  // Its sub-agents may have pages of their own (H9.1f), told by the list above.
  const [subagentCards, setSubagentCards] = useState<HTMLDivElement | null>(null);
  const browserPlace = useBrowserPlace(chatBrowser, `${sessionId ?? `draft:${draftId}`}`, paneFocused, browserParts(subagents.subagents));
  useSubagentNoticeAlerts({ data: subagents, lastSuccessAt: subagentsStatus.lastSuccessAt, agents, chatTitle: row?.title, chat: row?.id });
  const agentSources = useAgentSources(panelAgentId);
  const project = remote ? (resultProjectKey && remoteResultProject?.key === resultProjectKey ? remoteResultProject.project : null) : chat.targetLocked ? chat.lockedProject
    : projects.find((option) => option.id === (contextRow ? contextRow.project_id : projectId)) ?? null;
  // The folder is a path on the server, not on this Mac: nothing here reads it.
  const workdir = remote ? null : chat.targetLocked
    ? chat.lockedProject?.repo_path ?? row?.adhoc_workdir ?? null
    : sessionId !== null
      ? project?.repo_path ?? row?.adhoc_workdir ?? null
      : project?.repo_path ?? (fork ? forkParent?.adhoc_workdir ?? null : null);
  const git = useGitStatus(workdir, chat.sending);
  useEffect(() => { if (paneFocused) onWorkdirChange?.(workdir); }, [paneFocused, onWorkdirChange, workdir]);
  const assistant: AssistantIdentity = target?.kind === "agent"
    ? { agent: target.agent, label: targetChipLabel(target, catalog.providers, catalog.accounts) }
    : target?.kind === "brand"
      ? { brand: target.brand, label: targetChipLabel(target, catalog.providers, catalog.accounts) }
      : { label: "" };
  const sendRef = useRef(chat.send);
  const targetRef = useRef(target);
  const projectRef = useRef(project);
  sendRef.current = chat.send;
  targetRef.current = target;
  projectRef.current = project;
  // The folder chosen for a new chat is gone (removed since): sent now, the chat would run without it, unasked.
  const chosenFolderGone = !remote && sessionId === null && !contextRow && !chat.targetLocked && projectId !== null && !project;
  const missingProject = (contextRow?.project_id != null && !project) || contextRow?.project_missing === true || chosenFolderGone;
  const historyLoadFailed = sessionId !== null && chat.loadFinished && !chat.historyLoaded;

  useEffect(() => {
    if (!rightPanelOpen || mainWidth < RIGHT_PANEL_BREAKPOINT) setSubagentsExpanded(false);
  }, [mainWidth, rightPanelOpen]);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      const keys = new Set([...pumpClaimReleasesRef.current.keys(), queueKeyRef.current]);
      for (const key of keys) {
        if (getMessageQueueState(key).items.length) updateMessageQueue(key, { type: "pause" });
      }
      for (const release of pumpClaimReleasesRef.current.values()) release();
      if (autoDeliveryRetryTimerRef.current !== undefined) clearTimeout(autoDeliveryRetryTimerRef.current);
      for (const timer of deliveryAckRetryTimersRef.current.values()) clearTimeout(timer);
    };
  }, []);

  useLayoutEffect(() => {
    if ((fork?.autoSend || fork?.resultDraft) && forkStartEditVersionRef.current?.draftId !== draftId) {
      const restored = fork.resultDraft ? resultDraftForScope(workspaceScope, fork.prompt, fork.skillIds ?? []) : undefined;
      setText(restored?.text ?? fork.prompt);
      setSelectedSkillIds(restored?.skillIds ?? fork.skillIds ?? []);
      if (restored) {
        setTargetPreference(restored.target ?? readStoredTarget());
        if (restored.env) setDraftEnvs((current) => ({ ...current, [draftId]: restored.env! }));
        for (const skill of restored.skills ?? []) selectedSkillSnapshotsRef.current.set(skill.id, skill);
      }
      forkStartEditVersionRef.current = { draftId, version: editVersionRef.current };
    }
  }, [draftId, fork?.autoSend, fork?.resultDraft, fork?.prompt, fork?.skillIds, workspaceScope]);

  useEffect(() => {
    const previous = selectionRef.current;
    if (previous.sessionId === sessionId && previous.draftId === draftId) return;
    selectionRef.current = { sessionId, draftId };
    if (chat.sameConversationTransition) {
      moveWorkspaceDraft(previous.sessionId === null ? `draft:${previous.draftId}` : `session:${previous.sessionId}`, workspaceScope);
      return;
    }
    const previousScope = previous.sessionId === null ? `draft:${previous.draftId}` : `session:${previous.sessionId}`;
    const abandonedAttachments = pendingSendAttachmentsRef.current.get(previousScope);
    if (abandonedAttachments && !getManagedChatTurn(previousScope)?.sending) {
      pendingSendAttachmentsRef.current.delete(previousScope);
      const previousQueue = getMessageQueueState(previousScope).items;
      if (previous.sessionId === null) {
        releaseTemporaryDraftAttachments(abandonedAttachments.items, abandonedAttachments.retainedIds);
      } else {
        deletePendingAttachments(abandonedAttachments.items,
          transcriptAttachmentIds([...chat.items, ...previousQueue]));
      }
    }
    if (liveReplyTrackingRef.current) endLiveVoiceReplyTracking(liveReplyTrackingRef.current);
    autoDeliveryAttemptRef.current += 1;
    autoDeliveryInFlightRef.current = false;
    stoppedDeliveryAttemptRef.current = 0;
    if (autoDeliveryRetryTimerRef.current !== undefined) clearTimeout(autoDeliveryRetryTimerRef.current);
    autoDeliveryRetryTimerRef.current = undefined;
    autoDeliveryRetryRoomRef.current = null;
    setEditingMessage(false);
    setSubagentsExpanded(false);
    setSubagentsOverlayOpen(false);
    conversationVersionRef.current += 1;
    setVoiceScopeVersion((version) => version + 1);
    if ((fork?.autoSend || fork?.resultDraft) && forkStartEditVersionRef.current?.draftId === draftId) return;
    const restored = readWorkspaceDraft(workspaceScope);
    setText(restored?.text ?? "");
    setTargetPreference(restored?.target ?? readStoredTarget());
    if (restored?.env) setDraftEnvs((current) => ({ ...current, [draftId]: restored.env! }));
    setSelectedSkillIds(restored?.skillIds ?? []);
    for (const skill of restored?.skills ?? []) selectedSkillSnapshotsRef.current.set(skill.id, skill);
  }, [sessionId, draftId, chat.sameConversationTransition, fork?.autoSend, workspaceScope]);

  useEffect(() => {
    if (sessionId !== null) return;
    setProjectId(projectComposerOnly ? initialProjectId ?? null : readWorkspaceDraft(workspaceScope)?.projectId ?? initialProjectId ?? quickChatSeed?.projectId ?? null);
  }, [draftId, initialProjectId, projectComposerOnly, quickChatSeed?.projectId, sessionId]);

  useEffect(() => {
    let live = true;
    let backendReadySeen = false;
    let initialLoadFailed: boolean | undefined;
    let unlisten: (() => void) | undefined;
    // Another environment's agents are not this one's.
    setAgentsLoading(true);
    setAgents([]);

    const loadAgents = async (): Promise<boolean> => {
      try {
        const rows = await apiJson<Agent[]>("backend", "GET", "/agents", ...bodylessTargetTail(env));
        // Why here: this is the first agent list every launch loads. Only this
        // Mac's backend matches the local avatar store; the backfill runs once
        // per window (quick-chat is a separate webview) and never blocks the list.
        if (!apiTargetOf(env)) void backfillAgentAvatars(rows);
        if (live) {
          setAgents(rows);
          setAgentsLoading(false);
        }
        return true;
      } catch (error) {
        if (live) { setAgentsLoading(false); console.warn("Botlar yüklenemedi:", error); }
        return false;
      }
    };

    const onAgentsChanged = () => { void loadAgents(); };
    window.addEventListener(AGENTS_CHANGED_EVENT, onAgentsChanged);

    const start = async () => {
      unlisten = await onBackendReady(() => {
        backendReadySeen = true;
        if (!live || initialLoadFailed !== true) return;
        unlisten?.();
        void loadAgents();
      });
      if (!live) {
        unlisten();
        return;
      }

      void loadAgents().then((loaded) => {
        if (!live) return;
        if (loaded) {
          unlisten?.();
          return;
        }
        initialLoadFailed = true;
        if (backendReadySeen) {
          unlisten?.();
          void loadAgents();
        }
      });
    };
    void start();

    return () => {
      live = false;
      unlisten?.();
      window.removeEventListener(AGENTS_CHANGED_EVENT, onAgentsChanged);
    };
  }, [env, remote]);

  useEffect(() => {
    const element = mainRef.current;
    if (!element) return;
    const updateWidth = () => setMainWidth(element.getBoundingClientRect().width);
    const observer = new ResizeObserver(updateWidth);
    observer.observe(element);
    updateWidth();
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (!paneFocused || !subagentsOverlayOpen) return;
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === "Escape") setSubagentsOverlayOpen(false);
    };
    window.addEventListener("keydown", closeOnEscape);
    return () => window.removeEventListener("keydown", closeOnEscape);
  }, [paneFocused, subagentsOverlayOpen]);

  useEffect(() => {
    if (mainWidth >= RIGHT_PANEL_BREAKPOINT) setSubagentsOverlayOpen(false);
  }, [mainWidth]);

  const selectedAgent = target?.kind === "agent" ? target.agent : null;
  const targetReady = target?.kind === "brand"
    ? isTargetAvailable(target, catalog.providers, catalog.accounts)
    : Boolean(selectedAgent && !selectedAgent.disabled);
  const sessionTargetReady = row?.agent_id
    ? Boolean(selectedAgent && !selectedAgent.disabled)
    : target?.kind === "brand" && target.accountId ? targetReady : Boolean(row?.brand);
  const forkContextReady = !fork || Boolean(forkParent && !missingProject && (!resultProjectKey || remoteResultProject?.key === resultProjectKey));
  const canSend = !resultReadOnly && (sessionId !== null ? Boolean(row && !missingProject && sessionTargetReady)
    : targetReady && !chosenFolderGone)
    && !transferFrozen && forkContextReady && (sessionId === null || chat.historyLoaded) && !chat.sending && !chat.loading;
  const canSendRef = useRef(canSend);
  canSendRef.current = canSend;
  const canQueue = !resultReadOnly && !transferFrozen && chat.sending && !chat.stopping && !chat.saving;
  const deliveryCount = useMemo(() => autoDeliveryCountsRef.current.get(queueKey) ?? 0,
    [deliveryCountRevision, queueKey]);
  const deliveryRoomKey = `${queueKey}:${subagents.room?.id ?? ""}`;
  const deliveryRoomKeyRef = useRef(deliveryRoomKey);
  deliveryRoomKeyRef.current = deliveryRoomKey;
  const pendingForDelivery = useMemo(() => {
    const acknowledgedSeq = attemptedDeliverySeqRef.current.get(deliveryRoomKey) ?? 0;
    const awaitingAckSeq = awaitingDeliveryAckSeqRef.current.get(deliveryRoomKey) ?? 0;
    return subagents.pending.filter((message) => message.seq > Math.max(acknowledgedSeq, awaitingAckSeq));
  }, [deliveryAckRevision, deliveryCountRevision, deliveryRoomKey, subagents.pending]);
  const deliverySubagents = useMemo(() => ({ ...subagents, pending: pendingForDelivery }), [pendingForDelivery, subagents]);
  const approvalWaiting = chat.approvalPending.length > 0
    || chat.items.some((item) => item.kind === "approval" && !item.decision);
  const autoDeliveryReady = canSend && !chat.stopping && !chat.saving
    && queueState.items.length === 0 && !queueState.paused && !approvalWaiting
    && !editingMessage && !fork?.autoSend && !chat.sameConversationTransition;

  const scheduleAutoDeliveryRetry = useCallback((roomKey: string, retryAt: number) => {
    if (autoDeliveryRetryTimerRef.current !== undefined) clearTimeout(autoDeliveryRetryTimerRef.current);
    autoDeliveryRetryRoomRef.current = roomKey;
    autoDeliveryRetryAtRef.current.set(roomKey, retryAt);
    autoDeliveryRetryTimerRef.current = window.setTimeout(() => {
      if (autoDeliveryRetryAtRef.current.get(roomKey) !== retryAt) return;
      autoDeliveryRetryAtRef.current.delete(roomKey);
      if (autoDeliveryRetryRoomRef.current === roomKey) {
        autoDeliveryRetryRoomRef.current = null;
        autoDeliveryRetryTimerRef.current = undefined;
      }
      setDeliveryCountRevision((revision) => revision + 1);
    }, Math.max(0, retryAt - Date.now()));
  }, []);

  const clearAutoDeliveryRetry = useCallback((roomKey: string) => {
    autoDeliveryRetryAtRef.current.delete(roomKey);
    if (autoDeliveryRetryRoomRef.current !== roomKey) return;
    if (autoDeliveryRetryTimerRef.current !== undefined) clearTimeout(autoDeliveryRetryTimerRef.current);
    autoDeliveryRetryTimerRef.current = undefined;
    autoDeliveryRetryRoomRef.current = null;
  }, []);

  const resetAutoDeliveryCounter = useCallback(() => {
    autoDeliveryCountsRef.current.set(queueKeyRef.current, 0);
    const roomKey = deliveryRoomKeyRef.current;
    pausedAutoDeliveryRef.current.delete(roomKey);
    setDeliveryCountRevision((revision) => revision + 1);
  }, []);

  const retryDeliveryAck = useCallback(async (pendingAck: PendingDeliveryAck) => {
    const current = pendingDeliveryAcksRef.current.get(pendingAck.roomKey);
    if (current !== pendingAck || current.inFlight) return;
    if (!current.identity) {
      current.failed = true;
      setDeliveryAckRevision((revision) => revision + 1);
      console.warn("Yardımcı bot teslimi kaydedildi ancak ACK için oturum kimliği yok.");
      return;
    }

    current.inFlight = true;
    try {
      await apiJson<void>("gateway", "POST", "/v1/chat/subagents/ack", current.identity);
      if (pendingDeliveryAcksRef.current.get(current.roomKey) !== current) return;
      const acknowledgedSeq = attemptedDeliverySeqRef.current.get(current.roomKey) ?? 0;
      attemptedDeliverySeqRef.current.set(current.roomKey, Math.max(acknowledgedSeq, current.seq));
      awaitingDeliveryAckSeqRef.current.delete(current.roomKey);
      pendingDeliveryAcksRef.current.delete(current.roomKey);
      const timer = deliveryAckRetryTimersRef.current.get(current.roomKey);
      if (timer !== undefined) clearTimeout(timer);
      deliveryAckRetryTimersRef.current.delete(current.roomKey);
      setDeliveryAckRevision((revision) => revision + 1);
      setDeliveryCountRevision((revision) => revision + 1);
    } catch (error) {
      if (pendingDeliveryAcksRef.current.get(current.roomKey) !== current) return;
      current.inFlight = false;
      current.failed = true;
      setDeliveryAckRevision((revision) => revision + 1);
      console.warn("Yardımcı bot teslimi ACK edilemedi:", error);

      if (current.retryIndex < DELIVERY_ACK_RETRY_DELAYS_MS.length) {
        const delay = DELIVERY_ACK_RETRY_DELAYS_MS[current.retryIndex];
        current.retryIndex += 1;
        let timer: ReturnType<typeof setTimeout>;
        timer = window.setTimeout(() => {
          if (deliveryAckRetryTimersRef.current.get(current.roomKey) !== timer) return;
          deliveryAckRetryTimersRef.current.delete(current.roomKey);
          void retryDeliveryAck(current);
        }, delay);
        deliveryAckRetryTimersRef.current.set(current.roomKey, timer);
      } else {
        current.retryOnPoll = true;
      }
    }
  }, []);

  const pumpQueue = useCallback(async (key: string) => {
    if (!claimMessageQueuePump(key)) return;
    let claimHeld = true;
    const releaseClaim = () => {
      if (!claimHeld) return;
      claimHeld = false;
      if (pumpClaimReleasesRef.current.get(key) === releaseClaim) pumpClaimReleasesRef.current.delete(key);
      releaseMessageQueuePump(key);
    };
    pumpClaimReleasesRef.current.set(key, releaseClaim);
    try {
      while (sameMessageQueue(key, queueKeyRef.current)) {
        const state = getMessageQueueState(key);
        if (state.paused || state.items.length === 0) return;
        if (!aliveRef.current) { pauseQueue(key); return; }
        if (!canSendRef.current) return;
        // Handed to the running turn (N41): it goes back to the queue when that turn ends, not out as a turn now.
        if (queueHeadDelivered(state)) return;
        const message = state.items[0];
        const prepared = preparePrompt(message.skill_ids ?? [], message.text);
        if (!prepared.text.trim()) { pauseQueue(key); return; }
        const selectedTarget = targetRef.current;
        if (!selectedTarget) return;
        if (!aliveRef.current) { pauseQueue(key); return; }
        updateMessageQueue(key, { type: "remove", id: message.id });
        stoppedQueueKeyRef.current = null;
        let result: ChatSendResult;
        try {
          result = await sendRef.current(prepared.text, selectedTarget, projectRef.current, () => true,
            { attachments: message.attachments ?? [], skillIds: prepared.skillIds, queuedContinuation: true, clientMessageId: message.id });
        } catch (error) {
          console.warn("Kuyruktaki mesaj gönderilemedi:", error);
          result = { ok: false };
        }
        const stopped = stoppedQueueKeyRef.current !== null
          && sameMessageQueue(stoppedQueueKeyRef.current, key);
        const queueUnpersistedAttachments = async () => {
          const attachments = message.attachments ?? [];
          if (!result.persistenceFailed || attachments.length === 0) return;
          const restoreAttachments = () => {
            const queued = getMessageQueueState(key).items.find(({ id }) => id === message.id);
            return attachments.every(({ id }) => queued?.attachments?.some((attachment) => attachment.id === id) ?? false);
          };
          await queueUnpersistedMessageAttachments(attachments.map(({ id }) => id), {
            queueRelease: (ids) => apiJson("backend", "POST", "/chat/attachments/release-queue", { ids }),
            onError: (id, error) => console.warn(`Kalıcılaştırılamayan mesaj eki kuyruğa alınamadı (${id}):`, error),
          }, restoreAttachments);
        };
        if (stopped) {
          stoppedQueueKeyRef.current = null;
          pauseQueue(key, result.preflightCanceled ? message : undefined);
          await queueUnpersistedAttachments();
          return;
        }
        if (!aliveRef.current) {
          if (!result.ok) pauseQueue(key, message);
          else pauseQueue(key);
          await queueUnpersistedAttachments();
          return;
        }
        if (!result.ok) {
          pauseQueue(key, message);
          await queueUnpersistedAttachments();
          return;
        }
        if (!sameMessageQueue(key, queueKeyRef.current)) { pauseQueue(key); return; }
      }
    } finally {
      releaseClaim();
    }
  }, [preparePrompt]);

  useEffect(() => {
    if (!canSend || queueState.paused || queueState.items.length === 0) return;
    void pumpQueue(queueKeyRef.current);
  }, [canSend, pumpQueue, queueState]);

  // N41: while a turn runs, the head of the queue is handed to it (feedTurnInput). The model starting on a
  // message shows as a mid-turn user item with the message's id, and the message leaves the queue then; whatever
  // is still handed over when the turn ends (done, error, stop) is an ordinary queued message again.
  const activeTurnInputRef = useRef(chat.activeTurnInput);
  activeTurnInputRef.current = chat.activeTurnInput;
  const turnInputId = chat.sending && !chat.stopping ? chat.activeTurnInput()?.turnId ?? null : null;
  const turnInputBlockedRef = useRef<string | null>(null);
  const turnInputFeedingRef = useRef(false);
  const [turnInputTick, setTurnInputTick] = useState(0);
  const midTurnIds = useMemo(() => new Set(chat.items.filter(isMidTurnUser).map((item) => item.id)), [chat.items]);
  useEffect(() => {
    const key = queueKeyRef.current;
    for (const id of processedQueueIds(getMessageQueueState(key), midTurnIds)) updateMessageQueue(key, { type: "remove", id });
    if (!turnInputId) {
      updateMessageQueue(key, { type: "undeliver" });
      return;
    }
    if (turnInputFeedingRef.current || turnInputBlockedRef.current === turnInputId) return;
    if (!midTurnCandidate(getMessageQueueState(key))) return;
    const active = activeTurnInputRef.current();
    if (!active || active.turnId !== turnInputId) return;
    turnInputFeedingRef.current = true;
    void feedTurnInput({
      turnId: active.turnId, target: active.target,
      getQueue: () => getMessageQueueState(key),
      updateQueue: (action) => updateMessageQueue(key, action),
      stillRunning: () => aliveRef.current && sameMessageQueue(key, queueKeyRef.current)
        && activeTurnInputRef.current()?.turnId === active.turnId,
    }).then((blocked) => {
      if (blocked) turnInputBlockedRef.current = active.turnId;
    }, (error: unknown) => {
      console.warn("Kuyruktaki mesaj tura iletilemedi:", error);
      turnInputBlockedRef.current = active.turnId;
      updateMessageQueue(key, { type: "undeliver" });
    }).finally(() => {
      turnInputFeedingRef.current = false;
      // Something may have been queued while the last request was out.
      setTurnInputTick((tick) => tick + 1);
    });
  }, [midTurnIds, queueState, turnInputId, turnInputTick]);

  const sendMessage = useCallback(async (prompt: string, restorePrompt: () => boolean, options?: ChatSendOptions) => {
    const key = queueKeyRef.current;
    stoppedQueueKeyRef.current = null;
    let result: ChatSendResult;
    try {
      const selectedTarget = targetRef.current;
      if (!selectedTarget) {
        restorePrompt();
        updateMessageQueue(key, { type: "pause" });
        return { ok: false };
      }
      result = await sendRef.current(prompt, selectedTarget, projectRef.current, restorePrompt, options);
      if (result.persistenceFailed && options?.attachments?.length) {
        restorePrompt();
        await queueUnpersistedMessageAttachments(options.attachments.map(({ id }) => id), {
          queueRelease: (ids) => apiJson("backend", "POST", "/chat/attachments/release-queue", { ids }),
          onError: (id, error) => console.warn(`Kalıcılaştırılamayan mesaj eki kuyruğa alınamadı (${id}):`, error),
        }, options.restoreAttachments);
      }
    } catch (error) {
      updateMessageQueue(key, { type: "pause" });
      throw error;
    }
    const stopped = stoppedQueueKeyRef.current !== null
      && sameMessageQueue(stoppedQueueKeyRef.current, key);
    if (stopped || !result.ok || !sameMessageQueue(key, queueKeyRef.current)) {
      stoppedQueueKeyRef.current = null;
      pauseQueue(key);
      return result;
    }
    if (!getMessageQueueState(key).paused) await pumpQueue(key);
    return result;
  }, [pumpQueue]);

  const recordDeliveryFailure = useCallback((roomKey: string, userStopped: boolean) => {
    const failures = (failedAutoDeliveryAttemptsRef.current.get(roomKey) ?? 0) + 1;
    failedAutoDeliveryAttemptsRef.current.set(roomKey, failures);
    const retryAt = Date.now() + AUTO_DELIVERY_RETRY_MS;
    if (userStopped || failures >= 2) {
      pausedAutoDeliveryRef.current.add(roomKey);
      clearAutoDeliveryRetry(roomKey);
      autoDeliveryRetryAtRef.current.set(roomKey, retryAt);
    } else {
      scheduleAutoDeliveryRetry(roomKey, retryAt);
    }
    setDeliveryCountRevision((revision) => revision + 1);
  }, [clearAutoDeliveryRetry, scheduleAutoDeliveryRetry]);

  const deliverPending = useCallback(async (manualOverride = false) => {
    const pending = pendingForDelivery;
    const hasAckPending = pendingDeliveryAcksRef.current.has(deliveryRoomKey);
    const retryAt = autoDeliveryRetryAtRef.current.get(deliveryRoomKey);
    if (!autoDeliveryReady || pending.length === 0 || autoDeliveryInFlightRef.current || hasAckPending
      || (!manualOverride && (pausedAutoDeliveryRef.current.has(deliveryRoomKey)
        || (retryAt !== undefined && retryAt > Date.now())))) return;

    const batch = buildSubagentDeliveryBatch(pending);
    if (batch.messages.length === 0) return;
    const attempt = ++autoDeliveryAttemptRef.current;
    const key = queueKeyRef.current;
    autoDeliveryInFlightRef.current = true;
    stoppedDeliveryAttemptRef.current = 0;
    const input = { messages: batch.messages.map(({ agent_id, content, truncated }) => ({
      agent_id, content, truncated: truncated === true,
    })) };
    const seq = batch.seq;
    let accepted = false;
    const acceptDelivery = () => {
      if (autoDeliveryAttemptRef.current !== attempt || accepted) return;
      accepted = true;
      failedAutoDeliveryAttemptsRef.current.delete(deliveryRoomKey);
      pausedAutoDeliveryRef.current.delete(deliveryRoomKey);
      clearAutoDeliveryRetry(deliveryRoomKey);
      if (!manualOverride) {
        autoDeliveryCountsRef.current.set(key, (autoDeliveryCountsRef.current.get(key) ?? 0) + 1);
      }
      awaitingDeliveryAckSeqRef.current.set(deliveryRoomKey,
        Math.max(awaitingDeliveryAckSeqRef.current.get(deliveryRoomKey) ?? 0, seq));
      const identity: DeliveryAckIdentity | null = row?.cli_session_id
        ? { cli_session_id: row.cli_session_id, seq }
        : chat.heartbeatSessionId ? { session_id: chat.heartbeatSessionId, seq } : null;
      const pendingAck: PendingDeliveryAck = {
        roomKey: deliveryRoomKey, seq, identity, retryIndex: 0, retryOnPoll: false, inFlight: false, failed: false,
      };
      pendingDeliveryAcksRef.current.set(deliveryRoomKey, pendingAck);
      setDeliveryAckRevision((revision) => revision + 1);
      setDeliveryCountRevision((revision) => revision + 1);
      void retryDeliveryAck(pendingAck);
    };
    try {
      await sendMessage(batch.prompt, () => true, {
        kind: "room_update",
        input,
        roomDeliveredSeq: seq,
        onAccepted: acceptDelivery,
      });
      if (autoDeliveryAttemptRef.current !== attempt || accepted) return;
      const userStopped = stoppedDeliveryAttemptRef.current === attempt;
      if (userStopped) stoppedDeliveryAttemptRef.current = 0;
      recordDeliveryFailure(deliveryRoomKey, userStopped);
    } catch (error) {
      if (autoDeliveryAttemptRef.current === attempt && !accepted) {
        const userStopped = stoppedDeliveryAttemptRef.current === attempt;
        if (userStopped) stoppedDeliveryAttemptRef.current = 0;
        recordDeliveryFailure(deliveryRoomKey, userStopped);
      }
      console.warn("Yardımcı bot mesajları gönderilemedi:", error);
    } finally {
      if (autoDeliveryAttemptRef.current === attempt) autoDeliveryInFlightRef.current = false;
    }
  }, [autoDeliveryReady, chat.heartbeatSessionId, clearAutoDeliveryRetry, deliveryCount, deliveryRoomKey,
    pendingForDelivery, recordDeliveryFailure, retryDeliveryAck, row?.cli_session_id, sendMessage]);

  useEffect(() => {
    const pendingAck = pendingDeliveryAcksRef.current.get(deliveryRoomKey);
    if (pendingAck?.retryOnPoll) void retryDeliveryAck(pendingAck);
  }, [deliveryRoomKey, retryDeliveryAck, subagents]);

  useEffect(() => {
    if (!autoDeliveryReady || pendingForDelivery.length === 0
      || autoDeliveryInFlightRef.current || pendingDeliveryAcksRef.current.has(deliveryRoomKey)
      || pausedAutoDeliveryRef.current.has(deliveryRoomKey)) return;
    const retryAt = autoDeliveryRetryAtRef.current.get(deliveryRoomKey);
    if (retryAt !== undefined) {
      if (retryAt > Date.now()) {
        if (autoDeliveryRetryRoomRef.current !== deliveryRoomKey) scheduleAutoDeliveryRetry(deliveryRoomKey, retryAt);
        return;
      }
      clearAutoDeliveryRetry(deliveryRoomKey);
    }
    const rootMentioned = pendingForDelivery.some((message) => message.mentions_root);
    const anyWorking = subagents.subagents.some((subagent) => subagent.state === "working");
    if (rootMentioned || !anyWorking) void deliverPending();
  }, [autoDeliveryReady, clearAutoDeliveryRetry, deliveryCount, deliveryCountRevision, deliverPending,
    deliveryRoomKey, pendingForDelivery, scheduleAutoDeliveryRetry, subagents.subagents]);

  const resendMessage = useCallback((prompt: string, attachments: AttachmentMetadata[]) => {
    if (!canSend) return;
    const prepared = preparePrompt([], prompt);
    if (!prepared.text.trim()) return;
    resetAutoDeliveryCounter();
    void sendMessage(prepared.text, () => true, { attachments, skillIds: prepared.skillIds })
      .catch((error: unknown) => console.warn("Mesaj yeniden gönderilemedi:", error));
  }, [canSend, preparePrompt, resetAutoDeliveryCounter, sendMessage]);

  // A selection action's message (the Selection Actions bar in the transcript): sent like a follow-up, or queued while
  // a turn runs, without touching the composer's text or attachments. A chat that takes no message offers no bar.
  const selectionSendEnabled = !resultReadOnly && !projectComposerOnly && (canSend || canQueue);
  const sendSelectionPrompt = useCallback((prompt: string) => {
    if (canSend) { resendMessage(prompt, []); return; }
    if (!canQueue || !chat.isQueueable()) return;
    const prepared = preparePrompt([], prompt);
    if (!prepared.text.trim()) return;
    resetAutoDeliveryCounter();
    updateMessageQueue(queueKeyRef.current, {
      type: "enqueue", message: { id: crypto.randomUUID(), ...queuedMessage(prepared.text), skill_ids: prepared.skillIds },
    });
  }, [canQueue, canSend, chat.isQueueable, preparePrompt, resendMessage, resetAutoDeliveryCounter]);

  // Usage-limit card above the composer. A limit counts as "live" (eligible for auto-resume) only when its error
  // arrived while a turn was running in this app run and this chat; limits read from saved history never auto-resume.
  const activeLimit = useMemo(() => findActiveUsageLimit(chat.items), [chat.items]);
  const [liveLimit, setLiveLimit] = useState<{ id: string; at: Date } | null>(null);
  const prevSendingRef = useRef({ sending: chat.sending, key: queueKey });
  useEffect(() => {
    const prev = prevSendingRef.current;
    prevSendingRef.current = { sending: chat.sending, key: queueKey };
    if (activeLimit && liveLimit?.id !== activeLimit.id && prev.key === queueKey && (chat.sending || prev.sending)) {
      setLiveLimit({ id: activeLimit.id, at: new Date() });
      // An automatic resume hit the limit again: the same account's other waiting resumes would too.
      if (activeLimit.followUp) {
        const info = usageLimitOf(activeLimit.item, { brand: assistant.brand });
        const accountKey = info ? resumeAccountKey(info) : undefined;
        if (accountKey) dropAccountResumes(accountKey, queueKey, t("aynı hesaptaki başka bir otomatik devam yine limite takıldı"));
      }
    }
  }, [activeLimit, assistant.brand, chat.sending, liveLimit?.id, queueKey]);

  // A server whose gateway owns automatic resume (VPS-2a): the gateway keeps the intent and sends; this screen only
  // shows it (UsageLimitServerDock). This Mac's gateway is never asked.
  const serverResume = useServerOwnsResume(remote ? env : null);
  // Not known yet (the first answer has not come): the app's own resume path stays quiet: no due intent is sent, no
  // card makes one. A server that never answers counts as "no" once its read fails (ensureServerOwnsResume).
  const serverResumePending = remote && !serverResumeKnown(env);
  // A limit shown while its server owned the resume keeps no card of the app's own from starting an intent, even if
  // the server says "no" later (its gateway may still hold an armed intent for it).
  useEffect(() => {
    if (serverResume && activeLimit) rememberServerOwnedLimit(activeLimit.id);
  }, [serverResume, activeLimit?.id]);
  // Automatic resume (L1). The app-level clock marks this chat's intent due; this screen runs the checks and sends.
  const resumeChatKey = sessionId !== null ? queueKey : null;
  useMountedResumeChat(resumeChatKey);
  const resumeIntents = useResumeIntents();
  const resumeReady = chat.selectionReady && !chat.loading && (sessionId === null || chat.historyLoaded);
  const composerBusy = text.trim() !== "" || attachmentDraft.items.length > 0;
  const resumeAfterLimit = useCallback((kind: ResumeKind): boolean => {
    if (!activeLimit) return false;
    // The message the app sends on its own is an ordinary user message, marked in its input so the transcript can
    // say so and a new limit on it starts with automatic resume off.
    if (kind === "continue") {
      void sendMessage(CONTINUE_PROMPT, () => true, { input: { [AUTO_RESUME_INPUT_KEY]: "continue" } })
        .catch((error: unknown) => console.warn("Otomatik devam mesajı gönderilemedi:", error));
      return true;
    }
    const prompt = activeLimit.user?.text?.trim() ?? "";
    const prepared = preparePrompt([], prompt);
    if (!prepared.text.trim()) return false;
    resetAutoDeliveryCounter();
    void sendMessage(prepared.text, () => true, { attachments: activeLimit.user?.attachments ?? [], skillIds: prepared.skillIds,
      input: { [AUTO_RESUME_INPUT_KEY]: "resend" } })
      .catch((error: unknown) => console.warn("Mesaj yeniden gönderilemedi:", error));
    return true;
  }, [activeLimit, preparePrompt, resetAutoDeliveryCounter, sendMessage]);
  const resumeContext = (kind: ResumeKind) => ({
    ready: resumeReady, chatExists: sessionId === null || Boolean(row), activeLimitId: activeLimit?.id ?? null,
    sending: chat.sending, composerBusy, queueBusy: queueState.items.length > 0, canSend,
    hasMessage: Boolean(activeLimit?.user?.text?.trim()), kind,
  });
  const dueIntent = resumeChatKey ? resumeIntents.find((intent) => intent.chatKey === resumeChatKey && intent.status === "due") : undefined;
  useEffect(() => {
    if (!dueIntent) return;
    // Never the app's to send on a server that owns the resume (such intents are dropped as soon as that is known),
    // nor before that server's answer is known.
    if (serverResume || serverResumePending) return;
    const kind: ResumeKind = activeLimit?.partial ? "continue" : "resend";
    const decision = decideResumeFire(dueIntent, resumeContext(kind), Date.now());
    if (decision.action === "wait") return;
    if (decision.action === "early") { rescheduleResume(dueIntent.chatKey, dueIntent.limitId); return; }
    if (decision.action === "stale") { staleResume(dueIntent.chatKey, dueIntent.limitId); return; }
    if (decision.action === "fail") { failResume(dueIntent.chatKey, dueIntent.limitId, decision.reason); return; }
    // Marked first: an intent fires once, whatever happens to the send.
    if (markResumeFired(dueIntent.chatKey, dueIntent.limitId) && !resumeAfterLimit(kind)) {
      failResume(dueIntent.chatKey, dueIntent.limitId, t("mesaj hazırlanamadı"));
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dueIntent, activeLimit?.id, resumeReady, row, chat.sending, composerBusy, queueState.items.length, canSend, serverResume, serverResumePending]);
  // The person wrote something after the limit: the card's intent is no longer theirs to act on.
  useEffect(() => {
    if (!resumeChatKey || !resumeReady) return;
    dropSupersededResumes(resumeChatKey, activeLimit?.id ?? null, t("sohbete yeni mesaj yazıldı"));
  }, [activeLimit?.id, resumeChatKey, resumeReady]);
  // "Yeniden dene" / "Devam et" / "Şimdi devam et": the person asked, so only whether the chat can send matters.
  // The card's open intent is used up by it (it fires once).
  const resumeByHand = useCallback((kind: ResumeKind) => {
    if (!activeLimit || !canSend) return;
    const intent = resumeChatKey ? resumeIntents.find((entry) => entry.chatKey === resumeChatKey && entry.limitId === activeLimit.id) : undefined;
    if (intent && (isOpen(intent) || intent.status === "stale")) markResumeFired(intent.chatKey, intent.limitId);
    resumeAfterLimit(kind);
  }, [activeLimit, canSend, resumeAfterLimit, resumeChatKey, resumeIntents]);
  const probeUsage = useMemo(() => remote ? undefined
    : () => apiJson<AccountsUsage>("gateway", "GET", "/v1/accounts/usage?refresh=true", undefined, 8000), [remote]);

  const stopCurrentTurn = useCallback(() => {
    const key = queueKeyRef.current;
    if (autoDeliveryInFlightRef.current) stoppedDeliveryAttemptRef.current = autoDeliveryAttemptRef.current;
    stoppedQueueKeyRef.current = key;
    updateMessageQueue(key, { type: "pause" });
    chat.stop();
  }, [chat.stop]);

  const queuePrompt = useCallback((rawPrompt: string, skillIds: string[] = []) => {
    const prompt = rawPrompt.trim();
    if (!prompt || !chat.isQueueable()) return;
    const prepared = preparePrompt(skillIds, prompt);
    const queued = queuedMessage(prepared.text, attachmentDraft.takeReady());
    resetAutoDeliveryCounter();
    updateMessageQueue(queueKeyRef.current, {
      type: "enqueue", message: { id: crypto.randomUUID(), ...queued, skill_ids: prepared.skillIds },
    });
    editVersionRef.current += 1;
    setText("");
    setSelectedSkillIds([]);
  }, [attachmentDraft.takeReady, chat.isQueueable, preparePrompt, resetAutoDeliveryCounter]);

  const removeQueuedMessage = useCallback((id: string) => {
    const queued = getMessageQueueState(queueKeyRef.current).items.find((item) => item.id === id);
    if (queued?.delivery) return; // the running turn's process already has it
    updateMessageQueue(queueKeyRef.current, { type: "remove", id });
    if (!queued?.attachments?.length) return;
    const remainingQueue = getMessageQueueState(queueKeyRef.current).items;
    deleteAttachmentIds(queued.attachments.map((item) => item.id),
      transcriptAttachmentIds([...chat.items, ...remainingQueue]));
  }, [chat.items]);

  const sendNextQueuedMessage = useCallback(() => {
    const key = queueKeyRef.current;
    updateMessageQueue(key, { type: "resume" });
    void pumpQueue(key);
  }, [pumpQueue]);

  const updateComposerText = useCallback((value: string) => {
    editVersionRef.current += 1;
    setText(value);
    setSkillRemovalNotice(null);
  }, []);

  const addComposerSkill = useCallback((skill: DashboardSkill) => {
    if (!eligibleSkills.some((candidate) => candidate.id === skill.id)) return;
    selectedSkillSnapshotsRef.current.set(skill.id, skill);
    setSkillRemovalNotice(null);
    setSelectedSkillIds((currentIds) => {
      const currentSkills = currentIds.flatMap((id) => {
        const existing = skills.find((candidate) => candidate.id === id) ?? selectedSkillSnapshotsRef.current.get(id);
        return existing ? [existing] : [];
      });
      return addChatSkill(currentSkills, skill).map((entry) => entry.id);
    });
  }, [eligibleSkills, skills]);
  const removeComposerSkill = useCallback((skillId: string) => {
    selectedSkillSnapshotsRef.current.delete(skillId);
    setSkillRemovalNotice(null);
    setSelectedSkillIds((current) => current.filter((id) => id !== skillId));
  }, []);

  const sendPromptToChat = useCallback((prompt: string, skillIds: string[] = []) => {
    const prepared = preparePrompt(skillIds, prompt);
    const messageText = prepared.text;
    if (projectComposerOnly && chatProjectId != null && onProjectChatStart) {
      if (!target) return;
      // The linked repo must be resolved, or the first turn would run without its workdir.
      if (projectId != null && !project) return;
      const reservedAttachments = attachmentDraft.takeReady();
      const attachments = reservedAttachments.flatMap((item) => item.metadata ? [item.metadata] : []);
      const accepted = onProjectChatStart({ text: messageText, target, approvalMode, chatProjectId, projectId,
        ...(attachments.length ? { attachments } : {}), ...(prepared.skillIds.length ? { skillIds: prepared.skillIds } : {}) }, draftId);
      if (accepted) { setText(""); setSelectedSkillIds([]); }
      else attachmentDraft.restore(reservedAttachments);
      return;
    }
    const editVersion = editVersionRef.current;
    const conversationVersion = conversationVersionRef.current;
    const sendingScope = attachmentScopeKey;
    const reservedAttachments = attachmentDraft.takeReady();
    const attachmentMetadata = reservedAttachments.flatMap((item) => item.metadata ? [item.metadata] : []);
    // Capture durable references before useChatSession appends the optimistic user message.
    const reservation = reservePendingAttachments(pendingSendAttachmentsRef.current, sendingScope,
      reservedAttachments, transcriptAttachmentIdsRef.current);
    const restoreAttachments = (): boolean => {
      const currentReservation = [...pendingSendAttachmentsRef.current]
        .find(([, candidate]) => candidate === reservation)?.[0];
      if (reservedAttachments.length === 0) return true;
      if (!currentReservation) return false;
      if (currentReservation && !currentReservation.startsWith("draft:")) {
        pendingSendAttachmentsRef.current.delete(currentReservation);
      }
      if (currentReservation === attachmentScopeRef.current && reservedAttachments.length > 0) {
        attachmentDraft.restore(reservedAttachments);
        return true;
      }
      return false;
    };
    const restore = () => {
      if (editVersionRef.current !== editVersion || conversationVersionRef.current !== conversationVersion) return false;
      setText(prompt);
      setSelectedSkillIds(prepared.skillIds);
      return true;
    };
    setText("");
    setSelectedSkillIds([]);
    resetAutoDeliveryCounter();
    void sendMessage(messageText, restore, { attachments: attachmentMetadata, restoreAttachments,
      skillIds: prepared.skillIds })
      .then((result) => {
        if (!result.ok) {
          if (!result.persistenceFailed) restoreAttachments();
          return;
        }
        completePendingAttachments(pendingSendAttachmentsRef.current, reservation, attachmentMetadata.map(({ id }) => id));
      })
      .catch((error: unknown) => { console.warn("Mesaj gönderilemedi:", error); restore(); restoreAttachments(); });
  }, [attachmentDraft, attachmentScopeKey, chatProjectId, draftId, onProjectChatStart, project, projectComposerOnly, projectId,
    preparePrompt, resetAutoDeliveryCounter, sendMessage, target, approvalMode]);

  const quickChatAttachmentsReady = !quickChatSeed?.attachments?.length
    || (restoredQuickChatAttachmentId === quickChatSeed.id && attachmentsReady);
  const sendQuickChatHandoff = useCallback((prompt: string) =>
    sendPromptToChat(prompt, quickChatSeed?.skillIds ?? []), [quickChatSeed?.skillIds, sendPromptToChat]);
  useQuickChatTextHandoff(quickChatSeed, isQuickChatRoute,
    canSend && quickChatAttachmentsReady && chatSkillsStatus !== "loading", text,
    sendQuickChatHandoff, consumeQuickChatSubmission);

  const voiceTargetKey = target?.kind === "agent" ? `agent:${target.agent.id}`
    : target?.kind === "brand" ? `brand:${target.brand}:${target.accountId ?? ""}:${target.model ?? ""}` : "none";
  const liveVoiceSelection = sessionId === null ? `draft:${draftId}` : `session:${sessionId}`;
  const liveVoiceScopeTrackerRef = useRef<ReturnType<typeof createLiveVoiceScopeTracker> | null>(null);
  if (liveVoiceScopeTrackerRef.current === null) {
    liveVoiceScopeTrackerRef.current = createLiveVoiceScopeTracker(liveVoiceSelection);
  }
  const liveVoiceConversationScope = resolveLiveVoiceScope(liveVoiceScopeTrackerRef.current, liveVoiceSelection,
    chat.sameConversationTransition);
  const liveVoiceScopeKey = `${liveVoiceConversationScope}:${voiceScopeVersion}:${voiceTargetKey}:${project?.id ?? "none"}:${forkParent?.id ?? "none"}`;
  const liveVoiceEnabled = voiceControlsEnabled && !transferFrozen && paneFocused && !projectComposerOnly && voiceDictationSupported === true && Boolean(target);
  const liveVoice = useLiveVoice({
    enabled: liveVoiceEnabled,
    scopeKey: liveVoiceScopeKey,
    localeAgentId: target?.kind === "agent" ? target.agent.id : null,
    text,
    onTextChange: updateComposerText,
    canSend,
    canQueue,
    onSend: sendPromptToChat,
    onQueue: queuePrompt,
  });

  const startLiveVoice = useCallback(() => {
    liveReplyTrackingRef.current = beginLiveVoiceReplyTracking(chat.items);
    return liveVoice.start();
  }, [chat.items, liveVoice.start]);
  const composerLiveVoice = { ...liveVoice, start: startLiveVoice };
  const liveVoiceMode = liveVoiceComposerMode(composerLiveVoice);
  useQuickChatLiveVoiceHandoff(quickChatSeed, isQuickChatRoute,
    liveVoiceEnabled && Boolean(target), composerLiveVoice.start, consumeQuickChatSubmission);

  useEffect(() => {
    const tracking = liveReplyTrackingRef.current;
    if (!tracking) return;
    if (liveVoice.status === "idle") {
      endLiveVoiceReplyTracking(tracking);
      return;
    }
    const replies = selectLiveVoiceReplies(tracking, chat.items, {
      ready: liveVoice.status === "listening" || liveVoice.status === "speaking",
      readReplies: liveVoice.readReplies,
    });
    for (const reply of replies) {
      void liveVoice.speakReply(reply.text, reply.id).then((queued) => {
        finishLiveVoiceReplyAttempt(tracking, reply.id, queued);
      });
    }
  }, [chat.items, liveVoice.readReplies, liveVoice.speakReply, liveVoice.status]);

  useEffect(() => {
    if (!fork?.autoSend) return;
    const forkStartEditVersion = forkStartEditVersionRef.current;
    if (forkStartEditVersion?.draftId !== draftId) return;
    if (editVersionRef.current !== forkStartEditVersion.version) {
      if (onForkAutoSendStarted(draftId)) {
        const composerAttachments = forkAttachmentsForComposer(fork.attachments ?? []);
        if (composerAttachments.length > 0) attachmentDraft.restore(composerAttachments);
      }
      return;
    }
    if (!forkParent || !target || !canSend || chatSkillsStatus === "loading") return;
    if (text !== fork.prompt) return;
    if (!onForkAutoSendStarted(draftId)) return;
    const forkPromptData = preparePrompt(fork.skillIds ?? [], fork.prompt);
    const forkSkillIds = forkPromptData.skillIds;
    const editVersion = editVersionRef.current;
    const conversationVersion = conversationVersionRef.current;
    const forkAttachments = forkAttachmentsForComposer(fork.attachments ?? []);
    const reservation = reservePendingAttachments(pendingSendAttachmentsRef.current, attachmentScopeKey,
      forkAttachments, transcriptAttachmentIdsRef.current);
    const restoreForkAttachments = (): boolean => {
      const reservationScope = [...pendingSendAttachmentsRef.current]
        .find(([, candidate]) => candidate === reservation)?.[0];
      if (forkAttachments.length === 0) return true;
      if (!reservationScope) return false;
      if (!reservationScope.startsWith("draft:")) pendingSendAttachmentsRef.current.delete(reservationScope);
      if (reservationScope !== attachmentScopeRef.current) return false;
      attachmentDraft.restore(forkAttachments);
      return true;
    };
    const restore = () => {
      if (editVersionRef.current !== editVersion || conversationVersionRef.current !== conversationVersion) return false;
      setText(fork.prompt);
      setSelectedSkillIds(forkSkillIds);
      return true;
    };
    const forkPrompt = forkPromptData.text;
    setText("");
    setSelectedSkillIds([]);
    void sendMessage(forkPrompt, restore, { attachments: fork.attachments, restoreAttachments: restoreForkAttachments,
      skillIds: forkSkillIds })
      .then((result) => {
        if (!result.ok) {
          if (!result.persistenceFailed) restoreForkAttachments();
          return;
        }
        completePendingAttachments(pendingSendAttachmentsRef.current, reservation,
          (fork.attachments ?? []).map(({ id }) => id));
      })
      .catch((error: unknown) => {
        console.warn("Düzenlenen mesaj gönderilemedi:", error);
        restore();
        restoreForkAttachments();
      });
  }, [attachmentDraft, attachmentScopeKey, canSend, chatSkillsStatus, draftId, fork, forkParent,
    onForkAutoSendStarted, preparePrompt, sendMessage, text]);

  // Delivery is automatic; only a failed or stopped delivery waits for a manual "Gönder".
  const deliveryNeedsManual = pausedAutoDeliveryRef.current.has(deliveryRoomKey);
  const deliveryAckWaiting = pendingDeliveryAcksRef.current.get(deliveryRoomKey)?.failed === true;
  const visibleSubagentEvents = useMemo(() => deliveryAckWaiting ? [DELIVERY_ACK_WAITING_NOTICE] : [],
  [deliveryAckRevision, deliveryAckWaiting]);

  const [dictationBusy, setDictationBusy] = useState(false);
  const transferRevision = useRef(restoredTransfer?.scopeRevision ?? 0);
  transferRevision.current += 1;
  const transferExporter = useRef(() => createComposerTransferSeed({
    route: sessionId === null ? { page: "chat", sessionId: null, draftId } : { page: "chat", sessionId },
    scopeKey: workspaceScope, scopeRevision: transferRevision.current,
    composer: { text, skillIds: selectedSkillIds, projectId, chatProjectId: menuChatProjectId, target: target ? storedTarget(target) : null,
      env, approvalMode, planMode: permission.plan }, attachments: attachmentDraft.items,
  }));
  transferExporter.current = () => {
    if (chat.persistError) throw new Error(t("Sohbet kaydedilemediği için önce kaydetme hatasını çöz; kaynak geçmiş burada korunuyor."));
    if (dictationBusy || liveVoiceMode !== "idle") throw new Error(t("Ses işlemi tamamlandıktan sonra yeniden taşı."));
    if (queueState.items.length) throw new Error(t("Ayrı pencereye taşımadan önce kuyruktaki mesajları gönder veya kaldır."));
    return createComposerTransferSeed({
    route: sessionId === null ? { page: "chat", sessionId: null, draftId } : { page: "chat", sessionId },
    scopeKey: workspaceScope, scopeRevision: transferRevision.current,
    composer: { text, skillIds: selectedSkillIds, projectId, chatProjectId: menuChatProjectId, target: target ? storedTarget(target) : null,
      env, approvalMode, planMode: permission.plan }, attachments: attachmentDraft.items,
    });
  };
  useEffect(() => registerChatWindowSnapshot(workspaceScope, () => transferExporter.current()), [workspaceScope]);
  const queueBusy = queueState.items.length > 0 && !queueState.paused;
  useEffect(() => {
    setChatWindowBusy(workspaceScope, queueBusy, "queue");
    return () => setChatWindowBusy(workspaceScope, false, "queue");
  }, [workspaceScope, queueBusy]);
  const uiBusy = dictationBusy || attachmentDraft.items.some((item) => item.status === "uploading")
    || liveVoiceMode !== "idle" || capabilityChecking || attachmentCapabilityWaiting;
  useEffect(() => {
    setChatWindowBusy(workspaceScope, uiBusy, "composer");
    return () => setChatWindowBusy(workspaceScope, false, "composer");
  }, [workspaceScope, uiBusy]);

  const contextReport = useMemo(() => turnContextReport(chat.items), [chat.items]);
  const chatCompact = chat.compact;
  // A compaction that failed without a transcript entry says so briefly under the composer, in the chat it was
  // started from only.
  const [compactNotice, setCompactNotice] = useState<string | null>(null);
  useEffect(() => { setCompactNotice(null); }, [sessionId, draftId]);
  useEffect(() => {
    if (!compactNotice) return;
    const timer = setTimeout(() => setCompactNotice(null), COMPACT_NOTICE_MS);
    return () => clearTimeout(timer);
  }, [compactNotice]);
  const compactNow = useCallback(() => {
    const started = selectionRef.current;
    const stillHere = () => selectionRef.current.sessionId === started.sessionId && selectionRef.current.draftId === started.draftId;
    setCompactNotice(null);
    void chatCompact().then((result) => {
      if (result.notice && stillHere()) setCompactNotice(result.notice);
    }, (error: unknown) => {
      console.warn("Sıkıştırma başlatılamadı:", error);
      if (stillHere()) setCompactNotice(COMPACT_FAILED_TEXT);
    });
  }, [chatCompact]);
  const compactControl: ContextCompactControl = {
    disabledReason: compactDisabledReason({ hasCliSession: chat.hasCliSession && row !== null, brand: row?.brand,
      native: runsOnNativeLoop(row?.brand, catalog.providers),
      busy: chat.sending || chat.stopping || chat.saving, queued: queueState.items.length > 0,
      approvalWaiting, ready: canSend }),
    onCompact: compactNow,
  };
  const composer = <fieldset disabled={transferFrozen} className="m-0 min-w-0 border-0 p-0"><Composer contextReport={contextReport} compacting={chat.compacting} compact={compactControl} compactNotice={compactNotice} modelPickerRequest={modelPickerRequest} onOpenModelPicker={openModelPicker} voiceControlsEnabled={voiceControlsEnabled} onDictationBusyChange={setDictationBusy} paneFocused={paneFocused} env={env} text={text} onTextChange={updateComposerText}
    sending={chat.sending} stopping={chat.stopping} saving={chat.saving} canSend={canSend} canQueue={canQueue}
    permissionPreset={permission.preset} onPermissionPreset={permission.change} permissionPresetError={permission.error}
    planAvailable={planAvailable}
    target={target} agents={agents} catalog={catalog} locked={locked}
    liveVoiceEnabled={liveVoiceEnabled} liveVoice={composerLiveVoice} liveVoiceMode={liveVoiceMode}
    scopeKey={attachmentScopeKey} attachments={attachmentDraft.items} attachmentsReady={attachmentsReady}
    attachmentWarnings={attachmentWarnings} attachmentsRefused={attachmentsRefused} capabilityChecking={capabilityChecking}
    gatewayWaiting={attachmentCapabilityWaiting || attachmentDraft.gatewayWaiting}
    onAddFiles={(files) => {
      if (remote) { setRemoteAttachNotice(true); return; }
      void attachmentDraft.addFiles(files);
    }}
    onRemoveAttachment={attachmentDraft.remove}
    slashEnabled={!isQuickChatRoute} skills={eligibleSkills} selectedSkills={selectedSkills}
    selectedSkillIds={selectedSkillIds} onSkillSelect={addComposerSkill} onSkillRemove={removeComposerSkill}
    chatProjects={remote ? [] : chatProjects ?? []} chatProjectId={remote ? null : menuChatProjectId}
    refreshSkillsIfStale={refreshChatSkillsIfStale} skillRemovalNotice={skillRemovalNotice}
    onChatProjectSelect={onChatProjectChange
      ? (projectId) => onChatProjectChange(sessionId, draftId, projectId) : undefined}
    onNewChat={onNewChat}
    onTarget={(selection) => {
      if (isQuickChatRoute) setQuickChatTarget(selection);
      const stored = storedTarget(selection);
      setTargetPreference(stored);
      persistStoredTarget(stored);
    }} openSettings={openSettings} onSend={sendPromptToChat} onQueue={queuePrompt} onStop={stopCurrentTurn}
    placeholder={composerPlaceholder} /></fieldset>;

  if (projectComposerOnly) return <div className="w-full">
    <div className="mx-auto w-full max-w-[1000px] px-4">
      <ContextBar project={project} projects={projects} adhocWorkdir={null} branch={git.status?.branch ?? null}
        locked={initialProjectId != null} missingProject={chosenFolderGone} onProject={(selection) => setProjectId(selection?.id ?? null)} />
    </div>
    {composer}
  </div>;

  const startScreen = showWorkspaceStart({ savedSession: sessionId !== null, loading: chat.loading || !chat.selectionReady,
    sending: chat.sending, historyLoaded: chat.historyLoaded, items: chat.items });
  const showBackground = backgroundChoice.scene !== "none" && !isQuickChatRoute;
  const welcomeProjectName = chatProjects?.find((entry) => entry.id === menuChatProjectId)?.name ?? project?.name;
  // The heading names the chat project when there is one, else the folder project; its menu switches the same one.
  const welcomeProjectMenu: WelcomeProjectMenu | undefined = locked || remote || isQuickChatRoute ? undefined
    : menuChatProjectId == null ? { options: projects, selectedId: projectId, onSelect: setProjectId }
    : onChatProjectChange ? { options: chatProjects ?? [], selectedId: menuChatProjectId,
      onSelect: (id) => onChatProjectChange(sessionId, draftId, id) } : undefined;
  return <ChatPlanModeScopeProvider scope={workspaceScope}><main ref={mainRef} data-chat-pane="" className="relative flex min-h-0 min-w-0 flex-1 flex-row">
    <motion.div data-chat-start={startScreen || undefined} className={`flex min-h-0 min-w-0 flex-1 flex-col ${showBackground ? "relative isolate" : ""}`}
      initial={false} animate={{ "--chat-info-gutter": `${infoGutter}px` }} transition={{ duration: reducedPanelMotion ? 0 : .18 }}
      style={{ paddingLeft: CHAT_CENTER_GUTTER, paddingRight: `max(var(--chat-info-gutter, 0px), ${CHAT_CENTER_GUTTER})` }}>
      {showBackground && <ChatBackground working={chat.sending} conversation={!startScreen} />}
      {startScreen ? <div className="mx-auto flex min-h-0 w-full max-w-[1000px] flex-1 items-center justify-center overflow-y-auto px-4">
        {target?.kind === "agent" && sessionId === null && !fork
          ? <BotWelcome agent={target.agent} onPrompt={(prompt) => {
            updateComposerText(prompt);
            mainRef.current?.querySelector<HTMLTextAreaElement>("textarea")?.focus();
          }} />
          : <WorkspaceWelcome projectName={welcomeProjectName} projectMenu={welcomeProjectMenu} />}
      </div> : historyLoadFailed ? <div className="min-h-0 flex-1 overflow-y-auto px-4 py-6">
        <div className="mx-auto w-full max-w-[1000px] text-[13px]">
          <p role="alert" className="text-destructive">{shownNoticeText(chat.items.find((item) => item.kind === "error")?.text ?? "")
            || t("Sohbet yüklenemedi.")}</p>
          <button type="button" onClick={chat.retryLoad}
            className="mt-3 rounded-md bg-surface-raised px-3 py-1.5 text-foreground">{t("Tekrar dene")}</button>
        </div>
      </div> : <AttachmentEnvContext.Provider value={env}><ChatMessages historyReady={chat.selectionReady && (sessionId === null || chat.historyLoaded)} workspaceScope={workspaceScope} projectName={chatProjects?.find((entry) => entry.id === menuChatProjectId)?.name ?? project?.name} items={chat.items} loading={chat.loading || !chat.selectionReady} sending={chat.sending} compacting={chat.compacting} compactStartIds={chat.compactStartIds} turnStartedAt={chat.turnStartedAt}
        approvalPending={chat.approvalPending} assistant={assistant} canRetry={canSend}
        canEditMessages={!resultReadOnly && sessionId !== null && chat.historyLoaded && !chat.loading && !chat.sending}
        agents={agents} skills={skills} subagents={deliverySubagents} subagentEvents={visibleSubagentEvents}
        deliveryLimitReached={deliveryNeedsManual}
        deliveryDisabled={!autoDeliveryReady || autoDeliveryInFlightRef.current
          || pendingDeliveryAcksRef.current.has(deliveryRoomKey)}
        onDeliverPending={() => { void deliverPending(true); }}
        onOpenSubagents={onOpenSubagents}
        browserCard={chatBrowser.page && <BrowserCard browser={chatBrowser} place={browserPlace} />} computerCard={<ComputerCard computer={chatComputer} turnActive={chat.sending} />} subagentCards={setSubagentCards}
        onEditingChange={setEditingMessage}
        decideApproval={chat.decideApproval} onRetry={resendMessage}
        onFollowUp={(question) => resendMessage(question, [])} onOpenProjectSource={openChatProjectSource}
        onSelectionSend={selectionSendEnabled ? sendSelectionPrompt : undefined} onForkEdit={(items, prompt, attachments, skillIds) => {
          if (sessionId !== null && chat.historyLoaded && !chat.loading && !chat.sending) {
            onForkEdit(sessionId, items, prompt, attachments, skillIds);
          }
        }} onForkBranch={(items) => {
          if (sessionId !== null && chat.historyLoaded && !chat.loading && !chat.sending) onForkBranch(sessionId, items);
        }} forkNotice={forkContextNotice} /></AttachmentEnvContext.Provider>}
      <div data-chat-composer-dock="" className="mx-auto w-full max-w-[1000px] shrink-0 px-4 pb-6">
        {resultProjectKey && remoteResultProjectError && <p role="alert" className="mb-2 text-xs text-error">{remoteResultProjectError}</p>}
        {chat.persistError && <PersistErrorNotice error={chat.persistError} />}
        <MessageQueue state={queueState} onRemove={removeQueuedMessage}
          onSendNext={sendNextQueuedMessage} sendNextDisabled={chat.sending || chat.loading} />
        <SubagentApprovalStrip subagents={subagents.subagents} agents={agents} chat={row?.id}
          onView={(approval) => revealSubagentApproval(approval, mainRef.current, onOpenSubagents)} />
        <SubagentNoticeStrip subagents={subagents.subagents} agents={agents} onView={onOpenSubagents} />
        <GoalCard goal={chatGoal} />
        <WakeupStrip wakeup={chatWakeup} />
        <BrowserLarge browser={chatBrowser} place={browserPlace} approvalWaiting={approvalWaiting}
          subagents={subagents.subagents} agents={agents} assistantName={assistant.label} sessionId={sessionId} shown={paneFocused} cards={subagentCards} />
        <SubagentComputers subagents={subagents.subagents} agents={agents} sessionId={sessionId} shown={paneFocused} cards={subagentCards} />
        {liveVoiceMode === "idle" && <ContextBar project={project} projects={remote ? NO_PROJECTS : projects} adhocWorkdir={remote ? null : contextRow?.adhoc_workdir ?? null}
          branch={git.status?.branch ?? null} locked={locked} missingProject={missingProject}
          onProject={(selection) => setProjectId(selection?.id ?? null)}
          environment={projectComposerOnly || chatProjectId != null || isQuickChatRoute ? undefined : {
            value: env, servers: serverList?.servers ?? [], locked: chat.sending,
            onChange: (next) => setDraftEnvs((current) => ({ ...current, [draftId]: next })),
            onSignIn: () => openSettings("general"),
          }} />}
        {activeLimit && !chat.sending && !chat.loading && serverResume && <UsageLimitServerDock key={`${queueKey}:${activeLimit.id}`}
          target={env} limit={activeLimit} brand={assistant.brand} live={liveLimit?.id === activeLimit.id}
          observedAt={liveLimit?.id === activeLimit.id ? liveLimit.at : new Date()} canSend={canSend} onResume={resumeByHand}
          onChangeModel={locked ? undefined : openModelPicker}
          onFired={(turnId) => recoverChatTurns(row ? [row] : [])
            .then(() => catchUpServerResumes(row ? [row] : [], { only: turnId }))} />}
        {activeLimit && !chat.sending && !chat.loading && !serverResume && !serverResumePending && <UsageLimitDock key={`${queueKey}:${activeLimit.id}`}
          chatKey={resumeChatKey} limit={activeLimit} brand={assistant.brand} live={liveLimit?.id === activeLimit.id}
          observedAt={liveLimit?.id === activeLimit.id ? liveLimit.at : new Date()} fullAuto={approvalMode === "full_auto"}
          canSend={canSend} onResume={resumeByHand} autoStart={!limitWasServerOwned(activeLimit.id)}
          probeUsage={probeUsage} onChangeModel={locked ? undefined : openModelPicker} accountMove={accountMove} />}
        {resultReadOnly ? <div className="space-y-2 text-sm">{row && <ResultReviewNote cliSessionId={row.cli_session_id} items={chat.items} env={env} onOpenReview={onOpenReview} />}<p>{t("Bu sonuç sohbeti salt okunur.")}</p><button type="button" className="rounded-sm border border-panel-border px-3 py-2 disabled:opacity-40" disabled={!chat.historyLoaded || !chat.items.some((item) => item.kind === "text")} onClick={() => { if (sessionId !== null) onResultContinue?.(sessionId, chat.items.filter((item) => item.kind === "text").map((item) => item.text ?? "").join("\n")); }}>{t("Bu sonuçla sohbet başlat")}</button></div> : composer}
      </div>
    </motion.div>
    {subagentsOverlayOpen && mainWidth < RIGHT_PANEL_BREAKPOINT && <div role="dialog" aria-modal="true" aria-label={t("Yardımcı botlar")}
      className="absolute inset-0 z-20 overflow-hidden bg-background p-3">
      <aside className="h-full overflow-y-auto rounded-2xl border border-panel-border bg-card p-4 text-foreground">
        <SubagentsView data={subagents} status={subagentsStatus} agents={agents} onClose={() => setSubagentsOverlayOpen(false)}
          onRefresh={refreshSubagents} openAgentId={subagentsOpenAgentId}
          onOpenAgentHandled={clearSubagentsOpenAgentId} />
      </aside>
    </div>}
    <WorkspaceRightPanel open={paneFocused && rightPanelOpen} expanded={subagentsExpanded}>
      <ChatRightPanel key={`${sessionId ?? "draft"}:${draftId}`}
        workdir={workdir} project={project} git={git} agentId={panelAgentId} agents={agents}
        subagents={subagents} subagentsStatus={subagentsStatus} showSubagents={subagentsExpanded}
        sources={agentSources} onOpenCustomize={onOpenCustomize} onExpandedChange={setSubagentsExpanded}
        onSubagentsRefresh={refreshSubagents} subagentsOpenAgentId={subagentsOpenAgentId}
        onSubagentOpenHandled={clearSubagentsOpenAgentId} />
    </WorkspaceRightPanel>
  </main></ChatPlanModeScopeProvider>;
}
