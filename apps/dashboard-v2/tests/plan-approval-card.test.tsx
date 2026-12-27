/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import { ChatPlanModeScopeProvider, closeActivePlanMode, readPlanMode, resetPlanModeMemory, useChatPlanMode, writePlanMode } from "@/hooks/use-chat-plan-mode";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { forgetPlanOutcomes, planAnswerBody, planApprovalOf } from "@/lib/plan-approval";
import { emptyTranscript, transcriptReducer } from "@/lib/transcript";
import type { TranscriptItem } from "@/lib/transcript";

const apiJson = vi.hoisted(() => vi.fn());
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson }));

import { ApiError } from "@/lib/api";

let root: Root | undefined;
let container: HTMLDivElement;

const approval = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "a1", kind: "approval", approvalId: "ap-1", tool: "mcp__amadeus__ExitPlanMode",
  input: { plan: "## Adımlar\n\n1. Testi yaz\n2. Kartı ekle" }, ...extra,
});

async function mount(items: TranscriptItem[], decideApproval = vi.fn(), env = "local") {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<AttachmentEnvContext.Provider value={env}><AssistantTurn turn={{ items }} assistant={{ label: "" }}
      sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={decideApproval} /></AttachmentEnvContext.Provider>);
  });
  return decideApproval;
}

const button = (label: string) => [...container.querySelectorAll("button")].find((node) => node.textContent === label)!;
const click = async (node: Element) => { await act(async () => { node.dispatchEvent(new MouseEvent("click", { bubbles: true })); }); };

