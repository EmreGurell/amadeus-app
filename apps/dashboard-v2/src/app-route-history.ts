import type { ReviewRoute } from "./components/app/review/review-page";
import type { NotesRoute } from "./components/app/notes/notes-page";
import type { AgentEditorRoute, CustomizeTab } from "./components/app/customize/types";
import type { AutomationsRoute } from "./components/app/automations/automation-types";
import type { ChatForkSeed } from "./hooks/use-chat-session";

export type Route =
  | { page: "chat"; sessionId: number | null; draftId?: number; fork?: ChatForkSeed }
  | { page: "group-new" }
  | { page: "group-chat"; groupId: string }
  | AutomationsRoute
  | ReviewRoute
  | NotesRoute
  | { page: "customize"; tab: CustomizeTab; editor?: AgentEditorRoute }
  | { page: "project"; projectId: number }
  | { page: "project-chats"; projectId: number }
  | { page: "add-repo" };

export interface RouteHistory {
  routes: Route[];
  index: number;
  deletedSessionIds: ReadonlySet<number>;
  deletedGroupIds: ReadonlySet<string>;
}

export type RouteHistoryAction =
  | { type: "navigate"; route: Route }
  | { type: "replace"; route: Route }
  | { type: "promoteDraft"; draftId: number; sessionId: number }
  | { type: "consumeForkAutoSend"; draftId: number }
  | { type: "chatDeleted"; sessionId: number }
  | { type: "sessionsRefreshed"; sessionIds: readonly number[] | null }
  | { type: "groupDeleted"; groupId: string; replacementRoute?: Route }
  | { type: "groupsRefreshed"; groupIds: readonly string[] | null; replacementRoute?: Route }
  | { type: "back" }
  | { type: "forward" };

export const INITIAL_ROUTE_HISTORY: RouteHistory = {
  routes: [{ page: "chat", sessionId: null, draftId: 0 }],
  index: 0,
  deletedSessionIds: new Set(),
  deletedGroupIds: new Set(),
};

function isDeletedChatRoute(route: Route, deletedSessionIds: ReadonlySet<number>): boolean {
  return route.page === "chat" && route.sessionId !== null && deletedSessionIds.has(route.sessionId);
}

function isDeletedGroupRoute(route: Route, deletedGroupIds: ReadonlySet<string>): boolean {
  return route.page === "group-chat" && deletedGroupIds.has(route.groupId);
}

function navigate(state: RouteHistory, route: Route): RouteHistory {
  if (isDeletedChatRoute(route, state.deletedSessionIds) || isDeletedGroupRoute(route, state.deletedGroupIds)) return state;
  return {
    ...state,
    routes: [...state.routes.slice(0, state.index + 1), route],
    index: state.index + 1,
  };
}

function replace(state: RouteHistory, route: Route): RouteHistory {
  if (isDeletedChatRoute(route, state.deletedSessionIds) || isDeletedGroupRoute(route, state.deletedGroupIds)) return state;
  return {
    ...state,
    routes: state.routes.map((current, index) => index === state.index ? route : current),
  };
}

function removeDeletedSessions(state: RouteHistory, sessionIds: ReadonlySet<number>): RouteHistory {
  const deletedSessionIds = new Set(state.deletedSessionIds);
  for (const sessionId of sessionIds) deletedSessionIds.add(sessionId);
  const isRemoved = (route: Route) => route.page === "chat" && route.sessionId !== null
    && sessionIds.has(route.sessionId);
  const removedBefore = state.routes.slice(0, state.index)
    .filter(isRemoved).length;
  const currentRemoved = isRemoved(state.routes[state.index]);
  const routes = state.routes.filter((route) => !isRemoved(route));
  if (routes.length === 0) {
    return {
      routes: [{ page: "chat", sessionId: null, draftId: 0 }],
      index: 0,
      deletedSessionIds,
      deletedGroupIds: state.deletedGroupIds,
    };
  }
  const previousIndex = currentRemoved ? state.index - removedBefore - 1 : state.index - removedBefore;
  const index = Math.min(Math.max(previousIndex, 0), routes.length - 1);
  return { routes, index, deletedSessionIds, deletedGroupIds: state.deletedGroupIds };
}

function removeDeletedSession(state: RouteHistory, sessionId: number): RouteHistory {
  if (state.deletedSessionIds.has(sessionId)
    && !state.routes.some((route) => route.page === "chat" && route.sessionId === sessionId)) return state;
  return removeDeletedSessions(state, new Set([sessionId]));
}

