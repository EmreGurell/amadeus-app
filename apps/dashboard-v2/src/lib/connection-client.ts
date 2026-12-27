import { useCallback, useEffect, useRef, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { t, tServer } from "@amadeus/chat-core/i18n";

// Servers this Mac can run chats on (S3). Rust owns the sign-in (system
// browser, PKCE, Keychain); the UI only ever sees the saved list. "local" is
// this Mac and is not in the list.
export const LOCAL_ENV = "local";

export interface ServerView { id: string; name: string; url: string; signed_in: boolean }
export interface ServerList {
  servers: ServerView[];
  // "local" or a server id: where a new chat starts.
  default_env: string;
}
// Settings > Sunucular > Test: three separate answers.
export interface ConnectionTest { server: boolean; session: "valid" | "expired" | "none" | "unknown"; gateway: boolean }

// Rust answers with the whole list after every change; anything else is not an answer.
function listOf(value: ServerList | undefined): ServerList {
  if (!value || !Array.isArray(value.servers) || typeof value.default_env !== "string") throw new Error(t("Sunucu listesi okunamadı"));
  return value;
}

export const connectionClient = {
  list: () => invoke<ServerList>("server_list").then(listOf),
  add: (url: string, name: string | null, flowId: string) => invoke<ServerList>("server_add", { url, name, flowId }).then(listOf),
  signIn: (id: string, flowId: string) => invoke<ServerList>("server_sign_in", { id, flowId }).then(listOf),
  signOut: (id: string) => invoke<ServerList>("server_sign_out", { id }).then(listOf),
  rename: (id: string, name: string) => invoke<ServerList>("server_rename", { id, name }).then(listOf),
  remove: (id: string) => invoke<ServerList>("server_remove", { id }).then(listOf),
  setDefault: (id: string) => invoke<ServerList>("server_set_default", { id }).then(listOf),
  test: (id: string) => invoke<ConnectionTest>("server_test", { id }),
  cancel: (flowId: string) => invoke<void>("connection_cancel", { flowId }),
};

export function serverHost(url: string): string {
  try { return new URL(url).host; } catch { return url; }
}

// Rust's errors here are fixed Turkish sentences (never server bodies), so
// they can be shown as they are; anything else gets a generic line.
// The backend's own short message when it is safe to show (no address in it),
// otherwise the generic one.
export function safeErrorMessage(error: unknown, fallback: string): string {
  return typeof error === "string" && error.length < 200 && !/https?:\/\//.test(error)
    ? tServer(error) : fallback;
}

function flowId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

// The saved servers, kept in step with every change made through
// connectionClient (and with other windows, on focus).
const listeners = new Set<(list: ServerList) => void>();
let lastList: ServerList | null = null;
function publish(list: ServerList): ServerList {
  lastList = list;
  for (const listener of listeners) listener(list);
  return list;
}
export function knownServers(): ServerList | null { return lastList; }
// Test hook: forget the cached list.
export function resetServersForTests(): void { lastList = null; }
export function refreshServers(): Promise<ServerList> { return connectionClient.list().then(publish); }

export function useServers(): { list: ServerList | null; error: boolean; reload: () => Promise<ServerList | null> } {
  const [list, setList] = useState<ServerList | null>(lastList);
  const [error, setError] = useState(false);
  const live = useRef(true);
  const reload = useCallback(async () => {
    try {
      const next = await refreshServers();
      if (live.current) setError(false);
      return next;
    } catch {
      if (live.current) setError(true);
      return null;
    }
  }, []);
  useEffect(() => {
    live.current = true;
    listeners.add(setList);
    void reload();
    const onFocus = () => { void reload(); };
    window.addEventListener("focus", onFocus);
    return () => { live.current = false; listeners.delete(setList); window.removeEventListener("focus", onFocus); };
  }, [reload]);
  return { list, error, reload };
}

// Calls that change the list also publish the answer.
export const serverActions = {
  add: (url: string, name: string | null, id: string) => connectionClient.add(url, name, id).then(publish),
  signIn: (serverId: string, id: string) => connectionClient.signIn(serverId, id).then(publish),
  signOut: (id: string) => connectionClient.signOut(id).then(publish),
  rename: (id: string, name: string) => connectionClient.rename(id, name).then(publish),
  remove: (id: string) => connectionClient.remove(id).then(publish),
  setDefault: (id: string) => connectionClient.setDefault(id).then(publish),
};

function signInError(error: unknown): string {
  return safeErrorMessage(error, t("Sunucuya giriş yapılamadı. Yeniden dene."));
}

export type ServerSignIn =
  | { phase: "idle" }
  | { phase: "waiting"; flowId: string }
  | { phase: "failed"; message: string };

// One browser sign-in at a time: adding a server, or signing in to a saved one.
export function useServerSignIn() {
  const [state, setState] = useState<ServerSignIn>({ phase: "idle" });
  const current = useRef<string | null>(null);
  useEffect(() => () => {
    if (current.current) void connectionClient.cancel(current.current).catch(() => {});
    current.current = null;
  }, []);
  const run = useCallback(async (call: (id: string) => Promise<unknown>): Promise<boolean> => {
    const id = flowId();
    current.current = id;
    setState({ phase: "waiting", flowId: id });
    try {
      await call(id);
      if (current.current === id) { current.current = null; setState({ phase: "idle" }); }
      return true;
    } catch (error) {
      if (current.current === id) { current.current = null; setState({ phase: "failed", message: signInError(error) }); }
      return false;
    }
  }, []);
  const add = useCallback((url: string, name: string | null) => run((id) => serverActions.add(url, name, id)), [run]);
  const signIn = useCallback((serverId: string) => run((id) => serverActions.signIn(serverId, id)), [run]);
  const cancel = useCallback(() => {
    const id = current.current;
    current.current = null;
    setState({ phase: "idle" });
    if (id) void connectionClient.cancel(id).catch(() => {});
  }, []);
  return { state, add, signIn, cancel };
}
