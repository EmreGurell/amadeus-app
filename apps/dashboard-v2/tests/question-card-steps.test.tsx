/** @vitest-environment jsdom */
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatMessages } from "@/components/app/chat-messages";
import { AssistantTurn } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { forgetQuestions } from "@/lib/question-answer";
import type { TranscriptItem } from "@/lib/transcript";

// A card of several questions shows one question at a time. It used to carry every question in a sliding track inside
// a clipped viewport whose height and offset were measured, with the card fading up from opacity 0 and each question
// fading in: where a measure was stale or the animation timeline stood still, the question shown was clipped away or
// transparent. Now only the current question is drawn, at its own height, with no motion on the way to it. jsdom never
// runs a transition or an animation and never lays anything out, which is the worst case on purpose: the question must
// be there and seen anyway.

const apiJson = vi.hoisted(() => vi.fn());
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

const long = "Bu seçenek mevcut akışı korur ve ek bir yapılandırma gerektirmez. İleride kapsam genişlerse yeniden düşünülür.";
const questions = {
  questions: [
    { question: "Veri katmanı nasıl olsun?", header: "Katman", multiSelect: false,
      options: [{ label: "Mevcut repository", description: long }, { label: "Yeni servis", description: "Ayrı servis; test yüzeyi büyür." }] },
    { question: "Hata kullanıcıya nasıl gösterilsin? Uzun bir soru, satır kaydırsın diye.", header: "Hata", multiSelect: false,
      options: [{ label: "Toast", description: long }, { label: "Satır içi", description: long }, { label: "Sessiz", description: "Yalnız log." }] },
    { question: "Hangi platformlar?", header: "Platform", multiSelect: true,
      options: [{ label: "Masaüstü", description: "Tauri." }, { label: "Mobil", description: long }] },
    { question: "Ne zaman yayınlansın?", header: "Zaman", multiSelect: false,
      options: [{ label: "Bugün", description: long }, { label: "Yarın", description: "Bir gün bekle." }, { label: "Haftaya", description: long }] },
  ],
};

const card = (): TranscriptItem => ({
  id: "a1", kind: "approval", approvalId: "ap-steps", tool: "AskUserQuestion", callId: "toolu_s", input: questions, onceOnly: true,
});

let root: Root | undefined;
let container: HTMLDivElement;

function createContainer() {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
}

async function mount() {
  createContainer();
  await act(async () => {
    root!.render(<AttachmentEnvContext.Provider value="local"><AssistantTurn turn={{ items: [card()] }} assistant={{ label: "" }}
      sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></AttachmentEnvContext.Provider>);
  });
}

const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;

/** The whole transcript, as the chat draws it while the turn runs and its events and polls come in. */
async function renderChat(items: TranscriptItem[], sending: boolean) {
  await act(async () => {
    root!.render(<AttachmentEnvContext.Provider value="local"><ChatMessages items={items} loading={false} sending={sending}
      turnStartedAt={Date.parse("2026-12-05T10:00:00Z")} approvalPending={[]} assistant={{ label: "Bot" }} canRetry
      canEditMessages decideApproval={vi.fn()} onRetry={vi.fn()} onForkEdit={vi.fn()} agents={[]} subagents={noSubagents}
      subagentEvents={[]} deliveryLimitReached={false} deliveryDisabled={false} onDeliverPending={vi.fn()}
      onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} /></AttachmentEnvContext.Provider>);
  });
}

const button = (label: string) => [...container.querySelectorAll("button")].find((node) => node.textContent === label);
const byLabel = (label: string) => container.querySelector<HTMLElement>(`[aria-label="${label}"]`)!;
const counter = () => container.querySelector("[data-approval-counter]")?.textContent;
const drawn = () => [...container.querySelectorAll<HTMLElement>("[data-approval-question]")];
const option = (label: string) => [...(drawn()[0]?.querySelectorAll<HTMLButtonElement>('[role="radio"], [role="checkbox"]') ?? [])]
  .find((node) => node.textContent?.startsWith(label))!;
const send = () => [...container.querySelectorAll("button")].find((node) => node.textContent?.startsWith("Gönder"))!;
const click = async (node: Element) => { await act(async () => { (node as HTMLElement).click(); }); };
const type = async (node: HTMLTextAreaElement, value: string) => {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(node, value);
    node.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

// A duration above zero anywhere in a transition or animation value (jsdom keeps the shorthand as written).
const moving = (value: string) => Boolean(value) && value !== "none" && /(^|[\s,])(?!0m?s)\d*\.?\d+m?s\b/.test(value);

/** Heights that follow the content, so a clipping box with one of them cuts nothing off. */
const HEIGHT_FROM_CONTENT = new Set(["auto", "none", "fit-content", "min-content", "max-content"]);
const HEIGHT_FROM_CONTENT_CLASSES = new Set(["h-auto", "h-fit", "h-min", "h-max", "max-h-none", "max-h-fit", "max-h-max", "max-h-min"]);

/** A utility class without its variant prefixes (`md:`, `hover:`, `[&>div]:`) and its important marker (`!h-10`, `h-10!`). */
function utilityOf(token: string): string {
  return token.replace(/^(?:(?:\[[^\]]*\]|[\w-]+):)+/, "").replace(/^!/, "").replace(/!$/, "");
}

