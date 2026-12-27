/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/app/confirm-dialog";
import { AgentPermissionsList } from "@/components/app/customize/agent-permissions-list";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));

vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

let root: Root | undefined;

const entries = [
  { agent_id: "reviewer", signature: "bash:git status", summary: "git status", granted_at: "2026-10-10T10:00:00+03:00" },
  { agent_id: "", signature: "post_to_room:*", summary: "legacy", granted_at: "2026-09-13T20:04:19+03:00" },
];

async function mount(agentId: string | null) {
  const container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<ConfirmProvider><AgentPermissionsList agentId={agentId} agentName="Reviewer" /></ConfirmProvider>);
  });
}

const buttons = (label: string) => [...document.querySelectorAll("button")].filter((button) => button.textContent?.trim() === label);

describe("AgentPermissionsList", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    mocks.apiJson.mockReset();
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("renders nothing for an agent that is not saved yet", async () => {
    await mount(null);

    expect(document.body.textContent).toBe("");
    expect(mocks.apiJson).not.toHaveBeenCalled();
  });

  it("separates the agent's own permissions from the global ones", async () => {
    mocks.apiJson.mockResolvedValue({ entries });
    await mount("reviewer");

    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/harness/allowlist?agent_id=reviewer");
    const text = document.body.textContent ?? "";
    expect(text).toContain("Reviewer için");
    expect(text).toContain("Tüm botlar için");
    expect(text).toContain("bash:git status");
    expect(text).toContain("post_to_room:*");
  });

  it("renders filesystem signatures as readable permissions", async () => {
    mocks.apiJson.mockResolvedValue({ entries: [
      { ...entries[0], signature: "fsroot:r:/allowed/repo-one" },
      { ...entries[0], signature: "fsroot:rw:/allowed/repo-two" },
    ] });
    await mount("reviewer");
    expect(document.body.textContent).toContain("/allowed/repo-one · okuma");
    expect(document.body.textContent).toContain("/allowed/repo-two · okuma ve yazma");
    expect(document.body.textContent).not.toContain("fsroot:");
  });

  it("shows the empty state when there is nothing stored", async () => {
    mocks.apiJson.mockResolvedValue({ entries: [] });
    await mount("reviewer");

    expect(document.body.textContent).toContain("Henüz kalıcı izin yok.");
  });

  it("revokes one entry only after the confirm dialog is accepted", async () => {
    mocks.apiJson.mockImplementation(async (_service: string, method: string) => (method === "GET" ? { entries } : undefined));
    await mount("reviewer");

    await act(async () => { buttons("Kaldır")[0]!.click(); });
    expect(mocks.apiJson).toHaveBeenCalledTimes(1); // nothing is revoked before the answer

    const dialog = document.querySelector('[role="dialog"]')!;
    const confirmButton = [...dialog.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Kaldır")!;
    await act(async () => { confirmButton.click(); });

    expect(mocks.apiJson).toHaveBeenLastCalledWith("gateway", "DELETE",
      "/v1/harness/allowlist?agent_id=reviewer&signature=bash%3Agit%20status");
    expect(document.body.textContent).not.toContain("bash:git status");
    expect(document.body.textContent).toContain("post_to_room:*");
  });

  it("revokes a global entry with an empty agent_id and warns it affects everyone", async () => {
    mocks.apiJson.mockImplementation(async (_service: string, method: string) => (method === "GET" ? { entries } : undefined));
    await mount("reviewer");

    await act(async () => { buttons("Kaldır")[1]!.click(); });
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain("tüm botlar için geçerli");
    await act(async () => {
      [...dialog.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Kaldır")!.click();
    });

    expect(mocks.apiJson).toHaveBeenLastCalledWith("gateway", "DELETE",
      "/v1/harness/allowlist?agent_id=&signature=post_to_room%3A*");
  });
});
