import type { ApprovalMode } from "@/lib/api";
import { newChatRoute } from "@/components/app/chat-deletion";
import type { ChatTarget } from "@/components/app/model-picker";

export interface QuickChatSubmission {
  id: number;
  text: string;
  target: ChatTarget;
  skillIds?: string[];
  liveVoice?: boolean;
  approvalMode?: ApprovalMode;
}

export type QuickChatDraft = Omit<QuickChatSubmission, "id">;

export function quickChatSubmissionForDraft<T extends { id: number }>(
  submission: T | null,
  draftId: number | undefined,
): T | null {
  return submission?.id === draftId ? submission : null;
}

export function canShowQuickChatLiveVoice(
  dictationSupported: boolean | null,
  target: ChatTarget | null,
  text: string,
): boolean {
  return dictationSupported === true && target !== null && text.trim().length === 0;
}

export function resolveQuickChatTarget(
  isQuickChatRoute: boolean,
  quickChatTarget: ChatTarget | null,
  fallbackTarget: ChatTarget | null,
): ChatTarget | null {
  return isQuickChatRoute && quickChatTarget ? quickChatTarget : fallbackTarget;
}

export function claimQuickChatLiveVoiceStart(
  startedSubmissionIds: Set<number>,
  submission: QuickChatSubmission | null,
  isQuickChatRoute: boolean,
  liveVoiceEnabled: boolean,
): boolean {
  if (!submission?.liveVoice || !isQuickChatRoute || submission.text.trim() || !liveVoiceEnabled
    || startedSubmissionIds.has(submission.id)) return false;
  startedSubmissionIds.add(submission.id);
  return true;
}

export function createQuickChatHandoff(
  submission: QuickChatDraft,
  draftId: number,
) {
  return {
    route: newChatRoute(draftId),
    submission: { ...submission, id: draftId },
  };
}

export function runQuickChatHandoff(
  submission: QuickChatDraft,
  draftId: number,
  approve: (route: ReturnType<typeof newChatRoute>, action: () => void) => boolean,
  onAccepted: (handoff: ReturnType<typeof createQuickChatHandoff>) => void,
  onRejected: () => void,
): boolean {
  const handoff = createQuickChatHandoff(submission, draftId);
  const accepted = approve(handoff.route, () => onAccepted(handoff));
  if (!accepted) onRejected();
  return accepted;
}

export function sendQuickChatDraft(
  text: string,
  ready: boolean,
  send: (prompt: string) => void,
): boolean {
  const prompt = text.trim();
  if (!ready || !prompt) return false;
  send(prompt);
  return true;
}
