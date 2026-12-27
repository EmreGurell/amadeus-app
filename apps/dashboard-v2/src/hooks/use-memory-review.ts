import { useCallback, useEffect, useRef, useState } from "react";
import { fetchMemoryReview, memoryReviewErrorText, saveMemoryReviewEnabled, undoMemoryReviewChange, type MemoryReviewView } from "@/lib/memory-review";
import { t } from "@amadeus/chat-core/i18n";

export type MemoryReviewState =
  | { kind: "loading" }
  | { kind: "missing" }
  | { kind: "error" }
  | { kind: "ready"; value: MemoryReviewView };

export function useMemoryReview() {
  const [state, setState] = useState<MemoryReviewState>({ kind: "loading" });
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const mounted = useRef(true);
  const busy = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const load = useCallback(async () => {
    setState({ kind: "loading" });
    try {
      const value = await fetchMemoryReview();
      if (mounted.current) setState({ kind: "ready", value });
    } catch (failure) {
      // A gateway that predates the feature, or runs with it off, has no route.
      const missing = (failure as { status?: number }).status === 404;
      if (mounted.current) setState(missing ? { kind: "missing" } : { kind: "error" });
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  // One write at a time: controls lock while it runs and a click that slips through is dropped.
  const run = useCallback(async (call: () => Promise<MemoryReviewView>, fallback: string) => {
    if (busy.current) return;
    busy.current = true;
    setSaving(true);
    setError(null);
    try {
      const value = await call();
      if (mounted.current) setState({ kind: "ready", value });
    } catch (failure) {
      if (mounted.current) setError(memoryReviewErrorText(failure, fallback));
    } finally {
      busy.current = false;
      if (mounted.current) setSaving(false);
    }
  }, []);

  const setEnabled = useCallback((enabled: boolean) => run(() => saveMemoryReviewEnabled(enabled), t("Kaydedilemedi, tekrar dene.")), [run]);
  const undo = useCallback((id: string) => run(() => undoMemoryReviewChange(id), t("Geri alınamadı, tekrar dene.")), [run]);

  return { state, saving, error, setEnabled, undo, reload: load };
}
