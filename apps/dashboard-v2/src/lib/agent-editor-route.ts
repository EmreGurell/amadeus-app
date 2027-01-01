import type { Route, RouteHistoryAction } from "@/app-route-history";
import type { AgentEditorRoute, AgentLeave } from "@/components/app/customize/types";
import { LOCAL_ENV } from "@/lib/connection-client";

const LIST: Route = { page: "customize", tab: "agents" };

// Two routes are the same editor when moving between them must not ask about unsaved changes.
export function isSameAgentEditorRoute(current: Route, next: Route): boolean {
  if (current.page !== "customize" || current.tab !== "agents" || !current.editor
    || next.page !== "customize" || next.tab !== "agents" || !next.editor) return false;
  if (current.editor.mode !== next.editor.mode) return false;
  // The same id on another server is another bot.
  if ((current.editor.env ?? LOCAL_ENV) !== (next.editor.env ?? LOCAL_ENV)) return false;
  if (current.editor.mode === "create") return next.editor.mode === "create" && current.editor.template === next.editor.template;
  return "id" in next.editor && current.editor.id === next.editor.id;
}

export function agentProfileRoute(id: string, env?: string): Route {
  return { page: "customize", tab: "agents", editor: { mode: "profile", id, ...(env && env !== LOCAL_ENV ? { env } : {}) } };
}

// A new bot lands on its profile; an editor opened from a profile goes back to it; everything else, to the list.
export function agentLeaveRoute(editor: AgentEditorRoute | undefined, leave?: AgentLeave): Route {
  if (leave?.toList) return LIST;
  if (editor?.mode === "create" && leave?.saved && leave.id) return agentProfileRoute(leave.id, editor.env);
  if (editor?.mode === "edit" && editor.from === "profile") return agentProfileRoute(editor.id, editor.env);
  return LIST;
}

// Opening the detailed editor from the short form: the short form's route keeps the draft, so going back restores it.
export function routeKeepingDraft(current: Route, next: AgentEditorRoute): Route | null {
  if (current.page !== "customize" || current.tab !== "agents" || current.editor?.mode !== "create" || current.editor.detailed) return null;
  if (next.mode !== "create" || !next.detailed || next.template !== current.editor.template) return null;
  return { ...current, editor: { ...current.editor, draft: next.detailed } };
}

function isProfileRoute(route: Route | undefined, id: string, env?: string): boolean {
  return route?.page === "customize" && route.tab === "agents" && route.editor?.mode === "profile" && route.editor.id === id
    && (route.editor.env ?? LOCAL_ENV) === (env ?? LOCAL_ENV);
}

// Leaving an editor that was opened from a profile steps back onto that profile, so one more back does not show it twice.
export function agentLeaveAction(editor: AgentEditorRoute | undefined, leave: AgentLeave | undefined, previous: Route | undefined): RouteHistoryAction {
  const route = agentLeaveRoute(editor, leave);
  if (editor?.mode === "edit" && editor.from === "profile" && !leave?.toList && isProfileRoute(previous, editor.id, editor.env)) return { type: "back" };
  return { type: leave?.saved ? "replace" : "navigate", route };
}
