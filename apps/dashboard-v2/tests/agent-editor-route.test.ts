import { INITIAL_ROUTE_HISTORY, routeHistoryReducer, type Route } from "@/app-route-history";
import { agentLeaveAction, agentLeaveRoute, agentProfileRoute, isSameAgentEditorRoute, routeKeepingDraft } from "@/lib/agent-editor-route";

const list: Route = { page: "customize", tab: "agents" };
const edit = (id: string, from?: "profile"): Route => ({ page: "customize", tab: "agents", editor: { mode: "edit", id, ...(from ? { from } : {}) } });
const create = (template?: "sales"): Route => ({ page: "customize", tab: "agents", editor: { mode: "create", ...(template ? { template } : {}) } });

describe("isSameAgentEditorRoute", () => {
  it("matches the profile of the same bot only", () => {
    expect(isSameAgentEditorRoute(agentProfileRoute("coder"), agentProfileRoute("coder"))).toBe(true);
    expect(isSameAgentEditorRoute(agentProfileRoute("coder"), agentProfileRoute("qa"))).toBe(false);
    expect(isSameAgentEditorRoute(agentProfileRoute("coder"), edit("coder"))).toBe(false);
    expect(isSameAgentEditorRoute(edit("coder"), agentProfileRoute("coder"))).toBe(false);
  });

  it("keeps the old edit and create rules", () => {
    expect(isSameAgentEditorRoute(edit("coder"), edit("coder", "profile"))).toBe(true);
    expect(isSameAgentEditorRoute(edit("coder"), edit("qa"))).toBe(false);
    expect(isSameAgentEditorRoute(create("sales"), create("sales"))).toBe(true);
    expect(isSameAgentEditorRoute(create("sales"), create())).toBe(false);
    expect(isSameAgentEditorRoute(create("sales"), { page: "customize", tab: "agents", editor: { mode: "create", template: "sales", detailed: { id: "x", name: "x", persona: "p", task: "t", skillIds: [] } } })).toBe(true);
    expect(isSameAgentEditorRoute(list, edit("coder"))).toBe(false);
    expect(isSameAgentEditorRoute(edit("coder"), { page: "customize", tab: "skills" })).toBe(false);
  });
});

describe("agentLeaveRoute", () => {
  it("goes back to the profile an editor was opened from, and to the list otherwise", () => {
    expect(agentLeaveRoute({ mode: "edit", id: "coder", from: "profile" })).toEqual(agentProfileRoute("coder"));
    expect(agentLeaveRoute({ mode: "edit", id: "coder", from: "profile" }, { saved: true, id: "coder" })).toEqual(agentProfileRoute("coder"));
    expect(agentLeaveRoute({ mode: "edit", id: "coder" })).toEqual(list);
    expect(agentLeaveRoute({ mode: "edit", id: "coder" }, { saved: true, id: "coder" })).toEqual(list);
  });

  it("lands on the profile of a bot that was just created", () => {
    expect(agentLeaveRoute({ mode: "create", template: "sales" }, { saved: true, id: "satis-elemani-2" })).toEqual(agentProfileRoute("satis-elemani-2"));
    expect(agentLeaveRoute({ mode: "create" })).toEqual(list);
  });

  it("goes to the list when asked to, from anywhere", () => {
    expect(agentLeaveRoute({ mode: "edit", id: "coder", from: "profile" }, { toList: true })).toEqual(list);
    expect(agentLeaveRoute({ mode: "profile", id: "coder" }, { toList: true })).toEqual(list);
  });
});

describe("agentLeaveAction", () => {
  const fromProfile = { mode: "edit", id: "coder", from: "profile" } as const;

  it("steps back onto the profile it came from, after save and after cancel", () => {
    expect(agentLeaveAction(fromProfile, undefined, agentProfileRoute("coder"))).toEqual({ type: "back" });
    expect(agentLeaveAction(fromProfile, { saved: true, id: "coder" }, agentProfileRoute("coder"))).toEqual({ type: "back" });
  });

  it("falls back to the plain route when the profile is not right behind", () => {
    expect(agentLeaveAction(fromProfile, { saved: true, id: "coder" }, list)).toEqual({ type: "replace", route: agentProfileRoute("coder") });
    expect(agentLeaveAction(fromProfile, undefined, undefined)).toEqual({ type: "navigate", route: agentProfileRoute("coder") });
    expect(agentLeaveAction({ mode: "create", template: "sales" }, { saved: true, id: "b" }, list)).toEqual({ type: "replace", route: agentProfileRoute("b") });
  });

  it("goes to the list for a deleted bot instead of stepping back onto its profile", () => {
    expect(agentLeaveAction(fromProfile, { toList: true }, agentProfileRoute("coder"))).toEqual({ type: "navigate", route: list });
  });

  it("leaves no second copy of the profile in history", () => {
    let state = INITIAL_ROUTE_HISTORY;
    for (const route of [list, agentProfileRoute("coder"), edit("coder", "profile")]) state = routeHistoryReducer(state, { type: "navigate", route });
    state = routeHistoryReducer(state, agentLeaveAction(fromProfile, { saved: true, id: "coder" }, state.routes[state.index - 1]));
    expect(state.routes[state.index]).toEqual(agentProfileRoute("coder"));
    state = routeHistoryReducer(state, { type: "back" });
    expect(state.routes[state.index]).toEqual(list);
  });
});