/**
 * Why `node` might not be seen when nothing moves and nothing is measured, or null when nothing on its way up hides it.
 * The walk goes from the node to the document root (body), not just to the question card: the chat row, the turn and
 * the stream wrapper above the card can hide or clip the question as well. Inline styles and the known utility classes
 * are both read, since jsdom loads no stylesheet and a class alone would not show up in the computed style.
 */
function hiddenBy(node: HTMLElement): string | null {
  if (!node.closest("[data-question-card]")) return "outside the question card";
  for (let at: HTMLElement | null = node; at; at = at.parentElement) {
    const style = getComputedStyle(at);
    const classes = typeof at.className === "string" ? at.className : "";
    const tokens = new Set(classes.split(/\s+/).filter(Boolean));
    const has = (pattern: RegExp) => [...tokens].some((token) => pattern.test(token));
    const where = `${at.tagName.toLowerCase()}${at.getAttribute("style") ? `[style="${at.getAttribute("style")}"]` : ""}.${[...tokens].slice(0, 4).join(".")}`;
    if (at.hidden || at.getAttribute("aria-hidden") === "true" || at.hasAttribute("inert")) return `${where} is hidden`;
    if (style.display === "none" || style.visibility === "hidden" || style.opacity === "0") return `${where} is not drawn`;
    if (tokens.has("hidden") || tokens.has("invisible") || tokens.has("collapse") || tokens.has("sr-only")) return `${where} is hidden by a class`;
    if (has(/^opacity-0$/)) return `${where} is transparent by a class`;
    const clipsInline = [at.style.overflow, at.style.overflowY, style.overflow, style.overflowY].some((value) => value === "hidden" || value === "clip");
    const boxedInline = [at.style.height, at.style.maxHeight].some((value) => Boolean(value) && !HEIGHT_FROM_CONTENT.has(value.trim()));
    const clipsByClass = [...tokens].some((token) => /^overflow(-y)?-(hidden|clip)$/.test(utilityOf(token)));
    const boxedByClass = [...tokens].some((token) => {
      const utility = utilityOf(token);
      return /^(max-)?h-.+/.test(utility) && !HEIGHT_FROM_CONTENT_CLASSES.has(utility);
    });
    if ((clipsInline || clipsByClass) && (boxedInline || boxedByClass)) return `${where} clips to a set height`;
    if (at.style.transform && at.style.transform !== "none") return `${where} is moved by ${at.style.transform}`;
    if (has(/^-?translate-/)) return `${where} is moved by a translate class`;
    if (style.animation && style.animation !== "none") return `${where} waits on animation ${style.animation}`;
    if (has(/^animate-/)) return `${where} waits on an animate class`;
    if (moving(style.transition)) return `${where} waits on transition ${style.transition}`;
  }
  return null;
}

/** Only question `index` is in the card; its text and every option are there and nothing hides them. */
function expectShown(index: number) {
  const step = drawn();
  expect(step.map((node) => node.dataset.approvalQuestion)).toEqual([String(index)]);
  const question = questions.questions[index]!;
  for (const other of questions.questions) if (other !== question) expect(container.textContent).not.toContain(other.question);
  expect(counter()).toBe(`Soru ${index + 1} / ${questions.questions.length}`);
  expect(step[0]!.textContent).toContain(question.question);
  expect(step[0]!.getAttribute("style")).toBeNull();
  expect(hiddenBy(step[0]!)).toBeNull();
  for (const entry of question.options) {
    const row = option(entry.label);
    expect(row, entry.label).toBeDefined();
    expect(row.textContent).toContain(entry.description);
    expect(hiddenBy(row)).toBeNull();
  }
}

