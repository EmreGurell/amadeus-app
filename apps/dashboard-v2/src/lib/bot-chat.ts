import { writeWorkspaceDraft } from "@/lib/chat-workspace";

// A new chat reads its first target and composer text from the draft stored under its own scope, so this seeds
// that one draft. The target the user remembers for other new chats is a separate setting and stays as it is.
export function seedBotChatDraft(draftId: number, agentId: string, text = ""): void {
  writeWorkspaceDraft(`draft:${draftId}`, { text, skillIds: [], skills: [], target: { kind: "agent", agentId } });
}
