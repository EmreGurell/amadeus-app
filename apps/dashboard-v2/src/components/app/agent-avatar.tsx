import { useEffect, useMemo, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { BotCharacterView } from "@/components/app/bot-character-view";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import type { Agent, StoredAvatar } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { parseCharacter } from "@/lib/bot-character";
import { botPortrait } from "@/lib/bot-portraits";
import { Search } from "@/components/icons";
import { isSearchWorkerAgent, rawBrandForAgent } from "@/lib/brand-agent";
import { AntigravityLogoIcon, ClaudeLogoIcon, CodexBrandLogoIcon } from "@/components/app/icons";
import { t } from "@amadeus/chat-core/i18n";

const avatarCache = new Map<string, Promise<StoredAvatar | null>>();
const AVATAR_CACHE_INVALIDATED_EVENT = "agent-avatar-cache-invalidated";

export function invalidateAgentAvatar(agentId: string): void {
  avatarCache.delete(agentId);
  window.dispatchEvent(new CustomEvent(AVATAR_CACHE_INVALIDATED_EVENT, { detail: agentId }));
}

function loadAgentAvatar(agentId: string): Promise<StoredAvatar | null> {
  const cached = avatarCache.get(agentId);
  if (cached) return cached;
  const request = invoke<StoredAvatar | null>("agent_avatar", { agentId }).catch((error: unknown) => {
    console.warn("Bot avatarı yüklenemedi:", error);
    return null;
  });
  avatarCache.set(agentId, request);
  return request;
}

function useAgentAvatar(agentId: string, enabled: boolean): StoredAvatar | null {
  const [entry, setEntry] = useState<{ agentId: string; avatar: StoredAvatar | null } | null>(null);
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    let requestSequence = 0;
    const load = () => {
      const sequence = ++requestSequence;
      void loadAgentAvatar(agentId).then((avatar) => {
        if (live && sequence === requestSequence) setEntry({ agentId, avatar });
      });
    };
    const onInvalidated = (event: Event) => {
      if ((event as CustomEvent<string>).detail !== agentId) return;
      avatarCache.delete(agentId);
      setEntry(null);
      load();
    };
    load();
    window.addEventListener(AVATAR_CACHE_INVALIDATED_EVENT, onInvalidated);
    return () => {
      live = false;
      window.removeEventListener(AVATAR_CACHE_INVALIDATED_EVENT, onInvalidated);
    };
  }, [agentId, enabled]);
  return entry?.agentId === agentId ? entry.avatar : null;
}

export function AgentAvatar({ agent, size = 28, avatarOverride, animated = false }: {
  agent: Agent; size?: number; avatarOverride?: StoredAvatar | null; animated?: boolean;
}) {
  const brand = rawBrandForAgent(agent);
  const searchWorker = isSearchWorkerAgent(agent);
  // Stored avatars are files of this computer, keyed by the bot's id; a server's bot with the same id is not that bot.
  const { env } = useBotEnvironment();
  const stored = useAgentAvatar(agent.id, avatarOverride === undefined && !brand && !searchWorker && env === LOCAL_ENV);
  const avatar = avatarOverride === undefined ? stored : avatarOverride;
  const definition = avatar?.kind === "character" ? avatar.definition : null;
  const character = useMemo(() => parseCharacter(definition), [definition]);
  const style = { width: size, height: size };
  if (searchWorker) {
    return <span aria-label={t("{agentName} arama simgesi", { agentName: agent.name })}
      className="flex shrink-0 items-center justify-center rounded-md bg-composer-surface text-muted-foreground" style={style}>
      <Search aria-hidden="true" size={Math.max(10, Math.round(size * 0.58))} strokeWidth={1.75} />
    </span>;
  }
  if (brand) {
    const Icon = brand === "claude" ? ClaudeLogoIcon : brand === "antigravity" ? AntigravityLogoIcon : CodexBrandLogoIcon;
    return <span aria-label={t("{agentName} marka avatarı", { agentName: agent.name })}
      className="flex shrink-0 items-center justify-center rounded-md bg-composer-surface" style={style}>
      <Icon className={brand === "codex" ? "text-foreground" : undefined} size={Math.max(10, Math.round(size * 0.58))} />
    </span>;
  }
  if (avatar?.kind === "image") {
    return <img className="shrink-0 rounded-md object-cover" style={style} src={avatar.dataUrl} alt={t("{agentName} avatarı", { agentName: agent.name })} />;
  }
  if (character) {
    return <span className="flex shrink-0 items-center justify-center overflow-hidden rounded-md" style={style}>
      <BotCharacterView animated={animated} character={character} label={t("{agentName} avatarı", { agentName: agent.name })} size={size} />
    </span>;
  }
  return <img alt={t("{agentName} avatarı", { agentName: agent.name })} className="shrink-0 rounded-md object-cover" draggable={false}
    src={botPortrait(agent.id)} style={style} />;
}
