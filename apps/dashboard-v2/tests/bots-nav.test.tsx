// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AppSidebar } from "@/components/app/app-sidebar";
import { CustomizePage } from "@/components/app/customize/customize-page";
import { CUSTOMIZE_TABS } from "@/components/app/customize/types";

vi.mock("@/components/app/customize/agents-tab", () => ({ AgentsTab: () => <p>bot-list</p> }));
vi.mock("@/components/app/customize/store-page", () => ({ StorePage: () => <p>store</p>, storeStart: () => ({}) }));
vi.mock("@/components/app/customize/memory-tab", () => ({ MemoryTab: () => null }));

let container: HTMLDivElement;
let root: Root;
const noop = () => undefined;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); });

describe("Botlar in the sidebar", () => {
  const nav = (label: string) => container.querySelector<HTMLButtonElement>(`nav[aria-label="Ana navigasyon"] button[aria-label="${label}"]`)!;
  const mount = async (botsActive: boolean, onNavigate = vi.fn()) => {
    await act(async () => root.render(<AppSidebar activeThreadId={null} activeGroupId={null} activePage="customize" botsActive={botsActive}
      activeProjectId={null} canGoBack={false} canGoForward={false} onBack={noop} onForward={noop} onDeleteThread={async () => {}}
      onDeleteGroup={async () => {}} onNewGroup={noop} onNewProject={noop} onNavigate={onNavigate} onOpenSearch={noop}
      onOpenSettings={noop} onToggle={noop} reload={async () => {}} repos={[]} sessions={[]} status="ready" chatProjects={[]}
      userName="Test" streamingSessionIds={new Set()} />));
    return onNavigate;
  };

  it("opens the bots page", async () => {
    const onNavigate = await mount(false);
    await act(async () => nav("Botlar").click());
    expect(onNavigate).toHaveBeenCalledWith({ page: "customize", tab: "agents" });
  });

  it("lights only the entry whose page is open", async () => {
    await mount(true);
    expect([nav("Botlar").dataset.active, nav("Özelleştir").dataset.active]).toEqual(["true", "false"]);
    await mount(false);
    expect([nav("Botlar").dataset.active, nav("Özelleştir").dataset.active]).toEqual(["false", "true"]);
  });
});

describe("the bots page", () => {
  const mount = (tab: "agents" | "skills") => act(async () => root.render(<CustomizePage onAgentDirtyChange={noop}
    onAgentLeave={noop} onAgentRoute={noop} onTabChange={noop} onTalk={noop} tab={tab} />));

  it("has its own search and no Customize tabs", async () => {
    await mount("agents");
    expect(container.textContent).toContain("bot-list");
    expect(container.querySelector('[role="tablist"]')).toBeNull();
    expect(container.querySelector("input")?.placeholder).toBe("Bot ara…");
  });

  it("is no longer a Customize tab", async () => {
    await mount("skills");
    expect(CUSTOMIZE_TABS.map((tab) => tab.label)).toEqual(["Mağaza", "Bellek"]);
    expect(container.querySelector('[role="tablist"]')?.textContent).not.toContain("Botlar");
  });
});
