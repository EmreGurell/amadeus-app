import { resultDraftForScope, showWorkspaceStart } from "@/lib/chat-workspace";
import { routeHistoryReducer, INITIAL_ROUTE_HISTORY } from "@/app-route-history";
import { readWorkspaceScroll, writeWorkspaceScroll } from "@/lib/chat-workspace";
import { chatWorkspaceKey, openWorkspaceTab, promoteWorkspaceTab, writeWorkspaceDraft, readWorkspaceDraft, clearWorkspaceDraft, moveWorkspaceDraft, type ChatRoute } from "@/lib/chat-workspace";
const draft: ChatRoute = { page: "chat", sessionId: null, draftId: 12 };
const session: ChatRoute = { page: "chat", sessionId: 42 };
it("deduplicates sidebar/history visits while keeping independent new drafts", () => {
 const tabs = openWorkspaceTab([], draft);
 expect(openWorkspaceTab(tabs, { ...draft })).toBe(tabs);
 expect(openWorkspaceTab(tabs, { ...draft, draftId: 13 })).toHaveLength(2);
 expect(chatWorkspaceKey(session)).toBe("session:42");
});
it("promotes a draft in-place and preserves existing session tabs on repeated callbacks", () => {
 const result = promoteWorkspaceTab([draft, session], draft, 42);
 expect(result).toEqual([session]);
 expect(promoteWorkspaceTab(result, draft, 42)).toBe(result);
});
it("keeps independent drafts and moves a draft to its persisted session", () => {
 const value = { text: "first draft", skillIds: ["skill-a"], skills: [] };
 writeWorkspaceDraft("draft:12", value);
 writeWorkspaceDraft("draft:13", { ...value, text: "second draft" });
 moveWorkspaceDraft("draft:12", "session:42");
 expect(readWorkspaceDraft("draft:12")).toBeUndefined();
 expect(readWorkspaceDraft("session:42")).toEqual(value);
 expect(readWorkspaceDraft("draft:13")?.text).toBe("second draft");
});
it("does not resurrect a closed draft when the screen cleanup runs", () => {
 clearWorkspaceDraft("draft:12");
 writeWorkspaceDraft("draft:12", { text: "stale cleanup", skillIds: [], skills: [] });
 expect(readWorkspaceDraft("draft:12")).toBeUndefined();
 openWorkspaceTab([], draft);
 writeWorkspaceDraft("draft:12", { text: "reopened", skillIds: [], skills: [] });
 expect(readWorkspaceDraft("draft:12")?.text).toBe("reopened");
});

it("moves a background draft's reading position to the persisted session", () => {
 writeWorkspaceScroll("draft:scroll", 240);
 moveWorkspaceDraft("draft:scroll", "session:scroll");
 expect(readWorkspaceScroll("session:scroll")).toBe(240);
 expect(readWorkspaceScroll("draft:scroll")).toBeUndefined();
});
it("promotes all history entries without switching the active background target", () => {
 let history = routeHistoryReducer(INITIAL_ROUTE_HISTORY, { type: "navigate", route: draft });
 history = routeHistoryReducer(history, { type: "navigate", route: { ...draft, draftId: 13 } });
 const index = history.index;
 history = routeHistoryReducer(history, { type: "promoteDraft", draftId: 12, sessionId: 42 });
 expect(history.index).toBe(index);
 expect(history.routes[index]).toMatchObject({ sessionId: null, draftId: 13 });
 history = routeHistoryReducer(history, { type: "back" });
 expect(history.routes[history.index]).toEqual(session);
});

it("centers only an actual empty start and keeps transcript loading or history in the normal layout", () => {
 const base = { savedSession: false, loading: false, sending: false, historyLoaded: false, items: [] };
 expect(showWorkspaceStart(base)).toBe(true);
 expect(showWorkspaceStart({ ...base, sending: true })).toBe(false);
 expect(showWorkspaceStart({ ...base, savedSession: true })).toBe(false);
 expect(showWorkspaceStart({ ...base, savedSession: true, loading: true })).toBe(false);
 expect(showWorkspaceStart({ ...base, savedSession: true, historyLoaded: true, items: [{ kind: "user" }, { kind: "text" }] })).toBe(false);
 expect(showWorkspaceStart({ ...base, savedSession: true, historyLoaded: true })).toBe(true);
 expect(showWorkspaceStart({ ...base, items: [{ kind: "error" }] })).toBe(false);
});


it("preserves edited result drafts when returning while seeding new result drafts", () => {
 const key = "draft:result-regression";
 expect(resultDraftForScope(key, "sonuç", [])).toMatchObject({ text: "sonuç", skillIds: [] });
 writeWorkspaceDraft(key, { text: "düzenlenmiş", skillIds: ["skill"], skills: [], env: "remote" });
 expect(resultDraftForScope(key, "sonuç", [])).toMatchObject({ text: "düzenlenmiş", skillIds: ["skill"], env: "remote" });
});