describe("routeKeepingDraft", () => {
  const draft = { id: "x", name: "Ayşe", persona: "p", task: "t", skillIds: ["gmail"] };

  it("keeps the draft on the short form's own route before the detailed editor opens", () => {
    expect(routeKeepingDraft(create("sales"), { mode: "create", template: "sales", detailed: draft }))
      .toEqual({ page: "customize", tab: "agents", editor: { mode: "create", template: "sales", draft } });
  });

  it("does nothing for any other move", () => {
    expect(routeKeepingDraft(create("sales"), { mode: "edit", id: "x" })).toBeNull();
    expect(routeKeepingDraft(create("sales"), { mode: "create", template: "sales" })).toBeNull();
    expect(routeKeepingDraft(edit("x"), { mode: "create", detailed: draft })).toBeNull();
    expect(routeKeepingDraft(list, { mode: "create", detailed: draft })).toBeNull();
  });

  it("makes back return to the short form with the draft", () => {
    let state = routeHistoryReducer(INITIAL_ROUTE_HISTORY, { type: "navigate", route: create("sales") });
    const kept = routeKeepingDraft(state.routes[state.index], { mode: "create", template: "sales", detailed: draft })!;
    state = routeHistoryReducer(state, { type: "replace", route: kept });
    state = routeHistoryReducer(state, { type: "navigate", route: { page: "customize", tab: "agents", editor: { mode: "create", template: "sales", detailed: draft } } });
    state = routeHistoryReducer(state, { type: "back" });
    expect(state.routes[state.index]).toEqual(kept);
  });
});

describe("a server's bot", () => {
  const editor = { mode: "edit", id: "coder", from: "profile", env: "remote" } as const;

  it("is not the same editor as the bot of this computer with the same id", () => {
    expect(isSameAgentEditorRoute(agentProfileRoute("coder", "remote"), agentProfileRoute("coder"))).toBe(false);
    expect(isSameAgentEditorRoute(agentProfileRoute("coder", "remote"), agentProfileRoute("coder", "remote"))).toBe(true);
  });

  it("keeps its server when leaving the editor, and a local profile route has no env key", () => {
    expect(agentLeaveRoute(editor)).toEqual(agentProfileRoute("coder", "remote"));
    expect(agentLeaveRoute({ mode: "create", env: "remote" }, { saved: true, id: "yeni" })).toEqual(agentProfileRoute("yeni", "remote"));
    expect(agentProfileRoute("coder", "local")).toEqual(agentProfileRoute("coder"));
    expect(JSON.stringify(agentProfileRoute("coder"))).not.toContain("env");
  });

  it("steps back only onto the profile of its own server", () => {
    expect(agentLeaveAction(editor, undefined, agentProfileRoute("coder", "remote"))).toEqual({ type: "back" });
    expect(agentLeaveAction(editor, undefined, agentProfileRoute("coder"))).toEqual({ type: "navigate", route: agentProfileRoute("coder", "remote") });
  });
});

describe("profile route round trip", () => {
  it("list, profile, editor, back to the profile, and history still steps through it", () => {
    let state = INITIAL_ROUTE_HISTORY;
    const go = (route: Route) => { state = routeHistoryReducer(state, { type: "navigate", route }); };
    go(list);
    go(agentProfileRoute("coder"));
    go(edit("coder", "profile"));
    expect(state.routes[state.index]).toEqual(edit("coder", "profile"));
    go(agentLeaveRoute({ mode: "edit", id: "coder", from: "profile" }));
    expect(state.routes[state.index]).toEqual(agentProfileRoute("coder"));
    state = routeHistoryReducer(state, { type: "back" });
    expect(state.routes[state.index]).toEqual(edit("coder", "profile"));
    state = routeHistoryReducer(state, { type: "forward" });
    expect(state.routes[state.index]).toEqual(agentProfileRoute("coder"));
  });

  it("replaces the finished short form with the new bot's profile", () => {
    let state = routeHistoryReducer(INITIAL_ROUTE_HISTORY, { type: "navigate", route: list });
    state = routeHistoryReducer(state, { type: "navigate", route: create("sales") });
    state = routeHistoryReducer(state, { type: "replace", route: agentLeaveRoute({ mode: "create", template: "sales" }, { saved: true, id: "satis-elemani" }) });
    expect(state.routes.map((route) => route.page === "customize" ? route.editor?.mode ?? "list" : route.page)).toEqual(["chat", "list", "profile"]);
    state = routeHistoryReducer(state, { type: "back" });
    expect(state.routes[state.index]).toEqual(list);
  });
});
