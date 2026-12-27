import type { ApprovalMode } from "@/lib/api";

export interface ChatApprovalDefaultSources {
  // The mode of a composer carried over from another window, when it belongs to this chat.
  transferred?: ApprovalMode | null;
  // The chat's own saved mode; a draft has none yet.
  saved?: ApprovalMode | null;
  // The draft is a branch of another chat (an edited message or "branch here").
  branch: boolean;
  // The mode saved on the chat the draft was opened from.
  parent?: ApprovalMode | null;
  // The mode a quick chat was started with.
  quickChat?: ApprovalMode | null;
  // The default of the agent the chat talks to; a plain brand chat has none.
  agent?: ApprovalMode | null;
}

// The approval mode a chat shows before the user picks one, most specific source first. A branch continues its
// parent's conversation, so it starts in the parent's mode instead of falling back to the agent's default. A chat
// continued from an accepted task result is a new conversation and is not a branch here: it does not take the task
// chat's mode.
export function defaultChatApprovalMode(sources: ChatApprovalDefaultSources): ApprovalMode {
  return sources.transferred || sources.saved || (sources.branch ? sources.parent : null) || sources.quickChat
    || sources.agent || "ask";
}
