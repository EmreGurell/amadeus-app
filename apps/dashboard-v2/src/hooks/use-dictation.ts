import { invoke } from "@tauri-apps/api/core";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";
import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson } from "@/lib/api";
import { isTauriRuntime } from "@/hooks/use-voice-dictation-support";
import {
  appendLevelSample,
  canSendFinishedDictation,
  cancelTranscript,
  createTranscriptState,
  DICTATION_LEVEL_WINDOW_SIZE,
  matchesDictationSession,
  transcriptText,
  updateTranscript,
  type DictationSessionToken,
  type TranscriptState,
} from "@/lib/dictation-state.mjs";
import { t, tServer } from "@amadeus/chat-core/i18n";

interface VoiceSettingsResponse {
  general?: { language?: unknown };
}

interface DictationEvent {
  sessionId?: string;
  state?: string;
  engine?: string;
  fallback?: boolean;
  level?: number;
  text?: string;
  final?: boolean;
  error?: string;
}

interface FinishedDictation extends DictationSessionToken {
  text: string;
  incomplete?: boolean;
}

const INCOMPLETE_DICTATION_WARNING = t("Diktenin son kısmı alınamamış olabilir, metni kontrol et.");

interface UseDictationOptions {
  text: string;
  onTextChange: (text: string) => void;
  disabled: boolean;
  scopeKey: string;
}

function errorMessage(error: unknown): string {
  if (typeof error === "string") return tServer(error);
  if (error instanceof Error) return error.message;
  return String(error);
}

