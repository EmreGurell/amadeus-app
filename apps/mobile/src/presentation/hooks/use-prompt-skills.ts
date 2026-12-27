import { useCallback, useRef, useState } from 'react';
import type { MobileConnectionConfig, PromptSkill } from '../../domain/entities.ts';
import { container } from '../container.ts';

// Prompt skills for the "/" menu, fetched the first time the menu is needed
// (and again if that failed), not on every chat open.
export function usePromptSkills(config: MobileConnectionConfig) {
  const [skills, setSkills] = useState<PromptSkill[]>([]);
  const state = useRef<'idle' | 'loading' | 'done'>('idle');
  const ensureLoaded = useCallback(() => {
    if (state.current !== 'idle') return;
    state.current = 'loading';
    container.skills.promptSkills(config)
      .then((next) => { setSkills(next); state.current = 'done'; })
      .catch(() => { state.current = 'idle'; });
  }, [config.baseUrl, config.deviceToken]);
  return { skills, ensureLoaded };
}
