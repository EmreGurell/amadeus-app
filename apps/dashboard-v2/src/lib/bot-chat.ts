import { writeWorkspaceDraft } from "@/lib/chat-workspace";
import { LOCAL_ENV } from "@/lib/connection-client";

// A new chat reads its first target and composer text from the draft stored under its own scope, so this seeds
// that one draft. The target the user remembers for other new chats is a separate setting and stays as it is.
// A bot of a server opens its chat on that server (`env`); without one, the chat starts where new chats start.
export function seedBotChatDraft(draftId: number, agentId: string, text = "", env?: string): void {
  writeWorkspaceDraft(`draft:${draftId}`, { text, skillIds: [], skills: [], target: { kind: "agent", agentId }, ...(env && env !== LOCAL_ENV ? { env } : {}) });
}
