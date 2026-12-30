import { useCallback, useEffect, useRef, useState } from "react";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import type { DashboardSkill } from "@/lib/api";
import { signInToConnection } from "@/lib/connection-sign-in";
import { t } from "@amadeus/chat-core/i18n";

/** A dialog's browser sign-in: one at a time, ended with the dialog. `saving`: it can no longer be cancelled. */
export function useConnectionSignIn() {
  const [state, setState] = useState<"idle" | "waiting" | "saving">("idle");
  const [error, setError] = useState<string | null>(null);
  const attempt = useRef<(() => void) | null>(null);
  const cancel = useCallback(() => {
    attempt.current?.();
    attempt.current = null;
    setState("idle");
    setError(null);
  }, []);
  useEffect(() => () => attempt.current?.(), []);

  const start = async (url: string, save: Parameters<typeof signInToConnection>[1], name: string): Promise<DashboardSkill | null> => {
    if (attempt.current) return null;
    const current = signInToConnection(url, save, () => { if (attempt.current === current.cancel) setState("saving"); });
    attempt.current = current.cancel;
    setState("waiting");
    setError(null);
    // Cancelled or started again meanwhile: the answer is no longer this dialog's.
    const mine = () => attempt.current === current.cancel;
    try {
      const result = await current.result;
      if (result.status === "saved") return result.skill;
      if (mine() && result.status !== "cancelled") setError(result.status === "denied" ? t("{name} girişi iptal edildi.", { name }) : t("Girişin süresi doldu. Yeniden dene."));
    } catch (cause) {
      if (mine()) setError(typeof cause === "string" ? cause : errorMessage(cause));
    } finally {
      if (mine()) { attempt.current = null; setState("idle"); }
    }
    return null;
  };
  return { waiting: state !== "idle", saving: state === "saving", error, start, cancel };
}
