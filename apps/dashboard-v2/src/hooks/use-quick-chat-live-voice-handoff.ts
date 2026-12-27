import { useEffect, useRef } from "react";
import { claimQuickChatLiveVoiceStart, type QuickChatSubmission } from "@/lib/quick-chat-flow";

export function useQuickChatLiveVoiceHandoff(
  submission: QuickChatSubmission | null,
  isQuickChatRoute: boolean,
  liveVoiceEnabled: boolean,
  start: () => unknown,
  onConsumed?: (submissionId: number) => void,
): void {
  const startedSubmissionIds = useRef(new Set<number>());

  useEffect(() => {
    if (!submission || !claimQuickChatLiveVoiceStart(startedSubmissionIds.current,
      submission, isQuickChatRoute, liveVoiceEnabled)) return;
    onConsumed?.(submission.id);
    void start();
  }, [isQuickChatRoute, liveVoiceEnabled, onConsumed, start, submission]);
}
