import type { Route } from "@/app-route-history";
import type { StoredChatTarget } from "@/components/app/model-picker";
import type { DashboardSkill } from "@/lib/api";
export type ChatRoute = Extract<Route, { page: "chat" }>;
export const chatWorkspaceKey = (route: ChatRoute) => route.sessionId === null ? `draft:${route.draftId ?? 0}` : `session:${route.sessionId}`;
export interface WorkspaceDraft { text: string; skillIds: string[]; skills: DashboardSkill[]; projectId?: number | null; target?: StoredChatTarget | null; env?: string; }
const drafts = new Map<string, WorkspaceDraft>();
export function clearAllWorkspaceDrafts() { drafts.clear(); discarded.clear(); scrollPositions.clear(); }
const discarded = new Set<string>();
export const readWorkspaceDraft = (key: string) => drafts.get(key);
// Nothing typed and no skill chosen. A chat whose draft was never written is still on screen, or unknown: not "unused".
export function isUnusedDraft(key: string): boolean {
 const draft = drafts.get(key);
 return !!draft && !draft.text.trim() && !draft.skillIds.length;
}
export function resultDraftForScope(key: string, prompt: string, skillIds: string[]): WorkspaceDraft {
 return readWorkspaceDraft(key) ?? { text: prompt, skillIds, skills: [] };
}
export const writeWorkspaceDraft = (key: string, draft: WorkspaceDraft) => { if (!discarded.has(key)) drafts.set(key, draft); };
export const clearWorkspaceDraft = (key: string) => { discarded.add(key); drafts.delete(key); scrollPositions.delete(key); };
export function moveWorkspaceDraft(from: string, to: string) {
 const draft = drafts.get(from); if (draft) drafts.set(to, draft); drafts.delete(from);
 const scroll = scrollPositions.get(from);
 if (scroll !== undefined) scrollPositions.set(to, scroll);
 scrollPositions.delete(from);
}
export function openWorkspaceTab(tabs: ChatRoute[], route: ChatRoute): ChatRoute[] {
 const key = chatWorkspaceKey(route);
 discarded.delete(key);
 return tabs.some((tab) => chatWorkspaceKey(tab) === key) ? tabs : [...tabs, route];
}
export function promoteWorkspaceTab(tabs: ChatRoute[], from: ChatRoute, sessionId: number): ChatRoute[] {
 const key = chatWorkspaceKey(from);
 const next: ChatRoute = { page: "chat", sessionId };
 if (!tabs.some((tab) => chatWorkspaceKey(tab) === key)) return tabs;
 return tabs.filter((tab) => tab.sessionId !== sessionId).map((tab) => chatWorkspaceKey(tab) === key ? next : tab);
}

const scrollPositions = new Map<string, number>();
export const readWorkspaceScroll = (key: string) => scrollPositions.get(key);
export const writeWorkspaceScroll = (key: string, top: number) => scrollPositions.set(key, top);

export function showWorkspaceStart({ savedSession, loading, sending, historyLoaded, items }: {
 savedSession: boolean; loading: boolean; sending: boolean; historyLoaded: boolean;
 items: readonly { kind: string }[];
}) {
 return !loading && !sending && (!savedSession || historyLoaded)
   && !items.some((item) => item.kind !== "done");
}
