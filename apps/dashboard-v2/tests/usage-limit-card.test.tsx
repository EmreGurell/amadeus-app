/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import { UsageLimitCard } from "@/components/app/usage-limit-card";
import type { TranscriptItem } from "@/lib/transcript";
import { resetAccountLabelsForTests } from "@/hooks/use-account-labels";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

async function render(node: React.ReactNode) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(node); });
}

const error = (text: string, id = "e1"): TranscriptItem => ({ id, kind: "error", text });
const user: TranscriptItem = { id: "u1", kind: "user", text: "merhaba" };
// Account ids shaped like email addresses: never drawn, only their display labels ("Claude hesabı N").
const ID = "limit.person@example.com";
const LABELS = [
  { id: "first.person@example.com", brand: "claude", active: true, provider_quota_known: false },
  { id: ID, brand: "claude", active: true, provider_quota_known: false },
];

function turn(items: TranscriptItem[], props: Partial<Parameters<typeof AssistantTurn>[0]> = {}) {
  return <AssistantTurn turn={{ user, items }} assistant={{ label: "", brand: "claude" }} sending={false} latest
    canRetry approvalPending={[]} decideApproval={vi.fn()} {...props} />;
}

describe("usage limit card", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    resetAccountLabelsForTests(LABELS);
  });
  afterEach(async () => { await act(async () => { root?.unmount(); }); root = undefined; document.body.innerHTML = ""; });

  it("shows brand title and reset time when known, as a polite status", async () => {
    await render(<UsageLimitCard brand="claude" resetsAt={new Date(2026, 9, 27, 15, 0)} now={new Date(2026, 9, 27, 12, 0)} />);
    const card = container.querySelector("[data-usage-limit]")!;
    expect(card.getAttribute("role")).toBe("status");
    expect(card.getAttribute("aria-live")).toBe("polite");
    expect(card.textContent).toContain("Claude kullanım limiti doldu");
    expect(card.textContent).toContain("Yenilenme: yaklaşık 3 saat sonra · 15:00");
    expect(card.querySelector("button")).toBeNull();
  });

  it("omits the reset line and brand when unknown", async () => {
    await render(<UsageLimitCard />);
    expect(container.textContent).toContain("Kullanım limiti doldu");
    expect(container.textContent).not.toContain("Sıfırlanma");
  });

  it("wires the retry and model buttons", async () => {
    const onRetry = vi.fn(); const onChangeModel = vi.fn();
    await render(<UsageLimitCard brand="codex" onRetry={onRetry} onChangeModel={onChangeModel} />);
    const buttons = [...container.querySelectorAll("button")];
    expect(buttons.map((b) => b.textContent)).toEqual(["Yeniden dene", "Modeli değiştir"]);
    await act(async () => { buttons[0]!.click(); buttons[1]!.click(); });
    expect(onRetry).toHaveBeenCalledTimes(1);
    expect(onChangeModel).toHaveBeenCalledTimes(1);
  });

  it("uses no warning colours", async () => {
    await render(<UsageLimitCard brand="claude" resetsAt={new Date(2026, 9, 27, 15, 0)} onRetry={vi.fn()}
      auto={{ enabled: true, onToggle: vi.fn() }} note="15:00'de otomatik devam edecek" warning="onaysız mod" />);
    expect(container.innerHTML).not.toMatch(/warning|amber|yellow|orange/);
  });

  it("shows the auto-resume switch and its note, and says so when the time is unknown", async () => {
    const onToggle = vi.fn();
    await render(<UsageLimitCard brand="claude" resetsAt={new Date(2026, 9, 27, 15, 0)}
      auto={{ enabled: true, onToggle }} note="15:00'de otomatik devam edecek · 2 dk 05 sn kaldı" />);
    expect(container.querySelector("[data-auto-resume-note]")?.textContent).toContain("2 dk 05 sn");
    await act(async () => { container.querySelector<HTMLButtonElement>("button[role=switch]")!.click(); });
    expect(onToggle).toHaveBeenCalledWith(false);
    await act(async () => { root!.unmount(); });
    await render(<UsageLimitCard note="Sıfırlanma saati bilinmiyor, elle yeniden dene" />);
    expect(container.textContent).toContain("Yenilenme zamanı bilinmiyor");
    expect(container.textContent).toContain("elle yeniden dene");
    expect(container.querySelector("button[role=switch]")).toBeNull();
  });

  it("names the account, the kind of limit and an estimated time as such", async () => {
    await render(<UsageLimitCard brand="claude" account="Claude hesabı 2" kindLabel="haftalık limit" resetEstimated
      resetsAt={new Date(2026, 9, 27, 15, 0)} now={new Date(2026, 9, 27, 12, 0)} hasFallback={false} />);
    expect(container.querySelector("[data-usage-limit-meta]")?.textContent).toBe("Haftalık limit · Hesap: Claude hesabı 2");
    expect(container.textContent).toContain("Tahmini yenilenme");
    expect(container.textContent).toContain("Bütün uygun hesaplar limitte.");
  });

  it("keeps a structured limit error as the same calm line, with its kind and the account's label", async () => {
    await render(turn([{ id: "e1", kind: "error", text: "boom", code: "usage_limit", limitWindow: "weekly", account: ID }]));
    expect(container.querySelector("[role=alert]")).toBeNull();
    expect(container.querySelector("[data-usage-limit-line]")?.textContent).toBe("Kullanım limiti doldu · haftalık limit · Claude hesabı 2");
    expect(container.textContent).not.toContain(ID);
  });

  it("names no account on the limit line for an id the account list does not hold", async () => {
    await render(turn([{ id: "e1", kind: "error", text: "boom", code: "usage_limit", limitWindow: "weekly", account: "gone@example.com" }]));
    expect(container.querySelector("[data-usage-limit-line]")?.textContent).toBe("Kullanım limiti doldu · haftalık limit");
    expect(container.textContent).not.toContain("gone@example.com");
  });

  it("names the waiting account by its label, the brand only when it is unknown, all accounts when none is named", async () => {
    const waiting = (account?: string): TranscriptItem => ({ id: "w1", kind: "waiting_account", brand: "claude",
      ...(account ? { account } : {}) });
    await render(turn([waiting(ID)]));
    expect(container.querySelector("[data-waiting-account]")?.textContent).toBe("Claude hesabı 2 limitte");
    expect(container.textContent).not.toContain(ID);
    await act(async () => { root!.render(turn([waiting("gone@example.com")])); });
    expect(container.querySelector("[data-waiting-account]")?.textContent).toBe("Claude hesabı limitte");
    expect(container.textContent).not.toContain("gone@example.com");
    await act(async () => { root!.render(turn([waiting()])); });
    expect(container.querySelector("[data-waiting-account]")?.textContent).toBe("Tüm Claude hesapları limitte");
  });

  it("marks a message the app sent on its own", async () => {
    const { UserMessage } = await import("@/components/app/message-parts");
    await render(<UserMessage item={{ id: "u2", kind: "user", text: "devam", input: { auto_resume: "continue" } }} />);
    expect(container.querySelector("[data-auto-resume-user]")?.textContent).toContain("Otomatik devam");
  });

  it("keeps the limit error in the transcript as a calm line, not a red alert or a card", async () => {
    await render(turn([error("You've hit your session limit · resets 1am (Europe/Istanbul)")]));
    expect(container.querySelector("[role=alert]")).toBeNull();
    expect(container.querySelector(".text-error")).toBeNull();
    expect(container.querySelector("[data-usage-limit]")).toBeNull();
    expect(container.querySelector("[data-usage-limit-line]")?.textContent).toBe("Kullanım limiti doldu");
  });

  it("keeps generic errors red", async () => {
    await render(turn([error("Yanıt tamamlanmadan akış kapandı.")]));
    expect(container.querySelector("[role=alert]")?.className).toContain("text-error");
  });
});
