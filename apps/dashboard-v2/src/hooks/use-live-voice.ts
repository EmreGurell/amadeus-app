import { invoke } from "@tauri-apps/api/core";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";
import { useCallback, useEffect, useRef, useState } from "react";
import { apiJson } from "@/lib/api";
import { isTauriRuntime } from "@/hooks/use-voice-dictation-support";
import {
  applyLiveVoiceEvent,
  createLiveVoiceState,
  endLiveVoice,
  interruptLiveReply,
  routeLiveUtterance,
  setLiveVoiceMuted,
  setLiveVoiceReadReplies,
  setLiveVoiceSession,
  shouldSpeakLiveReply,
  startLiveVoice,
  type LiveVoiceState,
} from "@/lib/live-voice-state.mjs";
import {
  defaultVoiceSettings,
  normalizeVoiceSettings,
  resolveVoice,
  speechSegments,
  textForSpeech,
  type VoiceChoice,
} from "@/lib/voice-settings.mjs";
import { t, tServer } from "@amadeus/chat-core/i18n";

interface LiveVoiceEvent {
  sessionId?: string;
  ready?: boolean;
  state?: string;
  source?: "mic" | "speech";
  level?: number;
  speaking?: boolean;
  speech?: string;
  barge_in?: boolean;
  utterance_text?: string;
  dropped_utterances?: number;
  fallback?: boolean;
  error?: string;
}

interface LiveVoiceOptions {
  enabled: boolean;
  scopeKey: string;
  localeAgentId: string | null;
  text: string;
  onTextChange: (text: string) => void;
  canSend: boolean;
  canQueue: boolean;
  onSend: (text: string) => void;
  onQueue: (text: string) => void;
}

export interface LiveVoiceController extends LiveVoiceState {
  pending: boolean;
  stopping: boolean;
  start: () => Promise<void>;
  stop: () => Promise<void>;
  toggleMicrophone: () => Promise<void>;
  toggleReadReplies: () => Promise<void>;
  speakReply: (text: string, replyId: string) => Promise<boolean>;
}

function errorMessage(error: unknown): string {
  if (typeof error === "string") return tServer(error);
  if (error instanceof Error) return error.message;
  return String(error);
}

