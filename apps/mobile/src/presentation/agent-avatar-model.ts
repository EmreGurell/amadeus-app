import { EXPLORE_WORKER_NAME, isExploreWorkerId } from '@amadeus/chat-core';
import { authorizationHeader } from '../data/http-client.ts';
import type { Agent, MobileConnectionConfig } from '../domain/entities.ts';

// What an agent's avatar slot draws. Every variant carries the display name: it is the accessibility label, and the
// image variant falls back to its initial when the PNG cannot be loaded.
export type AgentAvatarModel =
  | { kind: 'image'; name: string; uri: string; headers: Record<string, string>; rev: string }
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
// rendered avatar shows the backend PNG; a registered agent without one shows its initial, even if its id looks like
// a brand; an unregistered brand participant shows the provider logo; anything else its initial.
export function avatarFor({ agents, config, agentId }: {
  agents: readonly Agent[];
  config: Pick<MobileConnectionConfig, 'baseUrl' | 'deviceToken'>;
  agentId: string;
}): AgentAvatarModel {
  const agent = agents.find((candidate) => candidate.id === agentId);
  if (agent) {
    if (!agent.avatarRev) return { kind: 'initial', name: agent.name };
    return {
      kind: 'image', name: agent.name, rev: agent.avatarRev,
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

// Chat rows (sidebar, project chat list) keep the provider logo unless the chat's agent has a rendered avatar: an
// initial there would hide which provider runs the chat without adding a picture.
export function chatRowAvatar(
  agentId: string | null | undefined,
  avatarOf: ((agentId: string) => AgentAvatarModel) | undefined,
): Extract<AgentAvatarModel, { kind: 'image' }> | null {
  if (!agentId || !avatarOf) return null;
  const avatar = avatarOf(agentId);
  return avatar.kind === 'image' ? avatar : null;
}
