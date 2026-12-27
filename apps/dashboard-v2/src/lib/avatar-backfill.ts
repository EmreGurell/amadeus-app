import { invoke } from "@tauri-apps/api/core";
import { putAgentAvatar, type Agent, type StoredAvatar } from "@/lib/api";

const MAX_CONCURRENT_UPLOADS = 2;

type BackfillAgent = Pick<Agent, "id" | "avatar_rev">;

// Avatars lived only in this Mac's store before the backend kept them, and a
// failed upload in the editor leaves the two apart. Once per window (the
// quick-chat window is a separate webview with its own module instance), every
// agent the backend has no avatar for gets the one from the local store. A
// missing field (`undefined`) means an older backend without avatar routes, so
// only an explicit `null` qualifies. Failures only warn: the next launch retries.
// The renderer loads on demand so its React/avatar code stays out of the main bundle.
export function createAvatarBackfill() {
  let run: Promise<void> | null = null;
  return (agents: readonly BackfillAgent[]): Promise<void> => {
    if (!Array.isArray(agents)) return Promise.resolve();
    run ??= backfill(agents.filter((agent) => agent?.avatar_rev === null).map((agent) => agent.id));
    return run;
  };
}

// One shared import: both workers wait on the same promise.
let renderer: Promise<typeof import("@/lib/avatar-render")> | null = null;
function loadRenderer() {
  renderer ??= import("@/lib/avatar-render");
  return renderer;
}

async function backfill(agentIds: string[]): Promise<void> {
  const queue = [...agentIds];
  const worker = async () => {
    for (let agentId = queue.shift(); agentId !== undefined; agentId = queue.shift()) {
      try {
        const stored = await invoke<StoredAvatar | null>("agent_avatar", { agentId });
        if (!stored) continue;
        const { renderAvatarUpload } = await loadRenderer();
        await putAgentAvatar(agentId, await renderAvatarUpload(stored));
      } catch (error) {
        console.warn(`Bot avatarı sunucuya eşitlenemedi (${agentId}):`, error);
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(MAX_CONCURRENT_UPLOADS, queue.length) }, worker));
}

export const backfillAgentAvatars = createAvatarBackfill();
