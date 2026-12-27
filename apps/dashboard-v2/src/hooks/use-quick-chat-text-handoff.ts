import { useEffect, useRef } from "react";
import { sendQuickChatDraft, type QuickChatSubmission } from "@/lib/quick-chat-flow";

export function useQuickChatTextHandoff(
  submission: QuickChatSubmission | null,
  isQuickChatRoute: boolean,
  ready: boolean,
  editorText: string,
  send: (prompt: string) => void,
  onConsumed?: (submissionId: number) => void,
): void {
  const sentSubmissionIds = useRef(new Set<number>());
  const abandonedSubmissionIds = useRef(new Set<number>());
  const activeSubmissionId = useRef<number | null>(null);

  useEffect(() => {
    if (!submission) return;
    if (!isQuickChatRoute) {
      if (activeSubmissionId.current === submission.id) {
        activeSubmissionId.current = null;
        abandonedSubmissionIds.current.add(submission.id);
      }
      return;
    }

    activeSubmissionId.current = submission.id;
    if (submission.liveVoice || abandonedSubmissionIds.current.has(submission.id)
      || sentSubmissionIds.current.has(submission.id)) return;
    if (editorText !== submission.text) {
      abandonedSubmissionIds.current.add(submission.id);
      return;
    }
    if (!sendQuickChatDraft(submission.text, ready, send)) return;
    sentSubmissionIds.current.add(submission.id);
    onConsumed?.(submission.id);
  }, [editorText, isQuickChatRoute, onConsumed, ready, send, submission]);
}
