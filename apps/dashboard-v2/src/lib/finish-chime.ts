import { getChatTurnSidebarStatuses, subscribeToChatTurnSidebar } from "@/lib/chat-turn-manager";
import { getStreamingChatSessionIds, subscribeToChatSessionRuntime } from "@/lib/chat-session-runtime";

// A soft two-note chime when a chat session goes from running to finished.
// Synthesised with Web Audio: no asset, no dependency.

const SOUND_KEY = "amadeus.v2.notify.finish-sound";
export const CHIME_MIN_INTERVAL_MS = 1500;

export function readFinishSoundEnabled(): boolean {
  try { return window.localStorage.getItem(SOUND_KEY) !== "off"; } catch { return true; }
}

export function writeFinishSoundEnabled(enabled: boolean): void {
  try { window.localStorage.setItem(SOUND_KEY, enabled ? "on" : "off"); } catch { /* Optional UI preference. */ }
}

// Sessions in `previous` that are gone from `next`. Without a known previous state (first load, reconnect) nothing finished.
export function findFinishedSessions(previous: ReadonlySet<number> | null, next: ReadonlySet<number>): number[] {
  if (!previous) return [];
  return [...previous].filter((id) => !next.has(id));
}

// Several finishes at once, or in quick succession, share one sound.
export function createChimeGate(minIntervalMs = CHIME_MIN_INTERVAL_MS) {
  let lastPlayedAt = -Infinity;
  return (finishedCount: number, nowMs: number): boolean => {
    if (finishedCount <= 0 || nowMs - lastPlayedAt < minIntervalMs) return false;
    lastPlayedAt = nowMs;
    return true;
  };
}

const NOTES: ReadonlyArray<{ frequency: number; offset: number }> = [
  { frequency: 659.25, offset: 0 }, // E5
  { frequency: 880, offset: 0.14 }, // A5
];

let audioContext: AudioContext | null = null;

function getAudioContext(): AudioContext | null {
  if (audioContext) return audioContext;
  const Ctor = typeof window === "undefined" ? undefined
    : window.AudioContext ?? (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
  if (!Ctor) return null;
  audioContext = new Ctor();
  return audioContext;
}

export function playFinishChime(): void {
  try {
    const context = getAudioContext();
    if (!context) return;
    // Autoplay policy: the context may start suspended until the user has interacted with the window.
    if (context.state === "suspended") void context.resume().catch((error) => console.warn("Bildirim sesi başlatılamadı.", error));
    const start = context.currentTime + 0.01;
    for (const { frequency, offset } of NOTES) {
      const oscillator = context.createOscillator();
      const gain = context.createGain();
      oscillator.type = "sine";
      oscillator.frequency.value = frequency;
      const at = start + offset;
      gain.gain.setValueAtTime(0.0001, at);
      gain.gain.exponentialRampToValueAtTime(0.12, at + 0.02);
      gain.gain.exponentialRampToValueAtTime(0.0001, at + 0.5);
      oscillator.connect(gain).connect(context.destination);
      oscillator.start(at);
      oscillator.stop(at + 0.55);
    }
  } catch (error) {
    console.warn("Bildirim sesi çalınamadı.", error);
  }
}

function activeSessionIds(): ReadonlySet<number> {
  return new Set([...getStreamingChatSessionIds(), ...getChatTurnSidebarStatuses().keys()]);
}

// Watches the same two stores the sidebar uses. The first snapshot is only a baseline.
export function watchFinishedChats(play: () => void = playFinishChime, now: () => number = Date.now): () => void {
  const gate = createChimeGate();
  let previous: ReadonlySet<number> | null = activeSessionIds();
  const check = () => {
    const next = activeSessionIds();
    const finished = findFinishedSessions(previous, next);
    previous = next;
    if (finished.length > 0 && readFinishSoundEnabled() && gate(finished.length, now())) play();
  };
  const stops = [subscribeToChatSessionRuntime(check), subscribeToChatTurnSidebar(check)];
  return () => { for (const stop of stops) stop(); };
}
