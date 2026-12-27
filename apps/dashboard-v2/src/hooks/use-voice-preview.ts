import { useCallback, useEffect, useRef, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { listen, type UnlistenFn } from "@tauri-apps/api/event";
import {
  previewSentence,
  resolveVoice,
  speechSegments,
  type VoiceSettings,
} from "@/lib/voice-settings.mjs";
import { t } from "@amadeus/chat-core/i18n";

const PREVIEW_ERROR = t("Önizleme çalınamadı.");

interface SpeechFinishedEvent {
  speechId?: string;
  error?: string;
}

interface LiveVoiceEvent {
  state?: string;
  error?: string;
}

export interface SpeechPreview {
  key: string;
  speechId: string | null;
}

function errorText(error: unknown, fallback: string): string {
  return error instanceof Error ? error.message : fallback;
}

export function useVoicePreview(draft: VoiceSettings, setMessage: (message: string | null) => void) {
  const [preview, setPreview] = useState<SpeechPreview | null>(null);
  const [liveVoiceActive, setLiveVoiceActive] = useState(true);
  const previewRef = useRef<SpeechPreview | null>(null);
  const generation = useRef(0);
  const knownSpeechIds = useRef(new Set<string>());
  const finishedSpeechIds = useRef(new Set<string>());
  const finishedSpeechErrors = useRef(new Map<string, string>());

  const updatePreview = useCallback((next: SpeechPreview | null) => {
    previewRef.current = next;
    setPreview(next);
  }, []);

  useEffect(() => {
    let mounted = true;
    let unlisten: UnlistenFn | undefined;
    let unlistenLive: UnlistenFn | undefined;
    let liveEventVersion = 0;
    void listen<SpeechFinishedEvent>("voice-speech-ended", (event) => {
      const speechId = event.payload.speechId;
      if (!speechId) return;
      if (previewRef.current?.speechId === speechId) {
        updatePreview(null);
        knownSpeechIds.current.delete(speechId);
        finishedSpeechIds.current.delete(speechId);
        finishedSpeechErrors.current.delete(speechId);
        if (event.payload.error) setMessage(event.payload.error);
      } else if (knownSpeechIds.current.has(speechId)) {
        knownSpeechIds.current.delete(speechId);
      } else {
        finishedSpeechIds.current.add(speechId);
        if (event.payload.error) finishedSpeechErrors.current.set(speechId, event.payload.error);
      }
    }).then((stop) => {
      if (!mounted) stop();
      else unlisten = stop;
    }).catch((listenError: unknown) => {
      if (mounted) setMessage(errorText(listenError, t("Ses önizlemesi dinlenemedi.")));
    });
    void listen<LiveVoiceEvent>("voice-live", (event) => {
      liveEventVersion += 1;
      const active = !event.payload.error && event.payload.state !== "ended";
      setLiveVoiceActive(active);
      if (active && previewRef.current) {
        generation.current += 1;
        updatePreview(null);
      }
    }).then((stop) => {
      if (!mounted) {
        stop();
        return;
      }
      unlistenLive = stop;
      const observedVersion = liveEventVersion;
      void invoke<boolean>("voice_live_active").then((active) => {
        if (mounted && liveEventVersion === observedVersion) setLiveVoiceActive(active);
      }).catch((statusError: unknown) => {
        if (mounted && liveEventVersion === observedVersion) {
          setLiveVoiceActive(true);
          setMessage(errorText(statusError, t("Canlı ses durumu alınamadı.")));
        }
      });
    }).catch((listenError: unknown) => {
      if (mounted) {
        setLiveVoiceActive(true);
        setMessage(errorText(listenError, t("Canlı ses durumu dinlenemedi.")));
      }
    });
    return () => {
      mounted = false;
      unlisten?.();
      unlistenLive?.();
    };
  }, [setMessage, updatePreview]);

  const previewVoice = useCallback(async (key: string, agentId: string | null) => {
    if (previewRef.current?.key === key) {
      generation.current += 1;
      updatePreview(null);
      try {
        await invoke("voice_stop_speech");
      } catch (stopError) {
        setMessage(errorText(stopError, t("Önizleme durdurulamadı.")));
      }
      return;
    }

    const currentGeneration = ++generation.current;
    updatePreview({ key, speechId: null });
    setMessage(null);
    try {
      const choice = resolveVoice(draft, agentId);
      const text = previewSentence(choice.language);
      const speechId = await invoke<string>("voice_speak", {
        voiceId: choice.voiceId,
        rate: choice.rate,
        text,
        segments: speechSegments(text, choice),
      });
      knownSpeechIds.current.add(speechId);
      if (finishedSpeechIds.current.delete(speechId)) {
        const speechError = finishedSpeechErrors.current.get(speechId);
        finishedSpeechErrors.current.delete(speechId);
        knownSpeechIds.current.delete(speechId);
        if (generation.current === currentGeneration && previewRef.current?.key === key) {
          updatePreview(null);
          if (speechError) setMessage(speechError);
        }
      } else if (generation.current === currentGeneration && previewRef.current?.key === key) {
        updatePreview({ key, speechId });
      }
    } catch (previewError) {
      if (generation.current === currentGeneration) {
        updatePreview(null);
        setMessage(errorText(previewError, PREVIEW_ERROR));
      }
    }
  }, [draft, setMessage, updatePreview]);

  return { liveVoiceActive, preview, previewVoice };
}
