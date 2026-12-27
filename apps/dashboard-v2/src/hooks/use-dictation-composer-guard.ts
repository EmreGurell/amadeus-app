import { useCallback, useRef, useState, type KeyboardEvent } from "react";
import { dictationBlocksComposerSubmission } from "@/lib/dictation-state.mjs";

export function useDictationComposerGuard() {
  const [blocked, setBlocked] = useState(false);
  const blockedRef = useRef(false);

  const update = useCallback((pending: boolean, active: boolean, finishing: boolean) => {
    const nextBlocked = dictationBlocksComposerSubmission(pending, active, finishing);
    blockedRef.current = nextBlocked;
    setBlocked(nextBlocked);
  }, []);

  const canSubmit = useCallback(() => !blockedRef.current, []);
  const preventEnter = useCallback((event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (!blockedRef.current || event.key !== "Enter" || event.shiftKey) return false;
    event.preventDefault();
    return true;
  }, []);

  return { blocked, update, canSubmit, preventEnter };
}