export function useLiveVoice({ enabled, scopeKey, localeAgentId, text, onTextChange, canSend, canQueue,
  onSend, onQueue }: LiveVoiceOptions): LiveVoiceController {
  const [state, setState] = useState<LiveVoiceState>(createLiveVoiceState);
  const [pending, setPending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const stateRef = useRef(state);
  const enabledRef = useRef(enabled);
  const localeAgentRef = useRef(localeAgentId);
  const textRef = useRef(text);
  const canSendRef = useRef(canSend);
  const canQueueRef = useRef(canQueue);
  const onTextChangeRef = useRef(onTextChange);
  const onSendRef = useRef(onSend);
  const onQueueRef = useRef(onQueue);
  const sessionIdRef = useRef<string | null>(null);
  const speakingReplyIdRef = useRef<string | null>(null);
  const unlistenRef = useRef<UnlistenFn | null>(null);
  const queuedEventsRef = useRef<LiveVoiceEvent[]>([]);
  const choiceRef = useRef<VoiceChoice>(defaultVoiceSettings().general);
  const generationRef = useRef(0);
  const busyRef = useRef(false);
  const stoppingRef = useRef(false);
  const scopeRef = useRef(scopeKey);
  const previousScopeRef = useRef(scopeKey);

  stateRef.current = state;
  enabledRef.current = enabled;
  localeAgentRef.current = localeAgentId;
  textRef.current = text;
  canSendRef.current = canSend;
  canQueueRef.current = canQueue;
  onTextChangeRef.current = onTextChange;
  onSendRef.current = onSend;
  onQueueRef.current = onQueue;
  scopeRef.current = scopeKey;

  const updateState = useCallback((next: LiveVoiceState) => {
    stateRef.current = next;
    setState(next);
  }, []);

  const clearListener = useCallback(() => {
    unlistenRef.current?.();
    unlistenRef.current = null;
    queuedEventsRef.current = [];
  }, []);

  const stopNative = useCallback(async (sessionId: string) => {
    try { await invoke("voice_live_stop", { sessionId }); }
    catch (error) { console.warn("Canlı ses süreci kapatılamadı:", error); }
  }, []);

  const stop = useCallback(async () => {
    if (stoppingRef.current) return;
    generationRef.current += 1;
    busyRef.current = false;
    const sessionId = sessionIdRef.current;
    speakingReplyIdRef.current = null;
    setPending(false);
    if (!sessionId) {
      clearListener();
      updateState(endLiveVoice(stateRef.current));
      return;
    }
    stoppingRef.current = true;
    setStopping(true);
    let error: string | null = null;
    let dropped = 0;
    try {
      const result = await invoke<{ dropped_utterances: number }>("voice_live_stop", { sessionId });
      dropped = Number.isSafeInteger(result.dropped_utterances) && result.dropped_utterances >= 0
        ? Math.max(result.dropped_utterances, stateRef.current.droppedUtterances)
        : stateRef.current.droppedUtterances;
    }
    catch (stopError) {
      error = errorMessage(stopError);
      dropped = stateRef.current.droppedUtterances;
    }
    if (sessionIdRef.current === sessionId) {
      sessionIdRef.current = null;
      clearListener();
      updateState(endLiveVoice(stateRef.current, error, dropped));
    }
    stoppingRef.current = false;
    setStopping(false);
  }, [clearListener, updateState]);

  const failSession = useCallback((sessionId: string, message: string) => {
    if (sessionIdRef.current !== sessionId) return;
    sessionIdRef.current = null;
    speakingReplyIdRef.current = null;
    clearListener();
    updateState(endLiveVoice(stateRef.current, message));
    setPending(false);
    void stopNative(sessionId);
  }, [clearListener, stopNative, updateState]);

  const handleEvent = useCallback((payload: LiveVoiceEvent, sessionId: string, sessionScopeKey: string) => {
    if (sessionIdRef.current !== sessionId || stateRef.current.sessionId !== sessionId || payload.sessionId !== sessionId) return;
    const next = applyLiveVoiceEvent(stateRef.current, payload, sessionId);
    const interruptedReplyId = payload.barge_in === true ? speakingReplyIdRef.current : null;
    if (payload.barge_in === true) speakingReplyIdRef.current = null;
    updateState(interruptLiveReply(next, interruptedReplyId));
    if (payload.error) {
      failSession(sessionId, payload.error);
      return;
    }
    if (payload.state === "ended") {
      if (!stoppingRef.current) sessionIdRef.current = null;
      busyRef.current = false;
      speakingReplyIdRef.current = null;
      clearListener();
      setPending(false);
      return;
    }
    if (next.status !== "starting" && typeof payload.utterance_text === "string" && payload.utterance_text.trim()) {
      const routed = routeLiveUtterance({
        utterance: payload.utterance_text,
        draft: textRef.current,
        canSend: canSendRef.current,
        canQueue: canQueueRef.current,
        sessionScopeKey,
        activeScopeKey: scopeRef.current,
      });
      if (routed?.action === "send") onSendRef.current(routed.text);
      else if (routed?.action === "queue") onQueueRef.current(routed.text);
      else if (routed?.action === "draft") onTextChangeRef.current(routed.text);
    }
  }, [clearListener, failSession, updateState]);

  const start = useCallback(async () => {
    if (!enabledRef.current || busyRef.current || stateRef.current.status !== "idle") return;
    const sessionScopeKey = scopeRef.current;
    if (!isTauriRuntime()) {
      updateState(endLiveVoice(stateRef.current, t("Canlı ses yalnızca Amadeus masaüstü uygulamasında kullanılabilir.")));
      return;
    }
    busyRef.current = true;
    speakingReplyIdRef.current = null;
    setPending(true);
    const generation = ++generationRef.current;
    updateState(startLiveVoice(stateRef.current));
    let sessionId: string | null = null;
    try {
      const [settingsResult, engine] = await Promise.all([
        apiJson<unknown>("backend", "GET", "/voice-settings").catch(() => defaultVoiceSettings()),
        invoke<string>("voice_engine_get"),
      ]);
      const settings = normalizeVoiceSettings(settingsResult);
      choiceRef.current = resolveVoice(settings, localeAgentRef.current);
      if (generationRef.current !== generation) return;
      const earlyEvents: LiveVoiceEvent[] = [];
      const unlisten = await listen<LiveVoiceEvent>("voice-live", (event) => {
        if (!sessionId) { earlyEvents.push(event.payload); return; }
        handleEvent(event.payload, sessionId, sessionScopeKey);
      });
      unlistenRef.current = unlisten;
      if (generationRef.current !== generation) { clearListener(); return; }
      sessionId = await invoke<string>("voice_live_start", {
        locale: choiceRef.current.language,
        engine,
      });
      if (generationRef.current !== generation) {
        unlisten();
        await stopNative(sessionId);
        return;
      }
      sessionIdRef.current = sessionId;
      updateState(setLiveVoiceSession(stateRef.current, sessionId));
      for (const event of [...earlyEvents, ...queuedEventsRef.current]) handleEvent(event, sessionId, sessionScopeKey);
      queuedEventsRef.current = [];
    } catch (error) {
      if (sessionId) await stopNative(sessionId);
      if (generationRef.current === generation) {
        sessionIdRef.current = null;
        clearListener();
        updateState(endLiveVoice(stateRef.current, errorMessage(error)));
      }
    } finally {
      busyRef.current = false;
      if (generationRef.current === generation) setPending(false);
    }
  }, [clearListener, handleEvent, stopNative, updateState]);

  const toggleMicrophone = useCallback(async () => {
    const sessionId = sessionIdRef.current;
    if (!sessionId || stoppingRef.current) return;
    const muted = !stateRef.current.muted;
    try {
      await invoke("voice_live_mute", { sessionId, on: muted });
      updateState(setLiveVoiceMuted(stateRef.current, muted));
    } catch (error) { failSession(sessionId, errorMessage(error)); }
  }, [failSession, updateState]);

  const toggleReadReplies = useCallback(async () => {
    const sessionId = sessionIdRef.current;
    if (!sessionId || stoppingRef.current) return;
    const readReplies = !stateRef.current.readReplies;
    updateState(setLiveVoiceReadReplies(stateRef.current, readReplies));
    if (readReplies) return;
    try { await invoke("voice_live_stop_speech", { sessionId }); }
    catch (error) { failSession(sessionId, errorMessage(error)); }
  }, [failSession, updateState]);

  const speakReply = useCallback(async (rawText: string, replyId: string) => {
    const sessionId = sessionIdRef.current;
    const plainText = textForSpeech(rawText);
    if (stateRef.current.interruptedReplyId === replyId) return false;
    if (!sessionId || stoppingRef.current || !shouldSpeakLiveReply(stateRef.current, plainText, replyId)) return false;
    const segments = speechSegments(plainText, choiceRef.current);
    if (segments.length === 0) return false;
    speakingReplyIdRef.current = replyId;
    try {
      await invoke("voice_live_speak", { sessionId, segments, rate: choiceRef.current.rate });
      return true;
    } catch (error) {
      if (speakingReplyIdRef.current === replyId) speakingReplyIdRef.current = null;
      failSession(sessionId, errorMessage(error));
      return false;
    }
  }, [failSession, updateState]);

  const dispose = useCallback(() => {
    generationRef.current += 1;
    busyRef.current = false;
    speakingReplyIdRef.current = null;
    const sessionId = sessionIdRef.current;
    sessionIdRef.current = null;
    clearListener();
    if (sessionId) void stopNative(sessionId);
  }, [clearListener, stopNative]);

  useEffect(() => () => dispose(), [dispose]);
  useEffect(() => {
    if (previousScopeRef.current === scopeKey) return;
    previousScopeRef.current = scopeKey;
    void stop();
  }, [scopeKey, stop]);
  useEffect(() => {
    if (!enabled && stateRef.current.status !== "idle") void stop();
  }, [enabled, stop]);

  return { ...state, pending, stopping, start, stop, toggleMicrophone, toggleReadReplies, speakReply };
}
