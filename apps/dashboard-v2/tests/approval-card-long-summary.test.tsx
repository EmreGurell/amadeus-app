/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApprovalCard } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

// H7.2b: CronCreate's card is the generic one, carrying the gateway's
// multi-line summary with the prompt in full. It has to read as lines, wrap,
// and scroll instead of growing without end.

let root: Root | undefined;
let container: HTMLDivElement;

const longPrompt = Array.from({ length: 120 }, (_, i) => `Satır ${i + 1}: ${"çok uzun bir kelime ".repeat(8)}`).join("\n");
const summary = ["Zamanlanmış iş: Rapor", "Zaman: Her gün 09:00 (Europe/Istanbul)", "Nerede: Yalnız bu bilgisayar açıkken koşar", "Görev metni:", longPrompt].join("\n");

const cronCard = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "i1", kind: "approval", approvalId: "ap-1", tool: "CronCreate", risk: "write", onceOnly: true,
  input: { name: "Rapor", schedule: { type: "daily", at: "09:00" }, timezone: "Europe/Istanbul", runner: "desktop" }, summary, ...extra,
});

async function mount(item: TranscriptItem) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(<ApprovalCard item={item} pending={false} decide={vi.fn()} />); });
}

describe("a card with a long, multi-line summary", () => {
  beforeEach(() => { (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true; });
  afterEach(async () => { await act(async () => { root?.unmount(); }); root = undefined; document.body.innerHTML = ""; });

  it("keeps the line breaks, wraps long words and scrolls inside a bounded height", async () => {
    await mount(cronCard());
    const block = [...container.querySelectorAll("p, pre")].find((el) => el.textContent?.includes("Görev metni:"));
    expect(block).toBeDefined();
    expect(block!.textContent).toContain("Satır 120");
    const cls = block!.className;
    expect(cls).toContain("whitespace-pre-wrap");
    expect(cls).toContain("wrap-anywhere");
    expect(cls).toMatch(/max-h-\d+/);
    expect(cls).toContain("overflow-y-auto");
  });

  it("names what is being asked, not a file write", async () => {
    await mount(cronCard());
    expect(container.textContent).toContain("Zamanlanmış iş kurmak için izin gerekiyor");
    expect(container.textContent).not.toContain("Dosya yazmak");
  });

  it("offers deny and once only", async () => {
    await mount(cronCard());
    expect([...container.querySelectorAll("button")].map((b) => b.textContent).filter((t) => t !== "Ayrıntılar")).toEqual(["Reddet", "Sadece bu seferlik"]);
  });

  it("leaves a one-line summary as it was", async () => {
    await mount({ id: "i2", kind: "approval", approvalId: "ap-2", risk: "exec", summary: "git status" });
    const target = [...container.querySelectorAll("p")].find((el) => el.textContent === "git status");
    expect(target).toBeDefined();
    expect(target!.className).not.toContain("overflow-y-auto");
  });
});
