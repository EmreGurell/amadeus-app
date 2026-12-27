import { AgentAvatar } from "@/components/app/agent-avatar";
import { AntigravityLogoIcon, ClaudeLogoIcon, CodexBrandLogoIcon } from "@/components/app/icons";
import { roomBrandForParticipant } from "@/components/app/group-brand-data";
import type { Agent } from "@/lib/api";
import { locale, t } from "@amadeus/chat-core/i18n";

export { ROOM_BRANDS, roomBrandForParticipant, roomParticipantMention, roomParticipantName } from "@/components/app/group-brand-data";
export type { RoomBrand } from "@/components/app/group-brand-data";

export function RoomParticipantAvatar({ participantID, agent, size = 24 }: {
  participantID: string;
  agent?: Agent;
  size?: number;
}) {
  const brand = roomBrandForParticipant(participantID);
  if (brand) {
    const Icon = brand === "claude" ? ClaudeLogoIcon : brand === "antigravity" ? AntigravityLogoIcon : CodexBrandLogoIcon;
    return <span aria-label={t("{part} marka avatarı", { part: brand === "claude" ? "Claude" : "Codex" })}
      className="flex shrink-0 items-center justify-center rounded-full bg-[#0e0f11]"
      style={{ width: size, height: size }}>
      <Icon className={brand === "codex" ? "text-[#f0f0f0]" : undefined} size={Math.max(10, Math.round(size * 0.58))} />
    </span>;
  }
  if (agent) return <AgentAvatar agent={agent} size={size} />;
  return <span aria-label={t("{participantID} avatarı", { participantID })} className="flex shrink-0 items-center justify-center rounded-full bg-[#34363b] font-mono text-[11px] text-foreground"
    style={{ width: size, height: size }}>{participantID.slice(0, 2).toLocaleUpperCase(locale())}</span>;
}
