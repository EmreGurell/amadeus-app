/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { checkpointTurn } from "@/lib/chat-turn-checkpoint";
import { forgetQuestions } from "@/lib/question-answer";
import { emptyTranscript, type TranscriptItem } from "@/lib/transcript";

const apiJson = vi.hoisted(() => vi.fn());
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson }));

import { ApiError } from "@/lib/api";

let root: Root | undefined;
let container: HTMLDivElement;

const questions = {
  questions: [
    { question: "Hangi veritabanı?", header: "Veritabanı", multiSelect: false,
      options: [{ label: "SQLite (Önerilen)", description: "Tek dosya" }, { label: "Postgres", description: "Sunucu" }] },
    { question: "Hangi testler?", header: "Testler", multiSelect: true,
      options: [{ label: "Birim", description: "" }, { label: "Uçtan uca", description: "Yavaş" }] },
  ],
};

const call = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "t1", kind: "tool", tool: "mcp__amadeus__AskUserQuestion", callId: "toolu_q", input: questions, ...extra,
});
const card = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "a1", kind: "approval", approvalId: "ap-q", tool: "AskUserQuestion", callId: "toolu_q", input: questions, onceOnly: true, ...extra,
});

async function mount(items: TranscriptItem[], env = "local") {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<AttachmentEnvContext.Provider value={env}><AssistantTurn turn={{ items }} assistant={{ label: "" }}
      sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></AttachmentEnvContext.Provider>);
  });
}

const button = (label: string) => [...container.querySelectorAll("button")].find((node) => node.textContent === label)!;
const byLabel = (label: string) => container.querySelector<HTMLElement>(`[aria-label="${label}"]`)!;
const option = (label: string) => [...container.querySelectorAll<HTMLButtonElement>('[role="radio"], [role="checkbox"]')]
  .find((node) => node.textContent?.startsWith(label))!;
