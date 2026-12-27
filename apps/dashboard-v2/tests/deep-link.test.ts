import { beforeEach, expect, it, vi } from "vitest";
import { DEEP_LINK_EVENT, chatDeepLink, dispatchDeepLink, isChatDeepLink, resolveDeepLink, serverKey, serverOrigin } from "@/lib/deep-link";
import type { ServerView } from "@/lib/connection-client";
import { sha256Hex } from "@/lib/sha256";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";

beforeEach(() => { localStorage.clear(); resetSessionSlotsForTests(); });

const server = (id: string, url: string): ServerView => ({ id, name: "n", url, signed_in: true });
const servers = [server("rec-1", "https://Agents.Example.test:443/"), server("rec-2", "http://10.0.0.5:8080/base")];

it("links a local chat by its plain id", () => {
  expect(chatDeepLink(42)).toBe("amadeus://chat/42");
  expect(resolveDeepLink("amadeus://chat/42", servers)).toEqual({ kind: "route", route: { page: "chat", sessionId: 42 } });
  expect(resolveDeepLink("  amadeus://chat/42/  ", [])).toEqual({ kind: "route", route: { page: "chat", sessionId: 42 } });
});

it("names a server chat's server by a short hash of its origin, never the address or the record id", () => {
  const link = chatDeepLink(encodeSessionId("rec-1", 7), servers)!;
  expect(link).toBe(`amadeus://chat/7?server=${serverKey("https://agents.example.test")}`);
  expect(link).toMatch(/^amadeus:\/\/chat\/7\?server=[0-9a-f]{16}$/);
  expect(link).not.toContain("rec-1");
  expect(link).not.toContain("example");
  expect(chatDeepLink(encodeSessionId("rec-2", 3), servers)).toBe(`amadeus://chat/3?server=${serverKey("http://10.0.0.5:8080")}`);
});

it("hashes with real SHA-256", () => {
  expect(sha256Hex("")).toBe("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855");
  expect(sha256Hex("abc")).toBe("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
  expect(sha256Hex("a".repeat(1000))).toBe("41edece42d63e8d9bf515a9ba6932e1c20cbc9f5a5d134645adb5db1b9737ea3");
});

it("opens on another install that saved the same server under a different record id", () => {
  const link = chatDeepLink(encodeSessionId("rec-1", 7), servers)!;
  const other = [server("zzz-9", "https://agents.example.test")];
  expect(resolveDeepLink(link, other)).toEqual({ kind: "route", route: { page: "chat", sessionId: encodeSessionId("zzz-9", 7) } });
});

it("says the server is unknown instead of guessing", () => {
  const link = `amadeus://chat/7?server=${serverKey("https://elsewhere.example.test")}`;
  expect(resolveDeepLink(link, servers)).toEqual({ kind: "unknown-server" });
  expect(resolveDeepLink(link, null)).toEqual({ kind: "unknown-server" });
  expect(localStorage.getItem("amadeus.v2.serverSlots")).toBeNull();
});

it("cannot name a server chat while the server list is not known", () => {
  expect(chatDeepLink(encodeSessionId("rec-1", 7), undefined)).toBeNull();
  expect(chatDeepLink(encodeSessionId("gone", 7), servers)).toBeNull();
});

it("normalizes origins and refuses anything that is not http(s)", () => {
  expect(serverOrigin("HTTPS://Host.Test:443/a/b?c")).toBe("https://host.test");
  expect(serverOrigin("ftp://host.test")).toBeNull();
  expect(serverOrigin("nope")).toBeNull();
});

it.each([
  "", "not a url", "https://chat/1", "amadeus://settings/1", "amadeus://chat", "amadeus://chat/0", "amadeus://chat/-3",
  "amadeus://chat/1.5", "amadeus://chat/abc", "amadeus://chat/99999999999", "amadeus://chat/4294967296",
  "amadeus://chat/1/extra", "amadeus://chat/1#frag", "amadeus://u:p@chat/1", "amadeus://chat/1?x=1", "amadeus://chat/1?server=",
  "amadeus://chat/1?server=local", "amadeus://chat/1?server=constructor", "amadeus://chat/1?server=a&server=b", "javascript:alert(1)",
  "amadeus://chat/1?server=" + encodeURIComponent("https://h.test"), "amadeus://chat/1?server=0123456789abcde", "amadeus://chat/1?server=0123456789ABCDEF",
  "amadeus://chat/1?server=0123456789abcdef0",
])("rejects %j", (link) => {
  expect(resolveDeepLink(link, servers)).toEqual({ kind: "invalid" });
  expect(isChatDeepLink(link)).toBe(false);
});

it("announces an arriving link as a window event", () => {
  const seen = vi.fn();
  const listener = (event: Event) => seen((event as CustomEvent<string>).detail);
  window.addEventListener(DEEP_LINK_EVENT, listener);
  dispatchDeepLink("amadeus://chat/3");
  window.removeEventListener(DEEP_LINK_EVENT, listener);
  expect(seen).toHaveBeenCalledWith("amadeus://chat/3");
});
