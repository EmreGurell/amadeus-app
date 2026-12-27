import { act } from "react";
import { createRoot } from "react-dom/client";
import { readFileSync } from "node:fs";
import { SidebarChatBrand } from "@/components/app/sidebar-chat-brand";
import { groupSessionsByProject } from "@/components/app/chat-session-groups";
const providers = JSON.parse(readFileSync("../../internal/providers/catalog.json", "utf8")).providers as { id: string; label: string; logo_id: string }[];
it.each(providers)("uses the existing real provider logo for $id", async (provider) => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const node = document.createElement("div"); const root = createRoot(node);
 try {
  await act(async () => root.render(<SidebarChatBrand brand={provider.id} />));
  expect(node.querySelector('[data-chat-brand]')?.getAttribute("data-chat-brand")).toBe(provider.id);
  expect(node.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(provider.label);
  expect(node.querySelector("svg")).not.toBeNull();
 } finally { await act(async () => root.unmount()); }
});
it.each([undefined, null, "", "unknown-provider", "__proto__", "claude-sonnet"])("uses a neutral fallback for missing or unrecognized brand %s", async (brand) => {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const node = document.createElement("div"); const root = createRoot(node);
 try {
  await act(async () => root.render(<SidebarChatBrand brand={brand} />));
  expect(node.querySelector('[data-chat-brand]')?.getAttribute("data-chat-brand")).toBe("unknown");
  expect(node.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe("Sağlayıcı bilgisi yok");
 } finally { await act(async () => root.unmount()); }
});
it("preserves real provider metadata through sidebar grouping without guessing from titles", () => {
 const groups = groupSessionsByProject([], [
  { id: 1, brand: "openrouter", title: "Claude model notes", created_at: "2026-10-27T10:00:00Z", project_id: null, parent_session_id: null },
  { id: 2, title: "GPT notes", created_at: "2026-10-27T10:00:00Z", project_id: null, parent_session_id: null },
 ]);
 expect(groups[0].threads.find((thread) => thread.id === 1)?.brand).toBe("openrouter");
 expect(groups[0].threads.find((thread) => thread.id === 2)?.brand).toBeUndefined();
});
it("resolves registered agents only and falls back to the provider logo otherwise", async () => {
 const { resolveSidebarChatAgent } = await import("@/components/app/sidebar-chat-brand");
 const agents = [{ id: "reviewer", name: "Reviewer", brand: "claude", engine: null, disabled: false }];
 expect(resolveSidebarChatAgent("reviewer", agents)?.name).toBe("Reviewer");
 expect(resolveSidebarChatAgent("claude", agents)).toBeNull();
 expect(resolveSidebarChatAgent(null, agents)).toBeNull();
 expect(resolveSidebarChatAgent(undefined, agents)).toBeNull();
 expect(resolveSidebarChatAgent("reviewer", undefined)).toBeNull();
 expect(resolveSidebarChatAgent("reviewer", [])).toBeNull();
});
