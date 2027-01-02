import { EXPLORE_WORKER_NAME, isExploreWorkerId } from '@amadeus/chat-core';
import { authorizationHeader } from '../data/http-client.ts';
import type { Agent, MobileConnectionConfig } from '../domain/entities.ts';
import { portraitOf, type PortraitName } from './bot-portrait-model.ts';

// What an agent's avatar slot draws. Every variant carries the display name: it is the accessibility label. A picture
// that cannot be loaded gives way to the bot's ready-made portrait.
export type AgentAvatarModel =
  | { kind: 'image'; name: string; uri: string; headers: Record<string, string>; rev: string; portrait: PortraitName }
  | { kind: 'portrait'; name: string; portrait: PortraitName }
  | { kind: 'logo'; name: string; brand: 'claude' | 'codex' }
  // A project search's worker (H6.3b): no agent record, a neutral search icon.
  | { kind: 'search'; name: string }
  | { kind: 'initial'; name: string };

// Unregistered room participants with these ids are the raw CLIs (desktop group-brand-data.ts ROOM_BRANDS).
const BRAND_PARTICIPANTS: Record<string, { brand: 'claude' | 'codex'; name: string }> = {
  'brand:claude': { brand: 'claude', name: 'Claude' },
  'brand:codex': { brand: 'codex', name: 'Codex' },
};

// Resolution order from the M12 contract (desktop brand-agent.ts + agent-avatar.tsx): a registered agent with a
// rendered avatar shows the backend PNG; a registered agent without one shows its ready-made portrait, even if its
// id looks like a brand; an unregistered brand participant shows the provider logo; anything else its initial.
export function avatarFor({ agents, config, agentId }: {
  agents: readonly Agent[];
  config: Pick<MobileConnectionConfig, 'baseUrl' | 'deviceToken'>;
  agentId: string;
}): AgentAvatarModel {
  const agent = agents.find((candidate) => candidate.id === agentId);
  if (agent) {
    const portrait = portraitOf(agent.id);
    if (!agent.avatarRev) return { kind: 'portrait', name: agent.name, portrait };
    return {
      kind: 'image', name: agent.name, rev: agent.avatarRev, portrait,
      uri: agentAvatarUrl(config.baseUrl, agent.id, agent.avatarRev), headers: authorizationHeader(config),
    };
  }
  const brand = Object.hasOwn(BRAND_PARTICIPANTS, agentId) ? BRAND_PARTICIPANTS[agentId] : null;
  if (brand) return { kind: 'logo', name: brand.name, brand: brand.brand };
  if (isExploreWorkerId(agentId)) return { kind: 'search', name: EXPLORE_WORKER_NAME };
  return { kind: 'initial', name: agentId };
}

// The rev makes the URL content-addressed: a new avatar is a new URL, so the image cache never serves a stale one.
export function agentAvatarUrl(baseUrl: string, agentId: string, rev: string): string {
  return `${baseUrl}/agents/${encodeURIComponent(agentId)}/avatar?rev=${encodeURIComponent(rev)}`;
}

/** A chat row's picture: its bot's, or null for a chat with no bot (the row then shows the provider's logo). A bot that
 *  is not in the list (not read yet, or deleted) keeps its ready-made portrait: a bot's chat never looks like a brand's. */
export function chatRowAvatar(agentId: string | null | undefined, avatarOf: (agentId: string) => AgentAvatarModel): AgentAvatarModel | null {
  const avatar = agentId ? avatarOf(agentId) : null;
  if (!agentId || !avatar) return null;
  if (avatar.kind === 'initial') return { kind: 'portrait', name: avatar.name, portrait: portraitOf(agentId) };
  return avatar.kind === 'image' || avatar.kind === 'portrait' ? avatar : null;
}