function removeDeletedGroups(state: RouteHistory, groupIds: ReadonlySet<string>, replacementRoute?: Route): RouteHistory {
  const deletedGroupIds = new Set(state.deletedGroupIds);
  for (const groupId of groupIds) deletedGroupIds.add(groupId);
  const currentRoute = state.routes[state.index];
  const replaceCurrent = replacementRoute !== undefined && currentRoute !== undefined
    && isDeletedGroupRoute(currentRoute, groupIds)
    && !isDeletedGroupRoute(replacementRoute, groupIds)
    && !isDeletedChatRoute(replacementRoute, state.deletedSessionIds);
  const routesWithReplacement = replaceCurrent
    ? state.routes.map((route, index) => index === state.index ? replacementRoute : route)
    : state.routes;
  const isRemoved = (route: Route) => isDeletedGroupRoute(route, groupIds);
  const removedBefore = routesWithReplacement.slice(0, state.index).filter(isRemoved).length;
  const currentRemoved = isRemoved(routesWithReplacement[state.index]);
  const routes = routesWithReplacement.filter((route) => !isRemoved(route));
  if (routes.length === 0) {
    return {
      routes: [{ page: "chat", sessionId: null, draftId: 0 }],
      index: 0,
      deletedSessionIds: state.deletedSessionIds,
      deletedGroupIds,
    };
  }
  const previousIndex = state.index - removedBefore - (currentRemoved ? 1 : 0);
  const index = Math.min(Math.max(previousIndex, 0), routes.length - 1);
  return { routes, index, deletedSessionIds: state.deletedSessionIds, deletedGroupIds };
}

function reconcileSessions(state: RouteHistory, sessionIds: readonly number[] | null): RouteHistory {
  if (sessionIds === null) return state;
  const availableSessionIds = new Set(sessionIds);
  const missingSessionIds = new Set(state.routes.flatMap((route) =>
    route.page === "chat" && route.sessionId !== null && !availableSessionIds.has(route.sessionId)
      ? [route.sessionId] : []));
  return missingSessionIds.size === 0 ? state : removeDeletedSessions(state, missingSessionIds);
}

function reconcileGroups(state: RouteHistory, groupIds: readonly string[] | null, replacementRoute?: Route): RouteHistory {
  if (groupIds === null) return state;
  const availableGroupIds = new Set(groupIds);
  const missingGroupIds = new Set(state.routes.flatMap((route) =>
    route.page === "group-chat" && !availableGroupIds.has(route.groupId) ? [route.groupId] : []));
  return missingGroupIds.size === 0 ? state : removeDeletedGroups(state, missingGroupIds, replacementRoute);
}

function historyMoveIndex(state: RouteHistory, direction: "back" | "forward"): number | null {
  const step = direction === "back" ? -1 : 1;
  for (let index = state.index + step; index >= 0 && index < state.routes.length; index += step) {
    if (!isDeletedChatRoute(state.routes[index], state.deletedSessionIds)
      && !isDeletedGroupRoute(state.routes[index], state.deletedGroupIds)) return index;
  }
  return null;
}

export function historyMoveRoute(state: RouteHistory, direction: "back" | "forward"): Route | null {
  const index = historyMoveIndex(state, direction);
  return index === null ? null : state.routes[index] ?? null;
}

function stepHistory(state: RouteHistory, direction: "back" | "forward"): RouteHistory {
  const index = historyMoveIndex(state, direction);
  return index === null ? state : { ...state, index };
}

function consumeForkAutoSend(state: RouteHistory, draftId: number): RouteHistory {
  return {
    ...state,
    routes: state.routes.map((route) => route.page === "chat" && route.draftId === draftId && route.fork
      ? { ...route, fork: { ...route.fork, autoSend: false } } : route),
  };
}

export function routeHistoryReducer(state: RouteHistory, action: RouteHistoryAction): RouteHistory {
  switch (action.type) {
    case "navigate": return navigate(state, action.route);
    case "replace": return replace(state, action.route);
    case "promoteDraft": return { ...state, routes: state.routes.map((route) =>
      route.page === "chat" && route.sessionId === null && (route.draftId ?? 0) === action.draftId
        ? { page: "chat", sessionId: action.sessionId } : route) };
    case "consumeForkAutoSend": return consumeForkAutoSend(state, action.draftId);
    case "chatDeleted": return removeDeletedSession(state, action.sessionId);
    case "sessionsRefreshed": return reconcileSessions(state, action.sessionIds);
    case "groupDeleted": return removeDeletedGroups(state, new Set([action.groupId]), action.replacementRoute);
    case "groupsRefreshed": return reconcileGroups(state, action.groupIds, action.replacementRoute);
    case "back": return stepHistory(state, "back");
    case "forward": return stepHistory(state, "forward");
    default: return state;
  }
}
