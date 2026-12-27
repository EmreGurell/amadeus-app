import { apiJson, type ChatSession } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { bodylessTargetTail, shellSession } from "@/lib/session-ref";

// The chats stored on one environment, in this app's id space. A server that
// does not answer in time rejects; callers decide what an unreachable server shows.
export async function listChatSessions(target = LOCAL_ENV, timeoutMs?: number): Promise<ChatSession[]> {
  const tail = bodylessTargetTail(target);
  const rows = await apiJson<ChatSession[]>("backend", "GET", "/chat/sessions",
    ...(tail.length ? [undefined, timeoutMs, undefined, tail[3]] as typeof tail : []));
  if (target === LOCAL_ENV) return rows;
  return (await withProjectFolders(target, rows)).map((row) => shellSession(target, row));
}

// A chat started in one of the server's projects works in that project's folder.
// Chats are shown without the server's projects (they are not this Mac's), so the
// folder is carried on the chat itself, where a later turn or a fork finds it.
// The folders last read from each server, for when its projects cannot be read this time.
const knownFolders = new Map<string, Map<number, string>>();

async function withProjectFolders(target: string, rows: ChatSession[]): Promise<ChatSession[]> {
  const needs = rows.filter((row) => row.project_id !== null && !row.adhoc_workdir);
  if (needs.length === 0) return rows;
  let folders = knownFolders.get(target);
  let ids: Set<number> | null = null;
  try {
    const projects = await apiJson<{ id: number; repo_path?: string | null }[]>("backend", "GET", "/projects", ...bodylessTargetTail(target));
    ids = new Set(projects.map((project) => project.id));
    folders = new Map(projects.flatMap((project) => project.repo_path ? [[project.id, project.repo_path] as const] : []));
    knownFolders.set(target, folders);
  } catch (error) {
    // Without a folder a chat would run in the gateway's default one, the wrong place:
    // better the server counts as not answering this time (its last-known chats stay).
    if (!folders || needs.some((row) => !folders!.has(row.project_id!))) throw error;
  }
  // A project the server no longer has (as against one without a folder) leaves the chat
  // nowhere to run, the same as on the server itself.
  const live = ids;
  return rows.map((row) => {
    if (row.project_id === null || row.adhoc_workdir) return row;
    if (folders!.has(row.project_id)) return { ...row, adhoc_workdir: folders!.get(row.project_id)! };
    return live === null || live.has(row.project_id) ? row : { ...row, project_missing: true };
  });
}
