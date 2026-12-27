import { createContext, useContext } from "react";
import { MessageSquare } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ProviderLogo } from "@/components/app/settings-accounts";
import type { Agent } from "@/lib/api";
import { providerBrand } from "@/lib/provider-brands";
import type { SessionActivity } from "@/lib/sidebar-running";
import { t } from "@amadeus/chat-core/i18n";

export function chatBrandLabel(brand?: string | null): string | null {
 return providerBrand(brand)?.label ?? null;
}

// size 16 is the sidebar slot; larger sizes (list rows) get a quiet round plate behind the logo.
export function SidebarChatBrand({ brand, size = 16 }: { brand?: string | null; size?: number }) {
 const provider = providerBrand(brand);
 const label = provider?.label ?? t("Sağlayıcı bilgisi yok");
 const large = size > 16;
 return <span role="img" aria-label={label} title={label} data-chat-brand={provider?.id ?? "unknown"}
  style={{ width: size, height: size }}
  className={`flex shrink-0 items-center justify-center text-muted-foreground ${large ? "rounded-full border border-border bg-surface" : ""}`}>
  {provider ? <ProviderLogo provider={{ ...provider, kind: "cloud_cli", unit: "" }} size={large ? Math.round(size * 0.55) : 14} />
    : <MessageSquare aria-hidden="true" size={large ? Math.round(size * 0.5) : 14} strokeWidth={1.5} />}
 </span>;
}

// Registered agents only: raw "claude"/"codex" participant ids are not registry agents and keep the provider logo.
export function resolveSidebarChatAgent(agentId: string | null | undefined, agents: readonly Agent[] | undefined): Agent | null {
 if (!agentId || !agents) return null;
 return agents.find((agent) => agent.id === agentId) ?? null;
}

export const SidebarAgentsContext = createContext<readonly Agent[] | undefined>(undefined);

// Separate small indicator to the left of the avatar (no ring around the logo); the row's accessible label lives on the slot.
// Idle shows nothing on purpose: unread already has its own dot, and a third resting glyph would be noise.
function SidebarChatStatusIndicator({ status }: { status: SessionActivity }) {
 if (status === "idle") return null;
 const motion = "motion-reduce:animate-none [html[data-reduced-motion=true]_&]:animate-none";
 if (status === "awaiting") return <span role="img" aria-label={t("Onay bekliyor")} title={t("Onay bekliyor")} data-chat-status="awaiting"
  className={`size-[7px] animate-pulse rounded-full bg-warning ${motion}`} />;
 return <svg role="img" aria-label={t("Çalışıyor")} className={`animate-spin text-primary ${motion}`}
  data-chat-status="running" fill="none" height="12" stroke="currentColor" strokeWidth="1.5" viewBox="0 0 12 12" width="12">
  <circle cx="6" cy="6" opacity="0.25" r="4.5" /><path d="M6 1.5a4.5 4.5 0 0 1 4.5 4.5" strokeLinecap="round" />
 </svg>;
}

// With statusSlot a fixed 12px slot (plus 4px gap) sits left of the avatar, so a row never shifts when a chat starts or stops.
export function SidebarChatLeading({ agentId, brand, size = 16, status = "idle", statusSlot = false }: { agentId?: string | null; brand?: string | null; size?: number; status?: SessionActivity; statusSlot?: boolean }) {
 const agent = resolveSidebarChatAgent(agentId, useContext(SidebarAgentsContext));
 const leading = !agent ? <SidebarChatBrand brand={brand} size={size} />
  : <span data-chat-agent={agent.id} title={agent.name} style={{ width: size, height: size }}
   className="flex shrink-0 items-center justify-center overflow-hidden rounded-full">
   <AgentAvatar agent={agent} size={size} />
  </span>;
 if (!statusSlot) return leading;
 return <span className="flex shrink-0 items-center gap-1">
  <span data-chat-status-slot="" className="flex size-3 shrink-0 items-center justify-center"><SidebarChatStatusIndicator status={status} /></span>
  {leading}
 </span>;
}
