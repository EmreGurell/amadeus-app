import { useCallback, useEffect, useReducer, useRef } from "react";
import { invoke } from "@tauri-apps/api/core";
import type { RepoGroup } from "@/components/app/app-sidebar";
import { FOLDERS_CHANGED_EVENT, addedFolderIds, forgetAddedFolders } from "@/lib/add-folder";
import { apiJson, onBackendReady, onGatewayReady, type ChatSession, type GroupRoom, type Project } from "@/lib/api";
import { LOCAL_ENV, knownServers, refreshServers, useServers } from "@/lib/connection-client";
import { listChatSessions } from "@/lib/chat-session-list";
import { recoverChatTurns } from "@/lib/chat-turn-recovery";
import { ensureServerOwnsResume } from "@/lib/chat-resume-server";
import { catchUpServerResumes } from "@/lib/chat-resume-catchup";
import { INITIAL_SIDEBAR_DATA_STATE, sidebarDataReducer, type SidebarServer, type SidebarStatus } from "./sidebar-data-state";
export { groupSessionsByProject } from "@/components/app/chat-session-groups";

// A server that is down must not hold the list up for long.
const SERVER_LIST_TIMEOUT_MS = 8000;

export function useSidebarData(): {
  repos: RepoGroup[];
  projects: Project[];
  sessions: ChatSession[];
  rooms: GroupRoom[];
  serverNames: Record<string, string>;
  unreachable: SidebarServer[];
  homeDir: string;
  status: SidebarStatus;
  reload: () => Promise<void>;
  reloadSessions: () => Promise<ChatSession[] | null>;
  // The servers (by id) that did not answer the last time, whose chats are unknown, not deleted.
  unreachableTargets: () => ReadonlySet<string>;
} {
  const [sidebarData, dispatch] = useReducer(sidebarDataReducer, INITIAL_SIDEBAR_DATA_STATE);
  const requestId = useRef(0);
  const { list: serverList } = useServers();
  // The last chats each server reported, kept for when it does not answer.
  const lastRemote = useRef(new Map<string, ChatSession[]>());
  const down = useRef<ReadonlySet<string>>(new Set());
  const unreachableTargets = useCallback(() => down.current, []);

  const load = useCallback(async (): Promise<ChatSession[] | false | undefined> => {
    const currentRequest = ++requestId.current;
    dispatch({ type: "loadStarted" });
    const addedBefore = addedFolderIds();
    try {
      // Servers are read alongside this Mac, never instead of it: a server that
      // does not answer in time is one line in the list, not a failed load.
      // An unreadable list is not an empty one: the last known servers stay in charge.
      const servers = await refreshServers().then((value) => value.servers, () => knownServers()?.servers ?? []);
      const signedIn = servers.filter((server) => server.signed_in);
      const [projects, local, rooms, remote] = await Promise.all([
        apiJson<Project[]>("backend", "GET", "/projects"),
        listChatSessions(LOCAL_ENV),
        apiJson<GroupRoom[]>("gateway", "GET", "/v1/rooms").catch(() => null),
        Promise.all(signedIn.map((server) => listChatSessions(server.id, SERVER_LIST_TIMEOUT_MS)
          .then((rows) => ({ server, rows }), () => ({ server, rows: null })))),
      ]);
      if (currentRequest !== requestId.current) return undefined;
      for (const entry of remote) {
        if (entry.rows) lastRemote.current.set(entry.server.id, entry.rows);
      }
      for (const id of [...lastRemote.current.keys()]) {
        if (!signedIn.some((server) => server.id === id)) lastRemote.current.delete(id);
      }
      const listed = [...local, ...remote.flatMap((entry) => entry.rows ?? [])];
      const sessions = [...local, ...remote.flatMap((entry) => entry.rows ?? lastRemote.current.get(entry.server.id) ?? [])];
      const unreachable = remote.filter((entry) => entry.rows === null).map(({ server }) => ({ id: server.id, name: server.name }));
      down.current = new Set(unreachable.map((server) => server.id));
      const serverNames = Object.fromEntries(servers.map((server) => [server.id, server.name]));
      // Then, on a server whose gateway owns automatic resume, the resume turns its turn listing no longer has are
      // brought in from its journal (VPS-2b): in the background, bounded, never holding the list up.
      void recoverChatTurns(sessions).catch(() => { /* Retried on the next gateway/data reload. */ })
        .then(() => catchUpServerResumes(sessions));
      // Whether each listed server's gateway owns automatic resume (VPS-2a), learned in the background (cached per
      // server): deleting one of its chats then knows whether to cancel there without waiting on it.
      for (const entry of remote) if (entry.rows) void ensureServerOwnsResume(entry.server.id);
      forgetAddedFolders(addedBefore);
      dispatch({ type: "loadSucceeded", projects, sessions, listed, serverNames, unreachable, ...(rooms !== null ? { rooms } : {}) });
      return sessions;
    } catch {
      if (currentRequest === requestId.current) {
        dispatch({ type: "loadFailed" });
        return false;
      }
      return undefined;
    }
  }, []);

  const reload = useCallback(async () => {
    await load();
  }, [load]);
  const reloadSessions = useCallback(async () => {
    const sessions = await load();
    return Array.isArray(sessions) ? sessions : null;
  }, [load]);

  // A folder added from a menu (a chat's, an automation's) belongs in every list.
  useEffect(() => {
    const onFoldersChanged = () => { void load(); };
    window.addEventListener(FOLDERS_CHANGED_EVENT, onFoldersChanged);
    return () => window.removeEventListener(FOLDERS_CHANGED_EVENT, onFoldersChanged);
  }, [load]);

  // Signing in to, adding or removing a server changes whose chats are listed.
  const serverKey = serverList?.servers.filter((server) => server.signed_in).map((server) => server.id).join(",") ?? null;
  const serverKeyRef = useRef<string | null>(null);
  useEffect(() => {
    if (serverKey === null || serverKeyRef.current === serverKey) { serverKeyRef.current = serverKey; return; }
    const first = serverKeyRef.current === null;
    serverKeyRef.current = serverKey;
    if (!first) void load();
  }, [serverKey, load]);

  useEffect(() => {
    let live = true;
    let backendReadySeen = false;
    let initialLoadFailed: boolean | undefined;
    let unlisten: (() => void) | undefined;
    let unlistenGateway: (() => void) | undefined;

    const start = async () => {
      void invoke<string>("desktop_home_dir").then((homeDir) => {
        if (live) dispatch({ type: "homeDirLoaded", homeDir });
      }).catch((error: unknown) => {
        console.warn("Kullanıcı dizini alınamadı:", error);
      });
      unlisten = await onBackendReady(() => {
        backendReadySeen = true;
        if (!live || initialLoadFailed !== true) return;
        unlisten?.();
        void load();
      });
      unlistenGateway = await onGatewayReady(() => {
        if (live) void load();
      });
      if (!live) {
        unlisten();
        unlistenGateway();
        return;
      }

      void load().then((loaded) => {
        if (!live) return;
        if (loaded !== false) {
          unlisten?.();
          return;
        }
        initialLoadFailed = true;
        if (backendReadySeen) {
          unlisten?.();
          void load();
        }
      });
    };
    void start();

    return () => {
      live = false;
      unlisten?.();
      unlistenGateway?.();
      requestId.current += 1;
    };
  }, [load]);

  // Names follow the saved list at once (a rename), not the last chat load.
  const serverNames = serverList ? Object.fromEntries(serverList.servers.map((server) => [server.id, server.name])) : sidebarData.serverNames;
  const unreachable = sidebarData.unreachable.map((server) => ({ ...server, name: serverNames[server.id] ?? server.name }));

  return {
    repos: sidebarData.repos,
    projects: sidebarData.projects,
    sessions: sidebarData.sessions,
    rooms: sidebarData.rooms,
    serverNames,
    unreachable,
    homeDir: sidebarData.homeDir,
    status: sidebarData.status,
    reload,
    reloadSessions,
    unreachableTargets,
  };
}