describe("plan approval card", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    apiJson.mockReset();
    apiJson.mockResolvedValue(undefined);
    forgetPlanOutcomes();
  });
  afterEach(async () => {
    resetPlanModeMemory();
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("recognises only an ExitPlanMode approval that carries a plan", () => {
    expect(planApprovalOf(approval())).toEqual({ approvalId: "ap-1", plan: "## Adımlar\n\n1. Testi yaz\n2. Kartı ekle" });
    expect(planApprovalOf(approval({ tool: "Bash" }))).toBeNull();
    // No usable plan text still makes a plan approval, just without a body.
    expect(planApprovalOf(approval({ input: { plan: "  " } }))).toEqual({ approvalId: "ap-1", plan: null });
    expect(planApprovalOf(approval({ input: undefined }))).toEqual({ approvalId: "ap-1", plan: null });
    expect(planApprovalOf(approval({ input: { plan: 5 } }))?.plan).toBeNull();
    expect(planApprovalOf(approval({ approvalId: undefined }))).toBeNull();
    expect(planApprovalOf({ ...approval(), kind: "tool" })).toBeNull();
  });

  it("builds the decision bodies", () => {
    expect(planAnswerBody({ decision: "once", mode: "acceptEdits" })).toEqual({ decision: "once", mode: "acceptEdits" });
    expect(planAnswerBody({ decision: "deny", message: "  Testi önce yaz  " })).toEqual({ decision: "deny", message: "Testi önce yaz" });
    expect(planAnswerBody({ decision: "deny", message: "   " })).toEqual({ decision: "deny" });
  });

  it("shows the plan with approve and reject instead of the generic approval card", async () => {
    await mount([approval()]);
    const card = container.querySelector("[data-plan-approval-card]");
    expect(card).not.toBeNull();
    expect(card!.textContent).toContain("Kartı ekle");
    expect(button("Onayla")).toBeDefined();
    expect(button("Reddet")).toBeDefined();
    expect(container.textContent).not.toContain("Sadece bu seferlik");
  });

  it("answers a plan of a server chat on that server's gateway", async () => {
    await mount([approval()], vi.fn(), "srv-1");
    await click(button("Onayla"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-1",
      { decision: "once", mode: "default" }, undefined, undefined, "srv-1");
  });

  it("approves with the normal mode by default", async () => {
    await mount([approval()]);
    await click(button("Onayla"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-1", { decision: "once", mode: "default" });
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Onaylandı");
    expect(container.textContent).not.toContain("Reddet");
  });

  it("approves with accept-edits when chosen from the mode menu", async () => {
    await mount([approval()]);
    expect(container.textContent).toContain("Onaydan sonra: Normal");
    await act(async () => {
      container.querySelector('[aria-label="Onaydan sonra nasıl devam etsin"]')!.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    const item = [...document.querySelectorAll('[role="menuitemradio"]')].find((node) => node.textContent === "Düzenlemeleri kabul et")!;
    await click(item);
    expect(container.textContent).toContain("Onaydan sonra: Düzenlemeleri kabul et");
    await click(button("Onayla"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-1", { decision: "once", mode: "acceptEdits" });
  });

  it("rejects with the typed note", async () => {
    await mount([approval()]);
    expect(container.querySelector("textarea")).toBeNull();
    await click(button("Reddet"));
    const note = container.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(note, "Önce testi yaz");
      note.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(apiJson).not.toHaveBeenCalled();
    await click(button("Reddet"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-1", { decision: "deny", message: "Önce testi yaz" });
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Reddedildi");
  });

  it("lets the reader back out of a rejection without sending anything", async () => {
    await mount([approval()]);
    await click(button("Reddet"));
    await click(button("Vazgeç"));
    expect(container.querySelector("textarea")).toBeNull();
    expect(button("Onayla")).toBeDefined();
    expect(apiJson).not.toHaveBeenCalled();
  });

  it("still shows the plan card when the plan text is missing, without allowing approval", async () => {
    await mount([approval({ input: { plan: "" } })]);
    expect(container.querySelector("[data-plan-approval-card]")!.textContent).toContain("Plan metni alınamadı");
    expect(container.textContent).not.toContain("Sadece bu seferlik");
    expect((button("Onayla") as HTMLButtonElement).disabled).toBe(true);
    expect((container.querySelector('[aria-label="Onaydan sonra nasıl devam etsin"]') as HTMLButtonElement).disabled).toBe(true);
    await click(button("Reddet"));
    await click(button("Reddet"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-1", { decision: "deny" });
  });

  it("keeps the card open with the error when sending fails, and allows another try", async () => {
    apiJson.mockRejectedValueOnce(new Error("Bağlantı koptu"));
    await mount([approval()]);
    await click(button("Onayla"));
    expect(container.querySelector('[role="alert"]')!.textContent).toBe("Bağlantı koptu");
    expect(button("Onayla")).toBeDefined();
    await click(button("Onayla"));
    expect(apiJson).toHaveBeenCalledTimes(2);
    expect(container.querySelector('[role="alert"]')).toBeNull();
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Onaylandı");
  });

  it("stops asking when the gateway no longer has the call", async () => {
    apiJson.mockRejectedValueOnce(new ApiError(404, "yok"));
    await mount([approval()]);
    await click(button("Onayla"));
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Plan artık beklemiyor");
    expect(container.querySelector('[role="alert"]')).toBeNull();
  });

  it("remembers the answer when the card remounts before the stream confirms it", async () => {
    apiJson.mockRejectedValueOnce(new ApiError(404, "yok"));
    await mount([approval()]);
    await click(button("Onayla"));
    await act(async () => { root!.unmount(); });
    container.remove();
    await mount([approval()]);
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Plan artık beklemiyor");
    expect(container.querySelectorAll("button").length).toBe(0);
    expect(apiJson).toHaveBeenCalledTimes(1);
  });

  it("shows a decision recorded in the stream without buttons", async () => {
    await mount([approval({ decision: "deny" })]);
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Reddedildi");
    expect(container.querySelectorAll("button").length).toBe(0);
  });

  it("does not answer twice on a double click", async () => {
    let release: () => void = () => {};
    apiJson.mockImplementationOnce(() => new Promise<void>((resolve) => { release = resolve; }));
    await mount([approval()]);
    const approve = button("Onayla");
    await click(approve);
    await click(approve);
    expect(apiJson).toHaveBeenCalledTimes(1);
    await act(async () => { release(); });
  });

  it("leaves ordinary approvals to the generic card", async () => {
    const decide = await mount([approval({ tool: "Bash", input: { command: "ls" } })]);
    expect(container.querySelector("[data-plan-approval-card]")).toBeNull();
    await click(button("Sadece bu seferlik"));
    expect(decide).toHaveBeenCalledWith("ap-1", "once");
  });

  it("hides the stream's own ExitPlanMode panel when the approval card shows the same call", async () => {
    const tool: TranscriptItem = { id: "t1", kind: "tool", tool: "ExitPlanMode", callId: "c1", input: { plan: "## Adımlar" } };
    await mount([tool, approval({ callId: "c1" })]);
    expect(container.querySelector("[data-plan-card]")).toBeNull();
    expect(container.querySelectorAll("[data-plan-approval-card]").length).toBe(1);
  });

  it("keeps the read-only panel for a plan call without an approval", async () => {
    const tool: TranscriptItem = { id: "t1", kind: "tool", tool: "ExitPlanMode", callId: "c1", input: { plan: "## Adımlar" }, completed: true };
    await mount([tool, approval({ callId: "c2" })]);
    expect(container.querySelector("[data-plan-card]")).not.toBeNull();
  });

  it("carries the call id and the decided mode through the transcript", () => {
    let state = transcriptReducer(emptyTranscript, { type: "event", id: "e1", event: {
      type: "approval_request", approval_id: "ap-1", tool: "ExitPlanMode", call_id: "c1", input: { plan: "x" }, once_only: true } });
    expect(state.items[0]).toMatchObject({ approvalId: "ap-1", callId: "c1" });
    state = transcriptReducer(state, { type: "event", id: "e2", event: { type: "approval.decided", approval_id: "ap-1", decision: "once", mode: "acceptEdits" } });
    expect(state.items[0]).toMatchObject({ decision: "once", mode: "acceptEdits" });
  });
});

function PlanSwitch({ scope }: { scope: string }) {
  const plan = useChatPlanMode(scope);
  return <span data-plan-on={String(plan.on)} />;
}

describe("plan approval closes Plan mode", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    forgetPlanOutcomes();
    apiJson.mockReset();
    apiJson.mockResolvedValue(undefined);
  });
  afterEach(async () => {
    resetPlanModeMemory();
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  async function mountWithSwitch(items: TranscriptItem[]) {
    writePlanMode("draft:1", true);
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    await act(async () => {
      root!.render(<ChatPlanModeScopeProvider scope="draft:1"><PlanSwitch scope="draft:1" /><AssistantTurn turn={{ items }} assistant={{ label: "" }} sending={false} latest={false}
        canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></ChatPlanModeScopeProvider>);
    });
  }
  const planOn = () => container.querySelector("[data-plan-on]")!.getAttribute("data-plan-on");

  it("switches the composer's Plan off after an approval", async () => {
    await mountWithSwitch([approval()]);
    expect(planOn()).toBe("true");
    await click(button("Onayla"));
    expect(planOn()).toBe("false");
    expect(readPlanMode("draft:1")).toBe(false);
  });

  it("leaves Plan on after a rejection", async () => {
    await mountWithSwitch([approval()]);
    await click(button("Reddet"));
    await click(button("Reddet"));
    expect(planOn()).toBe("true");
  });

  it("switches Plan off when the approval was answered elsewhere and the decided event carries a mode", async () => {
    await mountWithSwitch([approval()]);
    await act(async () => {
      root!.render(<ChatPlanModeScopeProvider scope="draft:1"><PlanSwitch scope="draft:1" /><AssistantTurn turn={{ items: [approval({ decision: "once", mode: "default" })] }} assistant={{ label: "" }}
        sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></ChatPlanModeScopeProvider>);
    });
    expect(planOn()).toBe("false");
  });

  it("does not switch Plan off for a plan that was already decided when the chat opened", async () => {
    await mountWithSwitch([approval({ decision: "once", mode: "default" })]);
    expect(planOn()).toBe("true");
  });

  it("closes Plan mode in the chat the answer was given in, even if another chat is shown by then", async () => {
    let release: () => void = () => {};
    apiJson.mockImplementationOnce(() => new Promise<void>((resolve) => { release = resolve; }));
    writePlanMode("draft:2", true);
    await mountWithSwitch([approval()]);
    await click(button("Onayla"));
    await act(async () => {
      root!.render(<ChatPlanModeScopeProvider scope="draft:2"><PlanSwitch scope="draft:2" /><AssistantTurn turn={{ items: [approval()] }} assistant={{ label: "" }}
        sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></ChatPlanModeScopeProvider>);
    });
    await act(async () => { release(); });
    expect(readPlanMode("draft:1")).toBe(false);
    expect(readPlanMode("draft:2")).toBe(true);
  });

  it("isolates two visible panes when either card is answered", async () => {
    writePlanMode("draft:1", true); writePlanMode("draft:2", true);
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
    await act(async () => root!.render(<>
      <ChatPlanModeScopeProvider scope="draft:1"><div data-pane="left"><PlanSwitch scope="draft:1" />
        <AssistantTurn turn={{ items: [approval()] }} assistant={{ label: "" }} sending={false} latest={false}
          canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></div></ChatPlanModeScopeProvider>
      <ChatPlanModeScopeProvider scope="draft:2"><div data-pane="right"><PlanSwitch scope="draft:2" />
        <AssistantTurn turn={{ items: [approval({ id: "a2", approvalId: "ap-2" })] }} assistant={{ label: "" }} sending={false} latest={false}
          canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></div></ChatPlanModeScopeProvider>
    </>));
    const approveIn = (pane: string) => [...container.querySelectorAll(`[data-pane="${pane}"] button`)].find((node) => node.textContent === "Onayla")!;
    await click(approveIn("left"));
    expect(readPlanMode("draft:1")).toBe(false); expect(readPlanMode("draft:2")).toBe(true);
    await act(async () => writePlanMode("draft:1", true));
    await click(approveIn("right"));
    expect(readPlanMode("draft:1")).toBe(true); expect(readPlanMode("draft:2")).toBe(false);
  });

  it("a live decision in a background pane only closes that pane's Plan mode", async () => {
    writePlanMode("draft:1", true); writePlanMode("draft:2", true);
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
    const renderPanes = (decided: boolean) => <>
      <ChatPlanModeScopeProvider scope="draft:1"><AssistantTurn turn={{ items: [approval(decided ? { decision: "once", mode: "default" } : {})] }} assistant={{ label: "" }}
        sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></ChatPlanModeScopeProvider>
      <ChatPlanModeScopeProvider scope="draft:2"><PlanSwitch scope="draft:2" /></ChatPlanModeScopeProvider>
    </>;
    await act(async () => root!.render(renderPanes(false)));
    await act(async () => root!.render(renderPanes(true)));
    expect(readPlanMode("draft:1")).toBe(false); expect(readPlanMode("draft:2")).toBe(true);
  });

  it("does nothing when no chat is showing", () => {
    expect(() => closeActivePlanMode()).not.toThrow();
  });
});
