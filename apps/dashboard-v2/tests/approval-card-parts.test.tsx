/** @vitest-environment jsdom */
// The part list of a chained command's approval card (K2).
import { act, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { approvalPartFields } from "@amadeus/chat-core/approval-parts";
import { ApprovalCard } from "@/components/app/message-parts";
import { SubagentApprovals } from "@/components/app/subagent-approvals";
import { harnessEventsToItems, type HarnessEvent } from "@/hooks/use-subagent-events";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import type { TranscriptItem } from "@/lib/transcript";

const api = vi.hoisted(() => ({ events: [] as unknown[] }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({
  ...await original<typeof import("@/lib/api")>(),
  apiJsonWithTimeout: vi.fn(async () => ({ events: api.events })),
}));

const COMMAND = "ls && rm -rf x";
const SUMMARY = `${COMMAND} — ls: izinli · rm -rf x: onay gerekiyor`;
const SCOPE = "Her zaman izin ver yalnız onay bekleyen parçaları kaydeder.";
const WIRE = {
  parts: [
    { command: "ls", status: "allowed" },
    { command: "rm -rf x", status: "needs_approval" },
  ],
};

const approval = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "i1", kind: "approval", approvalId: "ap-1", tool: "Bash", risk: "exec", input: { command: COMMAND },
  summary: SUMMARY, signatures: ["bash:ls", "bash:rm -rf"], onceOnly: false, ...extra,
});

let root: Root | undefined;
let container: HTMLDivElement;

async function render(node: ReactElement) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(node); });
}
const mount = (item: TranscriptItem) => render(<ApprovalCard item={item} pending={false} decide={vi.fn()} />);
async function unmount() {
  await act(async () => { root?.unmount(); });
  root = undefined;
  document.body.innerHTML = "";
}

const rows = () => [...container.querySelectorAll("[data-approval-parts] > li")];
const spoken = () => rows().map((row) => row.querySelector(".sr-only")?.textContent);
const labels = () => [...container.querySelectorAll("button")].map((button) => button.textContent);
const paragraphs = () => [...container.querySelectorAll("p")].map((paragraph) => paragraph.textContent);

beforeEach(() => { (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true; });
afterEach(async () => { await unmount(); api.events = []; });

describe("ApprovalCard command parts", () => {
  it("lists each part with its status and reason under the target", async () => {
    await mount(approval(approvalPartFields({
      parts: [...WIRE.parts, { command: "curl example.test", status: "once_only", reason: "ağ erişimi" }],
    })));

    expect(rows()).toHaveLength(3);
    const visible = rows().map((row) => [...row.querySelectorAll("[aria-hidden=true] span, [aria-hidden=true] p")]
      .map((element) => element.textContent));
    expect(visible).toEqual([
      ["ls", "İzinli"], ["rm -rf x", "Onay bekliyor"], ["curl example.test", "Yalnız bu sefer", "ağ erişimi"],
    ]);
    const command = rows()[0]!.querySelector("[aria-hidden=true] span")!;
    expect(command.className).toContain("font-mono");
    expect(command.className).toContain("truncate");
    const target = [...container.querySelectorAll("p")].find((paragraph) => paragraph.textContent === COMMAND)!;
    expect(target.nextElementSibling?.hasAttribute("data-approval-parts")).toBe(true);
  });

  it("reads each row to a screen reader as one item", async () => {
    await mount(approval(approvalPartFields({
      parts: [{ command: "ls", status: "allowed" }, { command: "rm -rf x", status: "once_only", reason: "silme" }],
    })));

    expect(spoken()).toEqual(["ls, İzinli", "rm -rf x, Yalnız bu sefer, silme"]);
    for (const row of rows()) {
      expect([...row.children].filter((child) => child.getAttribute("aria-hidden") !== "true")).toHaveLength(1);
    }
  });

  it("does not say the same thing a second time in the description", async () => {
    await mount(approval({ summary: `[korumalı yol] ${SUMMARY}`, ...approvalPartFields(WIRE) }));

    expect(paragraphs()).toContain(`[korumalı yol] ${COMMAND}`);
    expect(container.textContent).not.toContain("onay gerekiyor");
  });

  it("does not repeat the parts when the summary is also the target", async () => {
    await mount(approval({ input: undefined, ...approvalPartFields(WIRE) }));

    expect(container.textContent).not.toContain("onay gerekiyor");
  });

  it("says that always keeps only the parts waiting for approval", async () => {
    await mount(approval(approvalPartFields(WIRE)));

    expect(paragraphs()).toContain(SCOPE);
    expect(container.textContent).not.toContain("şunu kapsar");
    expect(labels()).toContain("Her zaman izin ver");
  });

  it("hides always for a once-only chain and gives the reason with hidden characters shown", async () => {
    await mount(approval({
      onceOnly: true, ...approvalPartFields({ ...WIRE, always_unavailable_reason: "yönlendirme‮ var" }),
    }));

    expect(labels()).not.toContain("Her zaman izin ver");
    expect(container.textContent).not.toContain(SCOPE);
    expect(paragraphs()).toContain("Bu komut yalnız tek seferlik onaylanabilir. Neden: yönlendirme⟨U+202E⟩ var");
  });

  it.each([
    ["no parts", {}],
    ["only damaged parts", { parts: [null, { command: "" }, "ls"], always_unavailable_reason: "x" }],
  ])("draws the card as before with %s", async (_name, wire) => {
    await mount(approval({ onceOnly: true, ...approvalPartFields(wire) }));

    expect(container.querySelector("[data-approval-parts]")).toBeNull();
    expect(paragraphs()).toEqual([COMMAND, SUMMARY, "Bu komut yalnız tek seferlik onaylanabilir."]);
    await unmount();

    await mount(approval(approvalPartFields(wire)));
    expect(paragraphs()).toEqual([COMMAND, SUMMARY, "Her zaman izin ver şunu kapsar: bash:ls, bash:rm -rf"]);
  });
});

describe("sub-agent approval parts", () => {
  const asked = (extra: Record<string, unknown>): HarnessEvent => ({
    event_id: "e1", session_id: "s1", seq: 1, type: "approval.asked", item_id: "ap-1",
    created_at: "2026-01-01T00:00:00Z",
    payload: { approval_id: "ap-1", tool: "Bash", risk: "exec", input: { command: COMMAND }, summary: SUMMARY, once_only: false, ...extra },
  });

  it("keeps the parts of an asked approval, and adds no field when there are none", () => {
    expect(harnessEventsToItems([asked({ ...WIRE, always_unavailable_reason: " neden " })])[0])
      .toMatchObject({ parts: WIRE.parts, alwaysUnavailableReason: "neden" });
    const [plain] = harnessEventsToItems([asked({ parts: [{}] })]);
    expect(plain).not.toHaveProperty("parts");
    expect(plain).not.toHaveProperty("alwaysUnavailableReason");
  });

  it("shows the list on the card in the main chat", async () => {
    api.events = [asked(WIRE)];
    await render(<SubagentApprovals
      subagents={[{ session_id: "s1", agent_id: "a1", awaiting_approval: true } as ChatSubagent]}
      agents={[{ id: "a1", name: "Kod botu" } as Agent]} />);

    expect(spoken()).toEqual(["ls, İzinli", "rm -rf x, Onay bekliyor"]);
  });
});
