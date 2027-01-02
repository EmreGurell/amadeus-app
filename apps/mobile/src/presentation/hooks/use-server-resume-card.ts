import { useFocusEffect } from 'expo-router';
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { AppState, type AppStateStatus } from 'react-native';
import type { ServerResume } from '@amadeus/chat-core';
import { createServerResumeCard, type ServerResumeCard, type ServerResumeCardState } from '../../application/server-resume-card.ts';
import type { RecoveryOutcome } from '../../application/recover-server-resume.ts';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { container, serverResumeCapability } from '../container.ts';

// Whether the app is in the foreground. Nothing about automatic resume is read in the background.
// Before the first report the state can be unknown (null / "unknown"): that counts as the foreground.
const isForeground = (state: AppStateStatus | null | undefined) => state !== 'background' && state !== 'inactive';
export function useAppActive(): boolean {
  const [active, setActive] = useState(() => isForeground(AppState.currentState));
  useEffect(() => {
    const subscription = AppState.addEventListener('change', (next: AppStateStatus) => setActive(isForeground(next)));
    return () => subscription.remove();
  }, []);
  return active;
}

// Whether the chat screen has focus. Leaving it lets a watched server turn go (ChatSession.detachWatched) and puts its limit
// card back; the card must not bring the turn in again behind the next screen, only when the chat is shown again.
export function useScreenFocused(): boolean {
  const [focused, setFocused] = useState(true);
  useFocusEffect(useCallback(() => { setFocused(true); return () => setFocused(false); }, []));
  return focused;
}

// Whether the paired server owns automatic resume: asked when a chat opens and when the app comes back.
export function useServerOwnsResume(config: MobileConnectionConfig, active: boolean): { owns: boolean; known: boolean } {
  const owns = useSyncExternalStore(serverResumeCapability.subscribe, () => serverResumeCapability.owns(config));
  const known = useSyncExternalStore(serverResumeCapability.subscribe, () => serverResumeCapability.known(config));
  useEffect(() => {
    if (active) void serverResumeCapability.ensure(config);
  }, [config.baseUrl, config.deviceToken, active]);
  return { owns, known };
}

// The card's reader while the card is on screen and the app in the foreground: started when it appears (the chat
// opened, or the limit just came), read again when the app comes back, stopped (no timer left) otherwise.
export function useServerResumeCard(input: {
  config: MobileConnectionConfig;
  enabled: boolean;
  active: boolean;
  limitTurnId: string | null;
  live: boolean;
  recover: (resume: ServerResume) => Promise<RecoveryOutcome>;
}): { state: ServerResumeCardState | null; setEnabled: (enabled: boolean) => void } {
  const [state, setState] = useState<ServerResumeCardState | null>(null);
  const cardRef = useRef<ServerResumeCard | null>(null);
  const configRef = useRef(input.config);
  configRef.current = input.config;
  const recoverRef = useRef(input.recover);
  recoverRef.current = input.recover;
  const { enabled, active, limitTurnId, live } = input;
  useEffect(() => {
    if (!enabled || !active) return;
    const card = createServerResumeCard({
      limitTurnId, live,
      list: () => container.serverResumes.list(configRef.current),
      update: (id, body) => container.serverResumes.update(configRef.current, id, body),
      turns: () => container.serverResumes.turns(configRef.current),
      recover: (resume) => recoverRef.current(resume),
      // The last known state stays on screen until the new reader answers.
      onChange: (next) => setState(next.view.loaded ? next : (previous) => previous ?? next),
    });
    cardRef.current = card;
    card.start();
    return () => { card.stop(); cardRef.current = null; };
  }, [enabled, active, limitTurnId, live]);
  return { state: enabled ? state : null, setEnabled: (on) => cardRef.current?.setEnabled(on) };
}
