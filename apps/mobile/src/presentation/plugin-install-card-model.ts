import {
  isPluginInstallApproval, isPluginInstallTool, pluginInstallSummary, sourceHost, type PluginInstallOutcome, type TranscriptItem,
} from '@amadeus/chat-core';

// The model's plugin install request (RequestPluginInstall, H8.2-4). Mirrors desktop plugin-install-request-card.tsx,
// but the phone only shows it and dismisses it: installing happens in the desktop app.

export type PluginInstallOutcomeKind = 'installed' | 'dismissed' | 'already_installed' | 'gone';

export interface PluginInstallCardModel {
  // Null for a summary read back from the saved tool call: nothing to answer there.
  approvalId: string | null;
  callId: string | null;
  // The address the card shows: the bot's git address, or (H8.2-5b, a plugin from a list) the list's own address.
  source: string;
  host: string;
  // An entry of a list the person added: the plugin's name and the list's (the list's name is "" in a saved
  // request, which holds only the model's own words).
  listed: { plugin: string; marketplace: string } | null;
  reason: string;
  desktopHint: string;
  outcome: PluginInstallOutcomeKind | null;
  outcomeText: string | null;
  // No outcome yet: the pending strip counts the card like an approval.
  decision: TranscriptItem['decision'] | null;
  error: string | null;
}

const DESKTOP_HINT = 'Kurmak için masaüstü uygulamasını aç';

function outcomeOf(outcome: PluginInstallOutcome | null, gone: boolean): { kind: PluginInstallOutcomeKind; text: string } | null {
  if (gone) return { kind: 'gone', text: 'İstek iptal edildi' };
  if (!outcome) return null;
  if (outcome.status === 'declined') return { kind: 'dismissed', text: 'Vazgeçildi' };
  if (outcome.status === 'already_installed') return { kind: 'already_installed', text: `Zaten kurulu${outcome.name ? `: ${outcome.name}` : ''}` };
  return { kind: 'installed', text: outcome.name ? `Kuruldu: ${outcome.name}` : 'Masaüstünde kuruldu' };
}

export function pluginInstallCardModel(item: TranscriptItem): PluginInstallCardModel | null {
  const live = isPluginInstallApproval(item);
  const saved = item.kind === 'tool' && isPluginInstallTool(item.tool) && item.completed === true && !item.isError;
  if (!live && !saved) return null;
  const summary = pluginInstallSummary(item);
  if (!summary) return null;
  const done = outcomeOf(summary.outcome, live && item.decision === 'canceled');
  // A saved call whose result is not one of ours stays an ordinary tool row.
  if (saved && done === null) return null;
  return {
    approvalId: live ? item.approvalId! : null, callId: item.callId ?? null,
    source: summary.source, host: sourceHost(summary.source), reason: summary.reason, desktopHint: DESKTOP_HINT,
    listed: summary.listed ? { plugin: summary.listed.plugin, marketplace: summary.listed.marketplace } : null,
    outcome: done?.kind ?? null, outcomeText: done?.text ?? null,
    decision: done === null ? null : done.kind === 'gone' ? 'canceled' : done.kind === 'dismissed' ? 'dismissed' : 'installed',
    error: item.approvalError ?? null,
  };
}

// Ids of RequestPluginInstall calls whose card is in the transcript: the card stands for the call.
export function pluginInstallCallIds(items: TranscriptItem[]): Set<string> {
  const ids = new Set<string>();
  for (const item of items) if (isPluginInstallApproval(item) && item.callId) ids.add(item.callId);
  return ids;
}
