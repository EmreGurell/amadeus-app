import { LOCAL_ENV, type ServerView } from "@/lib/connection-client";
import { targetOfSessionId } from "@/lib/session-ref";

export interface ChatEnvironmentInput {
  sessionId: number | null;
  // A fork starts where its parent chat lives.
  forkParentId: number | null;
  // The environment of this draft's first turn when one is already running (the
  // screen was left and came back): it stays where it started.
  startedEnv?: string | null;
  // Chat projects, the project page and Quick Chat belong to this Mac.
  forceLocal: boolean;
  // What this draft's chip was set to, and the setting for new chats.
  draftChoice: string | undefined;
  defaultEnv: string | undefined;
  servers: ServerView[] | undefined;
}

// Where a chat runs. An existing chat is where it was started, for good; only a
// new chat picks, and only among this Mac and the servers that are signed in.
export function resolveChatEnvironment(input: ChatEnvironmentInput): string {
  if (input.sessionId !== null) return targetOfSessionId(input.sessionId);
  if (input.startedEnv) return input.startedEnv;
  if (input.forkParentId !== null) return targetOfSessionId(input.forkParentId);
  if (input.forceLocal) return LOCAL_ENV;
  const usable = (id: string | undefined): id is string => id !== undefined
    && (id === LOCAL_ENV || input.servers?.some((server) => server.id === id && server.signed_in) === true);
  return [input.draftChoice, input.defaultEnv].find(usable) ?? LOCAL_ENV;
}
