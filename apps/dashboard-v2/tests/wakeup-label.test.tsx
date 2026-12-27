/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApprovalCard, UserMessage } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

// H7.2c: a turn the gateway opened when a ScheduleWakeup came due is labelled,
// and the tool's card says what it asks for. It is not the limit resume's label.

let root: Root | undefined;
let container: HTMLDivElement;

async function mount(node: React.ReactNode) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(node); });
}

describe("ScheduleWakeup in the desktop app", () => {
  beforeEach(() => { (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true; });
  afterEach(async () => { await act(async () => { root?.unmount(); }); root = undefined; document.body.innerHTML = ""; });

  it("names what its card asks", async () => {
    const item: TranscriptItem = { id: "i1", kind: "approval", approvalId: "ap-1", tool: "ScheduleWakeup", risk: "write", onceOnly: true,
      input: { delay_seconds: 600 }, summary: "Uyandırma: kontrol" };
    await mount(<ApprovalCard item={item} pending={false} decide={vi.fn()} />);
    expect(container.textContent).toContain("Uyandırma kurmak için izin gerekiyor");
    expect(container.textContent).not.toContain("Dosya yazmak");
  });

  it("labels a wakeup turn's opener, and not as a limit resume", async () => {
    const item = { id: "u1", kind: "user", text: "Zamanlanmış uyandırma: kontrol", input: { auto_resume: "wakeup" } } as TranscriptItem;
    await mount(<UserMessage item={item} />);
    expect(container.querySelector("[data-wakeup-user]")?.textContent).toBe("Zamanlanmış uyandırma");
    expect(container.querySelector("[data-auto-resume-user]")).toBeNull();
  });
});