export function useDictation({ text, onTextChange, disabled, scopeKey }: UseDictationOptions) {
  const [active, setActive] = useState(false);
  const [pending, setPending] = useState(false);
  const [finishing, setFinishing] = useState(false);
  const [transcribing, setTranscribing] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [warning, setWarning] = useState<string | null>(null);
  const [fallbackNotice, setFallbackNotice] = useState<string | null>(null);
  const [levels, setLevels] = useState<number[]>(() => Array(DICTATION_LEVEL_WINDOW_SIZE).fill(0));
  const sessionIdRef = useRef<string | null>(null);
  const completedSessionRef = useRef<DictationSessionToken | null>(null);
  const finishingSessionRef = useRef<string | null>(null);
  const transcriptRef = useRef<TranscriptState>(createTranscriptState(text));
  const finalEventsRef = useRef<string[]>([]);
  const unlistenRef = useRef<UnlistenFn | null>(null);
  const generationRef = useRef(0);
  const busyRef = useRef(false);
  const activeRef = useRef(false);
  const textRef = useRef(text);
  const onTextChangeRef = useRef(onTextChange);
  const disabledRef = useRef(disabled);
  const scopeRef = useRef(scopeKey);
  textRef.current = text;
  onTextChangeRef.current = onTextChange;
  disabledRef.current = disabled;

  const removeListener = useCallback(() => {
    unlistenRef.current?.();
    unlistenRef.current = null;
  }, []);

  const clearSession = useCallback((preserveFinishing = false) => {
    sessionIdRef.current = null;
    activeRef.current = false;
    removeListener();
    setActive(false);
    setPending(false);
    setTranscribing(false);
    if (!preserveFinishing) setFinishing(false);
    setInstalling(false);
  }, [removeListener]);

  const handleEvent = useCallback((payload: DictationEvent, expectedSessionId: string) => {
    if (sessionIdRef.current !== expectedSessionId
      || !matchesDictationSession(payload, expectedSessionId)) return;

    if (payload.error) {
      const failedSessionId = sessionIdRef.current;
      clearSession(finishingSessionRef.current === expectedSessionId);
      setError(payload.error);
      if (failedSessionId) {
        void invoke("voice_dictate_cancel", { sessionId: failedSessionId }).catch((cancelError: unknown) => {
          console.warn("Hatalı dikte süreci kapatılamadı:", cancelError);
        });
      }
      return;
    }

    if (payload.fallback === true) {
      setFallbackNotice(t("Whisper modeli yok, dikte Apple ile çalışıyor."));
    }
    if (payload.state === "transcribing") setTranscribing(true);
    if (payload.state === "installing") setInstalling(true);
    if (typeof payload.level === "number" && Number.isFinite(payload.level)) {
      setLevels((current) => appendLevelSample(current, payload.level ?? 0));
      setInstalling(false);
    }
    if (typeof payload.text === "string" && typeof payload.final === "boolean") {
      const updated = updateTranscript(transcriptRef.current, payload.text, payload.final);
      transcriptRef.current = updated.state;
      textRef.current = updated.text;
      onTextChangeRef.current(updated.text);
      if (payload.final) finalEventsRef.current.push(payload.text);
      setInstalling(false);
    }
  }, [clearSession]);

  const start = useCallback(async () => {
    if (busyRef.current || activeRef.current || disabledRef.current) return;
    setError(null);
    setWarning(null);
    setFallbackNotice(null);
    setTranscribing(false);
    if (!isTauriRuntime()) {
      setError(t("Dikte yalnızca Amadeus masaüstü uygulamasında kullanılabilir."));
      return;
    }

    busyRef.current = true;
    setPending(true);
    const generation = ++generationRef.current;
    completedSessionRef.current = null;
    let localSessionId: string | null = null;
    let nativeStartAttempted = false;
    try {
      let locale = "tr-TR";
      try {
        const settings = await apiJson<VoiceSettingsResponse>("backend", "GET", "/voice-settings");
        const configuredLocale = settings.general?.language;
        if (typeof configuredLocale === "string" && configuredLocale.trim()) locale = configuredLocale;
      } catch {
        locale = "tr-TR";
      }
      if (generationRef.current !== generation) return;

      const queuedEvents: DictationEvent[] = [];
      const unlisten = await listen<DictationEvent>("voice-dictation", (event) => {
        if (localSessionId === null) {
          queuedEvents.push(event.payload);
          return;
        }
        handleEvent(event.payload, localSessionId);
      });
      unlistenRef.current = unlisten;
      if (generationRef.current !== generation) {
        removeListener();
        return;
      }

      transcriptRef.current = createTranscriptState(textRef.current);
      finalEventsRef.current = [];
      setLevels(Array(DICTATION_LEVEL_WINDOW_SIZE).fill(0));
      nativeStartAttempted = true;
      localSessionId = await invoke<string>("voice_dictate_start", { locale });
      if (generationRef.current !== generation) {
        removeListener();
        await invoke("voice_dictate_cancel", { sessionId: localSessionId });
        return;
      }
      sessionIdRef.current = localSessionId;
      activeRef.current = true;
      setActive(true);
      for (const payload of queuedEvents) handleEvent(payload, localSessionId);
    } catch (startError) {
      if (generationRef.current === generation) {
        clearSession();
        setError(errorMessage(startError));
        if (nativeStartAttempted && localSessionId) {
          void invoke("voice_dictate_cancel", { sessionId: localSessionId }).catch((cancelError: unknown) => {
            console.warn("Başlatılamayan dikte süreci kapatılamadı:", cancelError);
          });
        }
      }
    } finally {
      busyRef.current = false;
      if (generationRef.current === generation) setPending(false);
    }
  }, [clearSession, handleEvent, removeListener]);

  const finish = useCallback(async (): Promise<FinishedDictation | null> => {
    const sessionId = sessionIdRef.current;
    if (!sessionId || finishingSessionRef.current === sessionId) return null;
    const generation = generationRef.current;
    finishingSessionRef.current = sessionId;
    setFinishing(true);
    try {
      const result = await invoke<{ finals?: string[]; incomplete?: boolean }>("voice_dictate_stop", { sessionId });
      if (generationRef.current !== generation || sessionIdRef.current !== sessionId) return null;
      const finals = Array.isArray(result?.finals) ? result.finals : [];
      for (const finalText of finals.slice(finalEventsRef.current.length)) {
        const updated = updateTranscript(transcriptRef.current, finalText, true);
        transcriptRef.current = updated.state;
        textRef.current = updated.text;
        onTextChangeRef.current(updated.text);
        finalEventsRef.current.push(finalText);
      }
      const finalText = transcriptText(transcriptRef.current);
      textRef.current = finalText;
      if (result?.incomplete === true) {
        completedSessionRef.current = null;
        setWarning(INCOMPLETE_DICTATION_WARNING);
        clearSession(true);
        return { sessionId, generation, text: finalText, incomplete: true };
      }
      completedSessionRef.current = { sessionId, generation };
      clearSession(true);
      return { sessionId, generation, text: finalText };
    } catch (stopError) {
      if (generationRef.current === generation && sessionIdRef.current === sessionId) {
        setError(t("Dikte durdurulamadı: {errorMessage}", { errorMessage: errorMessage(stopError) }));
        clearSession(true);
        void invoke("voice_dictate_cancel", { sessionId }).catch((cancelError: unknown) => {
          console.warn("Dikte süreci sonlandırılamadı:", cancelError);
        });
      }
      return null;
    } finally {
      if (finishingSessionRef.current === sessionId) {
        finishingSessionRef.current = null;
        setFinishing(false);
      }
    }
  }, [clearSession]);

  const claimFinishedSessionForSend = useCallback((finished: FinishedDictation) => {
    if (!canSendFinishedDictation(finished, generationRef.current, completedSessionRef.current)) {
      return false;
    }
    completedSessionRef.current = null;
    return true;
  }, []);

  const cancel = useCallback(async () => {
    const sessionId = sessionIdRef.current;
    const previousText = cancelTranscript(transcriptRef.current);
    generationRef.current += 1;
    completedSessionRef.current = null;
    busyRef.current = false;
    clearSession();
    transcriptRef.current = createTranscriptState(previousText);
    textRef.current = previousText;
    onTextChangeRef.current(previousText);
    setError(null);
    setWarning(null);
    if (!sessionId) return;
    try {
      await invoke("voice_dictate_cancel", { sessionId });
    } catch (cancelError) {
      setError(t("Dikte iptal edilemedi: {errorMessage}", { errorMessage: errorMessage(cancelError) }));
    }
  }, [clearSession]);

  const dispose = useCallback(() => {
    const sessionId = sessionIdRef.current;
    generationRef.current += 1;
    completedSessionRef.current = null;
    busyRef.current = false;
    sessionIdRef.current = null;
    activeRef.current = false;
    removeListener();
    if (sessionId) {
      void invoke("voice_dictate_cancel", { sessionId }).catch((cancelError: unknown) => {
        console.warn("Ekran kapanırken dikte süreci sonlandırılamadı:", cancelError);
      });
    }
  }, [removeListener]);

  const disposeRef = useRef(dispose);
  disposeRef.current = dispose;
  useEffect(() => () => disposeRef.current(), []);
  useEffect(() => {
    if (scopeRef.current === scopeKey) return;
    scopeRef.current = scopeKey;
    disposeRef.current();
    setActive(false);
    setPending(false);
    setFinishing(false);
    setInstalling(false);
    setTranscribing(false);
    setError(null);
    setWarning(null);
    setFallbackNotice(null);
  }, [scopeKey]);

  return {
    active,
    pending,
    finishing,
    transcribing,
    installing,
    error,
    warning,
    fallbackNotice,
    levels,
    start,
    finish,
    claimFinishedSessionForSend,
    cancel,
  };
}
