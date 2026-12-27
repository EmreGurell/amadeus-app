import { EXPLORE_WORKER_NAME, isExploreWorkerId } from "@amadeus/chat-core/explore-activity";
import type { Agent } from "@/lib/api";
import { ROOM_BRANDS, type RoomBrand } from "@/components/app/group-brand-data";

type ParticipantAgent = Agent & { rawBrand?: RoomBrand; searchWorker?: true };

// Registered agents keep their identity and avatar, even if their ID matches a brand. An explore-<10 hex> id with no
// record is a project search's worker (H6.3a): "Arama", with a neutral icon.
export function agentFor<T extends Pick<Agent, "id" | "name">>(agents: readonly T[], id: string): T | ParticipantAgent {
  const agent = agents.find((candidate) => candidate.id === id);
  if (agent) return agent;
  const brand = ROOM_BRANDS.find((candidate) => candidate.id === id);
  const searchWorker = !brand && isExploreWorkerId(id);
  return { id, name: searchWorker ? EXPLORE_WORKER_NAME : brand?.name ?? id, brand: brand?.brand ?? "", engine: null, disabled: false,
    ...(brand ? { rawBrand: brand.brand } : {}), ...(searchWorker ? { searchWorker: true as const } : {}) };
}

export function isSearchWorkerAgent(agent: Pick<Agent, "id">): boolean {
  return (agent as ParticipantAgent).searchWorker === true;
}

export function rawBrandForAgent(agent: Agent): RoomBrand | null {
  const brand = (agent as ParticipantAgent).rawBrand;
  return brand ?? null;
}