describe("question card steps draw only the current question, seen without motion or measures", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    apiJson.mockReset();
    apiJson.mockResolvedValue(undefined);
    forgetQuestions();
  });
  afterEach(async () => {
    vi.useRealTimers();
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  describe("the visibility check itself catches what hides a question above the card", () => {
    const wrapped = async (wrapper: (children: ReactNode) => ReactNode) => {
      createContainer();
      await act(async () => {
        root!.render(<AttachmentEnvContext.Provider value="local">{wrapper(<AssistantTurn turn={{ items: [card()] }} assistant={{ label: "" }}
          sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />)}</AttachmentEnvContext.Provider>);
      });
      return drawn()[0]!;
    };

    it("is clean without a wrapper", async () => {
      expect(hiddenBy(await wrapped((children) => <div>{children}</div>))).toBeNull();
    });
    it("reports a card inside an opacity: 0 wrapper", async () => {
      expect(hiddenBy(await wrapped((children) => <div style={{ opacity: 0 }}>{children}</div>))).toMatch(/not drawn/);
    });
    it("reports a card inside an aria-hidden wrapper", async () => {
      expect(hiddenBy(await wrapped((children) => <div aria-hidden="true">{children}</div>))).toMatch(/is hidden/);
    });
    it("reports a card inside a wrapper hidden or clipped by classes", async () => {
      expect(hiddenBy(await wrapped((children) => <div className="opacity-0">{children}</div>))).toMatch(/transparent/);
      await act(async () => { root?.unmount(); });
      document.body.innerHTML = "";
      expect(hiddenBy(await wrapped((children) => <div className="overflow-hidden h-10">{children}</div>))).toMatch(/clips/);
      await act(async () => { root?.unmount(); });
      document.body.innerHTML = "";
      expect(hiddenBy(await wrapped((children) => <div className="animate-in">{children}</div>))).toMatch(/animate/);
    });
    it.each([
      "overflow-hidden h-10",
      "overflow-hidden h-full",
      "overflow-hidden max-h-screen",
      "md:overflow-hidden md:h-10",
      "overflow-y-hidden h-1/2",
      "overflow-clip h-px",
      "overflow-hidden !h-10",
      "overflow-hidden h-dvh",
    ])("reports a wrapper clipping with %s", async (className) => {
      expect(hiddenBy(await wrapped((children) => <div className={className}>{children}</div>))).toMatch(/clips/);
    });
    it.each([
      "overflow-hidden h-auto",
      "overflow-hidden",
      "overflow-hidden max-h-none",
      "overflow-hidden h-fit",
      "h-10",
    ])("does not report a wrapper with %s", async (className) => {
      expect(hiddenBy(await wrapped((children) => <div className={className}>{children}</div>))).toBeNull();
    });
    it("reads inline overflow with a height the same way", async () => {
      expect(hiddenBy(await wrapped((children) => <div style={{ overflow: "clip", maxHeight: "50vh" }}>{children}</div>))).toMatch(/clips/);
      await act(async () => { root?.unmount(); });
      document.body.innerHTML = "";
      expect(hiddenBy(await wrapped((children) => <div style={{ overflow: "hidden", height: "auto" }}>{children}</div>))).toBeNull();
    });
  });

  it("shows each of four questions in turn, 1 → 2 → 3 → 4, and sends every answer under its question", async () => {
    vi.useFakeTimers();
    await mount();
    expectShown(0);
    await click(option("Yeni servis"));
    // A single choice moves on by itself.
    await act(async () => { vi.advanceTimersByTime(500); });
    expectShown(1);
    await click(option("Satır içi"));
    await act(async () => { vi.advanceTimersByTime(500); });
    expectShown(2);
    // A multi-select keeps its picks and free text side by side and waits for Devam.
    await click(option("Masaüstü"));
    await click(option("Mobil"));
    await type(byLabel("Hangi platformlar? için kendi cevabın") as HTMLTextAreaElement, "Web");
    await act(async () => { vi.advanceTimersByTime(1000); });
    expectShown(2);
    await click(button("Devam")!);
    expectShown(3);
    await click(option("Haftaya"));
    await act(async () => { vi.advanceTimersByTime(1000); });
    // The last question never sends by itself.
    expect(apiJson).not.toHaveBeenCalled();
    expectShown(3);
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-steps/answer", {
      answers: {
        "Veri katmanı nasıl olsun?": "Yeni servis",
        "Hata kullanıcıya nasıl gösterilsin? Uzun bir soru, satır kaydırsın diye.": "Satır içi",
        "Hangi platformlar?": ["Masaüstü", "Mobil", "Web"],
        "Ne zaman yayınlansın?": "Haftaya",
      },
    });
  });

  it("a single choice stays on screen, picked, for the auto-advance delay; the next question is there the moment it moves", async () => {
    vi.useFakeTimers();
    await mount();
    await click(option("Mevcut repository"));
    await act(async () => { vi.advanceTimersByTime(479); });
    expectShown(0);
    expect(option("Mevcut repository").getAttribute("aria-checked")).toBe("true");
    // No second wait (a transition end, a frame, a measure) between the step and the new question being shown.
    await act(async () => { vi.advanceTimersByTime(1); });
    expectShown(1);
  });

  it("goes back to an earlier question and forward again, each one visible with its answer kept", async () => {
    await mount();
    await click(option("Mevcut repository"));
    await click(button("Devam")!);
    expectShown(1);
    await click(byLabel("Önceki soru"));
    expectShown(0);
    expect(option("Mevcut repository").getAttribute("aria-checked")).toBe("true");
    await click(byLabel("Sonraki soru"));
    await click(byLabel("Sonraki soru"));
    await click(option("Mobil"));
    await click(byLabel("Sonraki soru"));
    expectShown(3);
    await click(byLabel("Önceki soru"));
    expectShown(2);
    expect(option("Mobil").getAttribute("aria-checked")).toBe("true");
    expect(option("Masaüstü").getAttribute("aria-checked")).toBe("false");
  });

  it("a fast second pick on the same question still lands once on the next question, visible", async () => {
    vi.useFakeTimers();
    await mount();
    await click(option("Mevcut repository"));
    await act(async () => { vi.advanceTimersByTime(200); });
    await click(option("Yeni servis"));
    await act(async () => { vi.advanceTimersByTime(300); });
    // The first pick's timer was replaced: 500 ms after it the card has not moved yet.
    expectShown(0);
    await act(async () => { vi.advanceTimersByTime(200); });
    expectShown(1);
    // And it moved once, not twice.
    await act(async () => { vi.advanceTimersByTime(2000); });
    expectShown(1);
    await click(byLabel("Önceki soru"));
    expect(option("Yeni servis").getAttribute("aria-checked")).toBe("true");
  });

  it("the close confirmation is visible without a fade and sends only the dismissal", async () => {
    await mount();
    await click(byLabel("Soruyu kapat"));
    const confirm = [...container.querySelectorAll<HTMLElement>("span")].find((node) => node.textContent === "Soru yanıtlanmadan kapatılsın mı?")!;
    expect(hiddenBy(confirm)).toBeNull();
    // The question stays drawn above it (the footer with the counter is what the confirmation replaces).
    expect(drawn().map((node) => node.dataset.approvalQuestion)).toEqual(["0"]);
    expect(hiddenBy(drawn()[0]!)).toBeNull();
    expect(counter()).toBeUndefined();
    await click(button("Vazgeç")!);
    expect(apiJson).not.toHaveBeenCalled();
    await click(byLabel("Soruyu kapat"));
    await click(button("Yanıtlamadan kapat")!);
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-steps/answer", { dismissed: true });
  });

  it("keeps its step and picks while the chat redraws it with new events, the turn ending and a fresh items array", async () => {
    createContainer();
    const user: TranscriptItem = { id: "u1", kind: "user", text: "Planı sor" };
    const thinking: TranscriptItem = { id: "th1", kind: "thinking", text: "Soruyu hazırlıyorum" };
    await renderChat([user, thinking, card()], true);
    expectShown(0);
    const cardNode = container.querySelector("[data-question-card]");
    await click(option("Mevcut repository"));
    await click(button("Devam")!);
    await click(button("Geç")!);
    expectShown(2);
    await click(option("Masaüstü"));
    await type(byLabel("Hangi platformlar? için kendi cevabın") as HTMLTextAreaElement, "Web");

    // Each update rebuilds the items array and the question item (same id), as a reducer, a reset or a poll does.
    const tool: TranscriptItem = { id: "tl1", kind: "tool", tool: "Bash", callId: "c1", input: { command: "ls" } };
    const updates: Array<[TranscriptItem[], boolean]> = [
      [[{ ...user }, { ...thinking, text: "Soruyu hazırlıyorum, bitti" }, { ...card() }], true],
      [[{ ...user }, { ...thinking }, { ...tool }, { ...card() }], true],
      [[{ ...user }, { ...thinking }, { ...tool, output: "a.txt", completed: true }, { ...card() },
        { id: "tx1", kind: "text", text: "Yanıtını bekliyorum." }], true],
      [[{ ...user }, { ...thinking }, { ...tool, output: "a.txt", completed: true }, { ...card() },
        { id: "tx1", kind: "text", text: "Yanıtını bekliyorum." }, { id: "d1", kind: "done" }], false],
    ];
    for (const [items, sending] of updates) {
      await renderChat(items, sending);
      // The same card element: it was not mounted again, so nothing was reset and nothing replays.
      expect(container.querySelector("[data-question-card]")).toBe(cardNode);
      expectShown(2);
      expect(option("Masaüstü").getAttribute("aria-checked")).toBe("true");
      expect((byLabel("Hangi platformlar? için kendi cevabın") as HTMLTextAreaElement).value).toBe("Web");
    }
    await click(byLabel("Önceki soru"));
    await click(byLabel("Önceki soru"));
    expect(option("Mevcut repository").getAttribute("aria-checked")).toBe("true");
  });
});