const custom = (question: string) => byLabel(`${question} için kendi cevabın`) as HTMLTextAreaElement;
const send = () => [...container.querySelectorAll("button")].find((node) => node.textContent?.startsWith("Gönder"))!;
const counter = () => container.querySelector("[data-approval-counter]")?.textContent;
const click = async (node: Element) => { await act(async () => { (node as HTMLElement).click(); }); };
const type = async (node: HTMLTextAreaElement, value: string) => {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(node, value);
    node.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const key = async (node: Element, value: string, init: KeyboardEventInit = {}) => {
  let event!: KeyboardEvent;
  await act(async () => {
    event = new KeyboardEvent("keydown", { key: value, bubbles: true, cancelable: true, ...init });
    node.dispatchEvent(event);
  });
  return event;
};

describe("question card", () => {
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

  it("asks one question at a time, with its chip, descriptions and Diğer, instead of the tool row and the approval card", async () => {
    await mount([call(), card()]);
    expect(container.querySelectorAll("[data-question-card]")).toHaveLength(1);
    expect(container.querySelector("[data-question-card]")!.classList.contains("bui")).toBe(true);
    expect(container.textContent).toContain("Veritabanı");
    expect(container.textContent).toContain("Tek dosya");
    expect(counter()).toBe("Soru 1 / 2");
    expect(container.querySelectorAll('[role="radio"]')).toHaveLength(2);
    expect(custom("Hangi veritabanı?").placeholder).toBe("Diğer…");
    expect(container.textContent).not.toContain("Sadece bu seferlik");
    // Only the shown question is drawn; the next one is not in the card until its step.
    expect(container.querySelector('[data-approval-question="1"]')).toBeNull();
    expect(container.querySelectorAll('[role="checkbox"]')).toHaveLength(0);
    expect(button("Devam").disabled).toBe(true);
    expect(send()).toBeUndefined();
  });

  it("sends single, multi and free-text answers to the answer endpoint of the chat's gateway", async () => {
    await mount([call(), card()], "srv-1");
    await click(option("Postgres"));
    expect(option("Postgres").getAttribute("aria-checked")).toBe("true");
    await click(button("Devam"));
    expect(counter()).toBe("Soru 2 / 2");
    await click(option("Birim"));
    await click(option("Uçtan uca"));
    await type(custom("Hangi testler?"), "Yük testi");
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "Postgres", "Hangi testler?": ["Birim", "Uçtan uca", "Yük testi"] } }, undefined, undefined, "srv-1");
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Yanıtlandı");
    expect(container.textContent).toContain("Birim, Uçtan uca, Yük testi");
    expect(container.querySelector("button")).toBeNull();
  });

  it("a single choice moves on by itself, but the last question waits for Gönder", async () => {
    vi.useFakeTimers();
    const reversed = { questions: [...questions.questions].reverse() };
    await mount([card({ input: reversed })]);
    await click(option("Birim"));
    // A multi-select waits for Devam.
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(counter()).toBe("Soru 1 / 2");
    await click(button("Devam"));
    await click(option("Postgres"));
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(apiJson).not.toHaveBeenCalled();
    expect(send().disabled).toBe(false);
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi testler?": ["Birim"], "Hangi veritabanı?": "Postgres" } });
  });

  it("a single choice auto-advances after a moment", async () => {
    vi.useFakeTimers();
    await mount([card()]);
    await click(option("SQLite"));
    expect(counter()).toBe("Soru 1 / 2");
    await act(async () => { vi.advanceTimersByTime(500); });
    expect(counter()).toBe("Soru 2 / 2");
  });

  it("free text replaces a single choice and is the answer", async () => {
    await mount([card()]);
    await click(option("Postgres"));
    await type(custom("Hangi veritabanı?"), "MySQL");
    expect(option("Postgres").getAttribute("aria-checked")).toBe("false");
    await click(button("Devam"));
    await click(option("Birim"));
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "MySQL", "Hangi testler?": ["Birim"] } });
  });

  it("Geç leaves a question unanswered; Gönder waits until every question has an answer", async () => {
    await mount([card()]);
    await click(option("Postgres"));
    await click(button("Geç"));
    expect(counter()).toBe("Soru 2 / 2");
    // Skipping cleared the first answer, and the last step has no Geç that could close the card.
    expect(button("Geç")).toBeUndefined();
    await click(option("Birim"));
    expect(send().disabled).toBe(true);
    expect(container.textContent).toContain("Göndermek için 1. soruyu da yanıtla");
    await click(byLabel("Önceki soru"));
    expect(option("Postgres").getAttribute("aria-checked")).toBe("false");
    await click(option("Postgres"));
    await click(byLabel("Sonraki soru"));
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "Postgres", "Hangi testler?": ["Birim"] } });
  });

  it("closing without answering asks first; the X and Esc alone never send", async () => {
    await mount([card()]);
    await click(byLabel("Soruyu kapat"));
    expect(container.textContent).toContain("Soru yanıtlanmadan kapatılsın mı?");
    expect(apiJson).not.toHaveBeenCalled();
    await click(button("Vazgeç"));
    expect(button("Yanıtlamadan kapat")).toBeUndefined();
    await key(option("SQLite"), "Escape");
    expect(button("Yanıtlamadan kapat")).toBeDefined();
    await key(option("SQLite"), "Escape");
    expect(button("Yanıtlamadan kapat")).toBeUndefined();
    expect(apiJson).not.toHaveBeenCalled();
    await click(byLabel("Soruyu kapat"));
    await click(button("Yanıtlamadan kapat"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer", { dismissed: true });
    expect(container.textContent).toContain("Yanıtlanmadan kapatıldı");
  });

  it("moves with the arrow keys and ⌘Enter", async () => {
    await mount([card()]);
    option("SQLite").focus();
    await key(option("SQLite"), "ArrowDown");
    expect(document.activeElement).toBe(option("Postgres"));
    await key(option("Postgres"), "ArrowDown");
    expect(document.activeElement).toBe(custom("Hangi veritabanı?"));
    await key(custom("Hangi veritabanı?"), "ArrowDown");
    expect(document.activeElement).toBe(option("SQLite"));
    await click(byLabel("Sonraki soru"));
    // Focus follows the step onto the shown question.
    expect(document.activeElement).toBe(option("Birim"));
    // In a multi-select ←/→ change the question.
    await key(option("Birim"), "ArrowLeft");
    expect(counter()).toBe("Soru 1 / 2");
    await type(custom("Hangi veritabanı?"), "MySQL");
    await key(custom("Hangi veritabanı?"), "Enter", { metaKey: true });
    expect(counter()).toBe("Soru 2 / 2");
  });

  it("a single choice is a radio group: the arrows pick as they move, wrap, and Tab enters on the pick", async () => {
    vi.useFakeTimers();
    await mount([card()]);
    const group = container.querySelector('[data-approval-question="0"]')!;
    expect(group.getAttribute("role")).toBe("radiogroup");
    expect(group.getAttribute("aria-label")).toBe("Hangi veritabanı?");
    // Nothing picked: the group's one tab stop is its first option (the free text keeps its own).
    expect([option("SQLite").tabIndex, option("Postgres").tabIndex]).toEqual([0, -1]);
    option("SQLite").focus();
    await key(option("SQLite"), "ArrowDown");
    expect(document.activeElement).toBe(option("Postgres"));
    expect(option("Postgres").getAttribute("aria-checked")).toBe("true");
    expect(option("SQLite").getAttribute("aria-checked")).toBe("false");
    expect([option("SQLite").tabIndex, option("Postgres").tabIndex]).toEqual([-1, 0]);
    // An arrow's pick never moves on by itself.
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(counter()).toBe("Soru 1 / 2");
    // ↑ from the first option wraps to the free text, the group's last stop; landing there picks nothing.
    await key(option("Postgres"), "ArrowUp");
    await key(option("SQLite"), "ArrowUp");
    expect(option("SQLite").getAttribute("aria-checked")).toBe("true");
    expect(document.activeElement).toBe(custom("Hangi veritabanı?"));
    expect(option("SQLite").getAttribute("aria-checked")).toBe("true");
    // ←/→ walk the options as ↑/↓ do and do not change the question.
    await key(custom("Hangi veritabanı?"), "ArrowDown");
    await key(option("SQLite"), "ArrowRight");
    expect(option("Postgres").getAttribute("aria-checked")).toBe("true");
    await key(option("Postgres"), "ArrowLeft");
    expect(option("SQLite").getAttribute("aria-checked")).toBe("true");
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(counter()).toBe("Soru 1 / 2");
    expect(button("Devam").disabled).toBe(false);
  });

  it("an arrow cancels a pending move on, and never throws away typed free text", async () => {
    vi.useFakeTimers();
    await mount([card()]);
    await click(option("SQLite"));
    option("SQLite").focus();
    await key(option("SQLite"), "ArrowDown");
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(counter()).toBe("Soru 1 / 2");
    expect(option("Postgres").getAttribute("aria-checked")).toBe("true");
    await type(custom("Hangi veritabanı?"), "MySQL");
    custom("Hangi veritabanı?").focus();
    await key(custom("Hangi veritabanı?"), "ArrowDown");
    // Focus moves, but the free text stays the answer until an option is chosen on purpose.
    expect(document.activeElement).toBe(option("SQLite"));
    expect(option("SQLite").getAttribute("aria-checked")).toBe("false");
    await key(option("SQLite"), "ArrowDown");
    expect(option("Postgres").getAttribute("aria-checked")).toBe("false");
    expect(custom("Hangi veritabanı?").value).toBe("MySQL");
  });

  it("a click on the focused single choice picks it and moves on", async () => {
    vi.useFakeTimers();
    await mount([card()]);
    option("SQLite").focus();
    await key(option("SQLite"), "ArrowDown");
    // The card has no Space / Enter handler of its own: options are native <button>s, and the browser turns Space
    // and Enter on a focused button into this click (jsdom does not, so the click stands in for the key).
    await click(document.activeElement!);
    expect(option("Postgres").getAttribute("aria-checked")).toBe("true");
    await act(async () => { vi.advanceTimersByTime(500); });
    expect(counter()).toBe("Soru 2 / 2");
  });

  it("in a multi-select the arrows only move focus; a click (the native button's Space) picks", async () => {
    vi.useFakeTimers();
    await mount([card({ input: { questions: [...questions.questions].reverse() } })]);
    expect(container.querySelector('[data-approval-question="0"]')!.getAttribute("role")).toBe("group");
    // Every checkbox is its own tab stop.
    expect([option("Birim").tabIndex, option("Uçtan uca").tabIndex]).toEqual([0, 0]);
    option("Birim").focus();
    await key(option("Birim"), "ArrowDown");
    expect(document.activeElement).toBe(option("Uçtan uca"));
    expect(option("Uçtan uca").getAttribute("aria-checked")).toBe("false");
    expect(option("Birim").getAttribute("aria-checked")).toBe("false");
    await click(option("Uçtan uca"));
    expect(option("Uçtan uca").getAttribute("aria-checked")).toBe("true");
    await act(async () => { vi.advanceTimersByTime(1000); });
    expect(counter()).toBe("Soru 1 / 2");
  });

  it("focus that follows the step lands on the single choice's pick", async () => {
    await mount([card()]);
    await click(option("Postgres"));
    await click(button("Devam"));
    option("Birim").focus();
    await key(option("Birim"), "ArrowLeft");
    expect(counter()).toBe("Soru 1 / 2");
    expect(document.activeElement).toBe(option("Postgres"));
  });

  it("takes a multi-line free answer: Enter and Shift+Enter add a line, ⌘/Ctrl+Enter moves on, never mid-composition", async () => {
    await mount([card()]);
    const field = custom("Hangi veritabanı?");
    expect(field.tagName).toBe("TEXTAREA");
    expect(field.maxLength).toBe(2000);
    await type(field, "Önce SQLite\nsonra Postgres");
    for (const init of [{}, { shiftKey: true }, { metaKey: true, isComposing: true }, { ctrlKey: true, isComposing: true }]) {
      const event = await key(field, "Enter", init);
      // Plain and Shift+Enter keep the browser's newline; an IME's Enter confirms the composition.
      expect(event.defaultPrevented).toBe(false);
      expect(counter()).toBe("Soru 1 / 2");
    }
    // Inside the text the arrows move the caret; from the first line ArrowUp leaves the field.
    field.focus();
    field.setSelectionRange(field.value.length, field.value.length);
    await key(field, "ArrowUp");
    expect(document.activeElement).toBe(field);
    field.setSelectionRange(2, 2);
    await key(field, "ArrowUp");
    expect(document.activeElement).toBe(option("Postgres"));
    // Leaving typed text by an arrow does not pick the option it lands on.
    expect(option("Postgres").getAttribute("aria-checked")).toBe("false");
    await key(custom("Hangi veritabanı?"), "Enter", { ctrlKey: true });
    expect(counter()).toBe("Soru 2 / 2");
    await click(option("Birim"));
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "Önce SQLite\nsonra Postgres", "Hangi testler?": ["Birim"] } });
  });

  it("grows the free answer with its text up to a limit, then scrolls, and the card grows with it, never clipping", async () => {
    const lineHeight = 20;
    const scroll = vi.spyOn(HTMLTextAreaElement.prototype, "scrollHeight", "get")
      .mockImplementation(function (this: HTMLTextAreaElement) { return this.value.split("\n").length * lineHeight; });
    try {
      await mount([card()]);
      await click(option("Postgres"));
      await click(button("Devam"));
      // The question sits in no box of its own height: the card takes its content's height, at a step and while typing.
      const around = () => container.querySelector<HTMLElement>("[data-approval-question]")!.parentElement!;
      const unboxed = () => {
        expect(around().getAttribute("style")).toBeNull();
        expect(around().className).not.toContain("overflow-hidden");
      };
      unboxed();
      const field = custom("Hangi testler?");
      await type(field, "bir\niki\nüç");
      expect(field.style.height).toBe("60px");
      expect(field.style.overflowY).toBe("hidden");
      unboxed();
      await type(field, Array.from({ length: 12 }, (_, index) => `satır ${index}`).join("\n"));
      expect(field.style.height).toBe("132px");
      expect(field.style.overflowY).toBe("auto");
    } finally {
      scroll.mockRestore();
    }
  });

  it("sends once however often it is clicked, and stays answerable after a failure", async () => {
    let fail!: (error: Error) => void;
    apiJson.mockImplementationOnce(() => new Promise((_, reject) => { fail = reject; }));
    await mount([card()]);
    await click(option("Postgres"));
    await click(button("Devam"));
    await click(option("Birim"));
    await click(send());
    await click(send());
    // ⌘Enter in the free text sends too, but not a second time.
    await key(custom("Hangi testler?"), "Enter", { metaKey: true });
    expect(apiJson).toHaveBeenCalledTimes(1);
    expect(send().disabled).toBe(true);
    expect(send().textContent).toBe("Gönderiliyor…");
    await act(async () => { fail(new Error("ağ hatası")); });
    expect(container.querySelector('[role="alert"]')!.textContent).toContain("ağ hatası");
    expect(send().disabled).toBe(false);
    await click(send());
    expect(apiJson).toHaveBeenCalledTimes(2);
    expect(container.textContent).toContain("Yanıtlandı");
  });

  it("a question that went away stops asking", async () => {
    apiJson.mockRejectedValueOnce(new ApiError(404, "yok"));
    await mount([card()]);
    await click(byLabel("Soruyu kapat"));
    await click(button("Yanıtlamadan kapat"));
    expect(container.textContent).toContain("Soru iptal edildi");
  });

  it("answered, dismissed and withdrawn cards are read-only", async () => {
    await mount([call({ completed: true, output: "x" }), card({ decision: "answered", answers: { "Hangi veritabanı?": "Postgres", "Hangi testler?": ["Birim"] } })]);
    expect(container.textContent).toContain("Yanıtlandı");
    expect([...container.querySelectorAll("[data-question-answer]")].map((node) => node.textContent)).toEqual(["Postgres", "Birim"]);
    expect(container.querySelector("input, textarea")).toBeNull();
    expect(container.querySelector("[data-question-card]")!.classList.contains("bui")).toBe(true);
    await act(async () => { root?.unmount(); });
    await mount([card({ decision: "canceled" })]);
    expect(container.textContent).toContain("Soru iptal edildi");
    expect(container.querySelector("button")).toBeNull();
  });

  it("reads a saved question back from the tool call", async () => {
    await mount([call({ completed: true, output: JSON.stringify({ answers: { "Hangi veritabanı?": "SQLite (Önerilen)", "Hangi testler?": ["Uçtan uca"] } }) })]);
    expect(container.querySelector("[data-question-card]")).not.toBeNull();
    expect(container.textContent).toContain("SQLite (Önerilen)");
    expect(container.querySelector("input, textarea")).toBeNull();
    await act(async () => { root?.unmount(); });
    await mount([call({ completed: true, output: JSON.stringify({ answers: {}, note: "kapattı" }) })]);
    expect(container.textContent).toContain("Yanıtlanmadan kapatıldı");
  });

  it("an open question is kept with the turn's cursor, so it comes back when the app reopens", async () => {
    const state = checkpointTurn({ ...emptyTranscript, items: [{ id: "u1", kind: "user", text: "sor" }, call(), card()] },
      { id: "turn-1", seq: 3, settled: false });
    const saved = (state.items[0]!.input as { _amadeusTurn: { pendingApprovals: { item: TranscriptItem }[] } })._amadeusTurn;
    expect(saved.pendingApprovals.map(({ item }) => item.approvalId)).toEqual(["ap-q"]);
    await mount([call(), saved.pendingApprovals[0]!.item]);
    expect(byLabel("Soruyu kapat")).not.toBeNull();
  });

  it("a lone question has no counter, step buttons or Geç", async () => {
    await mount([card({ input: { questions: [questions.questions[1]] } })]);
    expect(counter()).toBeUndefined();
    expect(container.querySelector('[aria-label="Önceki soru"]')).toBeNull();
    expect(button("Geç")).toBeUndefined();
    expect(container.textContent).toContain("Birden çok seçebilirsin.");
    await click(option("Birim"));
    await click(send());
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer", { answers: { "Hangi testler?": ["Birim"] } });
  });
});

