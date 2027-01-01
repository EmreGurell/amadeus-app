import { useState } from 'react';
import type { Automation, AutomationRun } from '../../domain/automations.ts';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { container } from '../container.ts';
import { usePolled } from './use-polled.ts';

const said = (error: unknown): string => (error instanceof Error && error.message ? error.message : 'Olmadı, yeniden dene');

// The switch moves at once and goes back when the server refuses.
function useSwitch(config: MobileConnectionConfig, refresh: () => void) {
  const [moved, setMoved] = useState<ReadonlyMap<number, boolean>>(new Map());
  const [error, setError] = useState('');
  const turn = async (id: number, on: boolean): Promise<void> => {
    setError('');
    setMoved((map) => new Map(map).set(id, on));
    try {
      await container.automations.setEnabled(config, id, on);
      refresh();
    } catch (failure) {
      setError(said(failure));
      setMoved((map) => { const next = new Map(map); next.delete(id); return next; });
    }
  };
  // Once the server says the same, its word counts again.
  const apply = (automation: Automation): Automation => {
    const on = moved.get(automation.id);
    return on === undefined || on === automation.enabled ? automation : { ...automation, enabled: on };
  };
  return { turn, apply, error };
}

export function useAutomations(config: MobileConnectionConfig) {
  const { data, ...rest } = usePolled<Automation[]>((signal) => container.automations.list(config, signal), [], [config.baseUrl, config.deviceToken]);
  const { turn, apply, error: turnError } = useSwitch(config, rest.retry);
  return { ...rest, automations: data.map(apply), turn, turnError };
}

export function useAutomation(config: MobileConnectionConfig, id: number) {
  const { data, ...rest } = usePolled<{ automation: Automation; runs: AutomationRun[] } | null>(async (signal) => {
    const [automation, runs] = await Promise.all([container.automations.get(config, id, signal), container.automations.runs(config, id, signal)]);
    return { automation, runs };
  }, null, [config.baseUrl, config.deviceToken, id]);
  const { turn, apply, error: turnError } = useSwitch(config, rest.retry);
  const [starting, setStarting] = useState(false);
  const [runError, setRunError] = useState('');
  // Kept until the server has answered, so a repeated press cannot start the same run twice.
  const [key, setKey] = useState<string | null>(null);
  const runNow = async (): Promise<void> => {
    const mine = key ?? `phone-${Date.now()}-${Math.random().toString(36).slice(2)}`;
    setKey(mine);
    setStarting(true);
    setRunError('');
    try {
      await container.automations.runNow(config, id, mine);
      setKey(null);
      rest.retry();
    } catch (failure) { setRunError(said(failure)); } finally { setStarting(false); }
  };
  return { ...rest, automation: data && apply(data.automation), runs: data?.runs ?? [], turn, runNow, starting, actionError: runError || turnError };
}
