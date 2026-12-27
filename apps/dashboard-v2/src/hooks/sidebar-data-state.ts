import { groupSessionsByProject } from "../components/app/chat-session-groups.ts";
import type { RepoGroup } from "../components/app/app-sidebar.tsx";
import type { ChatSession, GroupRoom, Project } from "../lib/api.ts";

export type SidebarStatus = "loading" | "ready" | "error";
// A signed-in server whose chats could not be read this time.
export interface SidebarServer { id: string; name: string }

export interface SidebarDataState {
  repos: RepoGroup[];
  projects: Project[];
  sessions: ChatSession[];
  listed: ChatSession[];
  rooms: GroupRoom[];
  // Name of every saved server by id, for the label on its chats.
  serverNames: Record<string, string>;
  unreachable: SidebarServer[];
  homeDir: string;
  status: SidebarStatus;
  hasLoaded: boolean;
}

export type SidebarDataAction =
  | { type: "loadStarted" }
  | { type: "loadSucceeded"; projects: Project[]; sessions: ChatSession[]; rooms?: GroupRoom[];
    // The chats listed in the sidebar, when fewer than `sessions`: the last-known
    // chats of a server that did not answer stay known (a route to one is not
    // a deleted chat) but are not listed.
    listed?: ChatSession[];
    serverNames?: Record<string, string>; unreachable?: SidebarServer[] }
  | { type: "homeDirLoaded"; homeDir: string }
  | { type: "loadFailed" };

export const INITIAL_SIDEBAR_DATA_STATE: SidebarDataState = {
  repos: [],
  projects: [],
  sessions: [],
  listed: [],
  rooms: [],
  serverNames: {},
  unreachable: [],
  homeDir: "",
  status: "loading",
  hasLoaded: false,
};

export function sidebarDataReducer(state: SidebarDataState, action: SidebarDataAction): SidebarDataState {
  switch (action.type) {
    case "loadStarted":
      return state.hasLoaded ? state : { ...state, status: "loading" };
    case "loadSucceeded":
      const rooms = action.rooms ?? state.rooms;
      return {
        repos: groupSessionsByProject(action.projects, action.listed ?? action.sessions, rooms, state.homeDir),
        projects: action.projects,
        sessions: action.sessions,
        listed: action.listed ?? action.sessions,
        rooms,
        serverNames: action.serverNames ?? {},
        unreachable: action.unreachable ?? [],
        homeDir: state.homeDir,
        status: "ready",
        hasLoaded: true,
      };
    case "homeDirLoaded":
      return {
        ...state,
        homeDir: action.homeDir,
        repos: groupSessionsByProject(state.projects, state.listed, state.rooms, action.homeDir),
      };
    case "loadFailed":
      return state.hasLoaded ? { ...state, status: "ready" } : { ...state, status: "error" };
  }
}
