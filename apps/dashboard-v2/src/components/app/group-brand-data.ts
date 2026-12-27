import type { Agent } from "@/lib/api";

export type RoomBrand = "claude" | "codex" | "antigravity";

export const ROOM_BRANDS: { id: `brand:${RoomBrand}`; brand: RoomBrand; name: string }[] = [
  { id: "brand:claude", brand: "claude", name: "Claude" },
  { id: "brand:codex", brand: "codex", name: "Codex" },
  { id: "brand:antigravity", brand: "antigravity", name: "Antigravity" },
];

export function hasActiveRoomBrandAccount(brand: RoomBrand, accounts: readonly {
	brand: string;
	active: boolean;
	command?: string | null;
	auth?: string | null;
}[]): boolean {
	return accounts.some((account) => account.brand === brand
		&& account.active
		&& (account.auth == null || account.auth === "" || account.auth === "subscription-cli")
		&& Boolean(account.command?.trim()));
}

export function roomBrandForParticipant(participantID: string): RoomBrand | null {
  return ROOM_BRANDS.find((candidate) => candidate.id === participantID)?.brand ?? null;
}

export function roomParticipantName(participantID: string, agents: Pick<Agent, "id" | "name">[]): string {
  const brand = ROOM_BRANDS.find((candidate) => candidate.id === participantID);
  return brand?.name ?? agents.find((agent) => agent.id === participantID)?.name ?? participantID;
}

export function roomParticipantMention(participantID: string, agentIDCollision = false): string {
  const brand = roomBrandForParticipant(participantID);
  return brand ? `@${agentIDCollision ? `brand:${brand}` : brand}` : `@${participantID}`;
}
