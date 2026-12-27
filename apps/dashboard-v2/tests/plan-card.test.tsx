/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

const plan = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "p1", kind: "tool", tool: "ExitPlanMode", input: { plan: "## Adımlar\n\n1. Testi yaz\n2. Kartı ekle" },
  completed: true, ...extra,
});

async function mount(items: TranscriptItem[]) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<AssistantTurn turn={{ items }} assistant={{ label: "" }} sending={false} latest={false}
      canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />);
  });
}

describe("plan card", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("renders the plan of an ExitPlanMode call as a card with its markdown body", async () => {
    await mount([plan()]);
    const card = container.querySelector("[data-plan-card]");
    expect(card).not.toBeNull();
    expect(card!.textContent).toContain("Plan");
    expect(card!.textContent).toContain("Adımlar");
    expect(card!.textContent).toContain("Kartı ekle");
    expect(container.textContent).not.toContain("Parametreler");
  });

  it("recognises the MCP-prefixed tool name", async () => {
    await mount([plan({ tool: "mcp__amadeus__ExitPlanMode" })]);
    expect(container.querySelector("[data-plan-card]")).not.toBeNull();
  });

  it("is display-only: no approve or reject controls", async () => {
    await mount([plan()]);
    const labels = [...container.querySelectorAll("[data-plan-card] button")].map((button) => button.textContent);
    expect(labels.some((label) => /onayla|reddet/i.test(label ?? ""))).toBe(false);
  });

  it("falls back to the generic row when the call carries no plan text", async () => {
    await mount([plan({ input: { plan: "  " } }), plan({ id: "p2", input: null })]);
    expect(container.querySelector("[data-plan-card]")).toBeNull();
  });

  it("falls back to the generic row for a failed call", async () => {
    await mount([plan({ isError: true })]);
    expect(container.querySelector("[data-plan-card]")).toBeNull();
  });
});
