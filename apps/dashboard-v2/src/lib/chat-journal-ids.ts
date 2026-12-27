import { decodeSessionId } from "@/lib/session-ref";

// The gateway's shadow journal names a conversation by the id a request gives it
// (journalIDPattern: letters, digits and . _ : -, at most 128, starting with a
// letter or digit). The saved chat's own number already fits, but the UI keys
// chats by a shell id that folds the server slot in. Each gateway keeps its own
// journal, so what it needs is the number its backend knows: decode the shell
// id and put a fixed prefix in front, so a bare number never stands for a chat
// in a store that may later hold other kinds of conversation.
export function journalConversationId(sessionId: number): string {
  return `chat-${decodeSessionId(sessionId).id}`;
}
