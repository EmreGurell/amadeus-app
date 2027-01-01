import { useCallback, useEffect, useRef, useState } from "react";
import {
  fetchChannel, isMissingEndpoint, phoneErrorMessage, removeChannel, saveChannel, testChannel, testResultText,
  type ApnsInput, type PushChannel, type TelegramInput,
} from "@/lib/phone-notifications";
import { t } from "@amadeus/chat-core/i18n";

export type PushChannelState<S> =
  | { kind: "loading" }
  | { kind: "missing" }
  | { kind: "error"; message: string }
  | { kind: "ready"; value: S };

export type Note = { tone: "ok" | "error"; text: string } | null;

// One phone-notification channel: its status, and save / test / remove with one action at a time (the buttons lock while it runs).
export function usePushChannel<S>(channel: PushChannel, env?: string) {
  const [state, setState] = useState<PushChannelState<S>>({ kind: "loading" });
  const [busy, setBusy] = useState<null | "save" | "test" | "remove">(null);
  const [note, setNote] = useState<Note>(null);
  const mounted = useRef(true);
  const running = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const load = useCallback(async () => {
    try {
      const value = await fetchChannel<S>(channel, env);
      if (mounted.current) setState({ kind: "ready", value });
    } catch (error) {
      if (!mounted.current) return;
      // A backend that predates the endpoints has nothing to show.
      setState(isMissingEndpoint(error) ? { kind: "missing" } : { kind: "error", message: phoneErrorMessage(error, t("Durum alınamadı.")) });
    }
  }, [channel, env]);
  useEffect(() => { void load(); }, [load]);

  const run = useCallback(async (kind: "save" | "test" | "remove", work: () => Promise<Note>): Promise<boolean> => {
    if (running.current) return false;
    running.current = true;
    setBusy(kind);
    setNote(null);
    let ok = false;
    try {
      const result = await work();
      ok = result?.tone !== "error";
      if (mounted.current) setNote(result);
    } catch (error) {
      if (mounted.current) setNote({ tone: "error", text: phoneErrorMessage(error, t("İşlem yapılamadı.")) });
    } finally {
      running.current = false;
      if (mounted.current) setBusy(null);
    }
    return ok;
  }, []);

  // The caller clears its fields as soon as this resolves true; the secret is never kept here.
  const save = useCallback((body: TelegramInput | ApnsInput) => run("save", async () => {
    const value = await saveChannel<S>(channel, body, env);
    if (mounted.current) setState({ kind: "ready", value });
    return { tone: "ok", text: t("Kaydedildi.") };
  }), [channel, env, run]);

  const test = useCallback(() => run("test", async () => {
    const result = await testChannel(channel, env);
    // A test can revive or break the channel: show what the server thinks now.
    await load();
    return { tone: result.ok ? "ok" : "error", text: testResultText(channel, result) };
  }), [channel, env, load, run]);

  const remove = useCallback(() => run("remove", async () => {
    await removeChannel(channel, env);
    await load();
    return { tone: "ok", text: t("Kaldırıldı.") };
  }), [channel, env, load, run]);

  return { state, busy, note, save, test, remove, reload: load };
}