const recommended = (label = "SQLite (Önerilen)", extra: Partial<{ multiSelect: boolean }> = {}) => ({
  questions: [{ question: "Hangi veritabanı?", header: "Veritabanı", multiSelect: false, ...extra,
    options: [{ label, description: "Tek dosya, kurulum yok" }, { label: "Postgres", description: "Sunucu" }, { label: "MySQL", description: "" }] }],
});

describe("recommended question", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    apiJson.mockReset();
    apiJson.mockResolvedValue(undefined);
    forgetQuestions();
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  const body = () => container.querySelector("[data-recommendation-body]")!.textContent;

  it("draws the recommended option without its mark and accepts it as the model's label", async () => {
    await mount([card({ input: recommended() })]);
    expect(container.querySelector("[data-question-card]")).not.toBeNull();
    expect(container.textContent).toContain("Hangi veritabanı?");
    expect(body()).toBe("SQLiteTek dosya, kurulum yok");
    expect(container.textContent).toContain("Önerilen");
    // No confidence data: no meter is drawn.
    expect(container.querySelector('[style*="height: 10px"]')).toBeNull();
    expect(container.querySelector('[role="radio"]')).toBeNull();
    await click(button("Kabul et"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "SQLite (Önerilen)" } });
    expect(container.textContent).toContain("Yanıtlandı");
  });

  it("an alternative becomes the recommendation and Kabul et sends it", async () => {
    await mount([card({ input: recommended() })]);
    await click(button("Alternatifler"));
    expect(button("Alternatifler").getAttribute("aria-expanded")).toBe("true");
    await click(button("Postgres"));
    expect(body()).toBe("PostgresSunucu");
    await click(button("Kabul et"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "Postgres" } });
  });

  it("the drawer takes free text and closes without answering", async () => {
    await mount([card({ input: recommended() })]);
    await click(button("Alternatifler"));
    await type(byLabel("Kendi cevabın") as HTMLTextAreaElement, "DuckDB");
    expect(body()).toBe("DuckDB");
    await click(button("Gönder"));
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "DuckDB" } });
    await act(async () => { root?.unmount(); });
    forgetQuestions();
    await mount([card({ input: recommended(), approvalId: "ap-r" })]);
    await click(button("Alternatifler"));
    await click(button("Yanıtlamadan kapat"));
    expect(apiJson).toHaveBeenLastCalledWith("gateway", "POST", "/v1/harness/approvals/ap-r/answer", { dismissed: true });
    expect(container.textContent).toContain("Yanıtlanmadan kapatıldı");
  });

  it("the drawer's free answer is multi-line: Enter adds a line, ⌘Enter sends, never mid-composition", async () => {
    await mount([card({ input: recommended() })]);
    await click(button("Alternatifler"));
    const field = byLabel("Kendi cevabın") as HTMLTextAreaElement;
    expect(field.tagName).toBe("TEXTAREA");
    expect(field.maxLength).toBe(2000);
    await type(field, "DuckDB\nsonra Postgres");
    for (const init of [{}, { shiftKey: true }, { metaKey: true, isComposing: true }]) {
      expect((await key(field, "Enter", init)).defaultPrevented).toBe(false);
    }
    expect(apiJson).not.toHaveBeenCalled();
    await key(field, "Enter", { metaKey: true });
    expect(apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-q/answer",
      { answers: { "Hangi veritabanı?": "DuckDB\nsonra Postgres" } });
  });

  it("sends once, shows a failure and stays answerable", async () => {
    let fail!: (error: Error) => void;
    apiJson.mockImplementationOnce(() => new Promise((_, reject) => { fail = reject; }));
    await mount([card({ input: recommended() })]);
    await click(button("Kabul et"));
    expect(button("Gönderiliyor…").disabled).toBe(true);
    await click(button("Gönderiliyor…"));
    expect(apiJson).toHaveBeenCalledTimes(1);
    await act(async () => { fail(new Error("ağ hatası")); });
    expect(container.querySelector('[role="alert"]')!.textContent).toContain("ağ hatası");
    await click(button("Kabul et"));
    expect(apiJson).toHaveBeenCalledTimes(2);
    expect(container.textContent).toContain("Yanıtlandı");
  });

  it("takes the mark in any case and in English, and only on a lone single-select question", async () => {
    for (const label of ["SQLite (önerilen) ", "SQLite (ÖNERİLEN)", "SQLite (Recommended)"]) {
      await mount([card({ input: recommended(label) })]);
      expect(body()).toBe("SQLiteTek dosya, kurulum yok");
      await act(async () => { root?.unmount(); });
    }
    await mount([card({ input: recommended("SQLite (Önerilen)", { multiSelect: true }) })]);
    expect(container.querySelector("[data-recommendation-body]")).toBeNull();
    expect(container.querySelectorAll('[role="checkbox"]')).toHaveLength(3);
    await act(async () => { root?.unmount(); });
    await mount([card()]);
    expect(container.querySelector("[data-recommendation-body]")).toBeNull();
    await act(async () => { root?.unmount(); });
    await mount([card({ input: recommended("SQLite") })]);
    expect(container.querySelector("[data-recommendation-body]")).toBeNull();
  });
});
