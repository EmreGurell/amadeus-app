import type { ChatSession } from "@/lib/api";

export interface ChatProjectDraft {
  draftId: number;
  chatProjectId: number | null;
  projectId?: number | null;
}

type DraftRoute = { page: string; sessionId?: number | null; draftId?: number };

export type ChatProjectDraftAction =
  | { type: "handoffAccepted"; draftId: number; chatProjectId?: number | null; projectId?: number | null }
  | { type: "projectChanged"; draftId: number; chatProjectId: number | null }
  | { type: "submissionConsumed"; draftId: number }
  | { type: "sessionCreated"; draftId: number }
  | { type: "routeChanged"; route: DraftRoute };

export function chatProjectDraftReducer(
  state: ChatProjectDraft | null,
  action: ChatProjectDraftAction,
): ChatProjectDraft | null {
  switch (action.type) {
    case "handoffAccepted":
      return action.chatProjectId === undefined
        ? null
        : { draftId: action.draftId, chatProjectId: action.chatProjectId,
          ...(action.projectId !== undefined ? { projectId: action.projectId } : {}) };
    case "projectChanged":
      return {
        draftId: action.draftId,
        chatProjectId: action.chatProjectId,
        ...(state?.draftId === action.draftId && state.projectId !== undefined ? { projectId: state.projectId } : {}),
      };
    case "submissionConsumed":
      return state;
    case "sessionCreated":
      return state?.draftId === action.draftId ? null : state;
    case "routeChanged": {
      const routeIsSameDraft = action.route.page === "chat" && action.route.sessionId === null
        && action.route.draftId === state?.draftId;
      return routeIsSameDraft ? state : null;
    }
  }
}

export function chatProjectIdForDraft(state: ChatProjectDraft | null, draftId?: number): number | null | undefined {
  return state && state.draftId === draftId ? state.chatProjectId : undefined;
}

export function chatProjectIdForChat(
  sessionId: number | null,
  sessions: Pick<ChatSession, "id" | "chat_project_id">[],
  draftChatProjectId?: number | null,
): number | null | undefined {
  if (sessionId === null) return draftChatProjectId;
  return sessions.find((session) => session.id === sessionId)?.chat_project_id ?? null;
}

export function projectIdForDraft(state: ChatProjectDraft | null, draftId?: number): number | null | undefined {
  return state && state.draftId === draftId ? state.projectId : undefined;
}
