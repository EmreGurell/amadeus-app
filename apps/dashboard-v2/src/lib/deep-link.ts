import { LOCAL_ENV, knownServers, type ServerView } from "@/lib/connection-client";
import { sha256Hex } from "@/lib/sha256";
import { decodeSessionId, encodeSessionId } from "@/lib/session-ref";
import type { Route } from "@/app-route-history";

// amadeus://chat/<id>[?server=<server key>]: opens a chat. `id` is the id the chat has on the machine it
// lives on (not the shell id the UI keys by). A server chat names its server by a short hash of its origin
// (scheme, host, port): the same on every install, and the address itself never shows up in a link (the screen
// is recorded). The install-local server record id never leaves the window either. The receiving install hashes
// the origins of the servers it has saved and picks the match. Only what the link says is trusted: the id must
// be a plain positive integer and the key 16 hex digits; anything else in the link is refused.
const SCHEME = "amadeus:";
const MAX_ID = 2 ** 32 - 1;

export function serverOrigin(address: string): string | null {
  try {
    const url = new URL(address.trim());
    if (url.protocol !== "https:" && url.protocol !== "http:") return null;
    return url.origin;
  } catch { return null; }
}

const KEY_LENGTH = 16;
export function serverKey(origin: string): string { return sha256Hex(`amadeus-server:${origin}`).slice(0, KEY_LENGTH); }
const KEY_PATTERN = /^[0-9a-f]{16}$/;

// null when the chat lives on a server this window cannot name (the list is not loaded, or the server is gone).
export function chatDeepLink(shellSessionId: number, servers: ServerView[] | undefined = knownServers()?.servers): string | null {
  const ref = decodeSessionId(shellSessionId);
  const base = `amadeus://chat/${ref.id}`;
  if (ref.target === LOCAL_ENV) return base;
  const server = servers?.find((item) => item.id === ref.target);
  const origin = server ? serverOrigin(server.url) : null;
  return origin ? `${base}?server=${serverKey(origin)}` : null;
}

type ParsedLink = { id: number; key: string | null };

function parseChatLink(link: string): ParsedLink | null {
  let url: URL;
  try { url = new URL(link.trim()); } catch { return null; }
  if (url.protocol !== SCHEME || url.hostname !== "chat" || url.username || url.password || url.port || url.hash) return null;
  const match = /^\/(\d{1,10})\/?$/.exec(url.pathname);
  if (!match) return null;
  const id = Number(match[1]);
  if (id < 1 || id > MAX_ID) return null;
  if ([...url.searchParams.keys()].some((key) => key !== "server") || url.searchParams.getAll("server").length > 1) return null;
  const key = url.searchParams.get("server");
  if (key === null) return { id, key: null };
  return KEY_PATTERN.test(key) ? { id, key } : null;
}

export function isChatDeepLink(link: string): boolean { return parseChatLink(link) !== null; }

export type DeepLinkResult =
  | { kind: "route"; route: Route }
  | { kind: "unknown-server" }
  | { kind: "invalid" };

export function resolveDeepLink(link: string, servers: ServerView[] | null | undefined): DeepLinkResult {
  const parsed = parseChatLink(link);
  if (!parsed) return { kind: "invalid" };
  if (parsed.key === null) return { kind: "route", route: { page: "chat", sessionId: parsed.id } };
  const server = servers?.find((item) => {
    const origin = serverOrigin(item.url);
    return origin !== null && serverKey(origin) === parsed.key;
  });
  if (!server) return { kind: "unknown-server" };
  return { kind: "route", route: { page: "chat", sessionId: encodeSessionId(server.id, parsed.id) } };
}

// The window's own wire for links that arrive from outside: whoever receives one (the OS, a paste) dispatches
// this event and App navigates; nothing else needs to know where the link came from.
export const DEEP_LINK_EVENT = "amadeus:deep-link";
export function dispatchDeepLink(link: string): void {
  window.dispatchEvent(new CustomEvent<string>(DEEP_LINK_EVENT, { detail: link }));
}
