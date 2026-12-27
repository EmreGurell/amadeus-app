/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import SelectionActions from "@/components/beautiful-ui/selection-actions";
import { TranscriptSelectionActions } from "@/components/app/transcript-selection-actions";
import { isUsableSelection, quoteSelection, selectionPrompt, SELECTION_QUOTE_LIMIT } from "@/lib/selection-prompt";

let root: Root | undefined;
let container: HTMLDivElement;

async function render(node: React.ReactNode) {
  await act(async () => { root!.render(node); });
}

const rect = (left: number, top: number, width: number, height: number): DOMRect =>
  ({ left, top, width, height, right: left + width, bottom: top + height, x: left, y: top, toJSON: () => ({}) }) as DOMRect;

describe("selection prompt", () => {
  it("quotes the selection under the action's instruction", () => {
    expect(selectionPrompt("explain", "İlk satır\r\n\r\nikinci satır")).toBe("Şu bölümü açıkla:\n\n> İlk satır\n>\n> ikinci satır");
    expect(selectionPrompt("grammar", "metin")).toBe("Şu bölümün dil bilgisini düzelt:\n\n> metin");
    expect(selectionPrompt(null, "  metin ", "  Tabloya çevir ")).toBe("Tabloya çevir\n\n> metin");
  });

  it("cuts a long selection at the quote limit and says so", () => {
    const quote = quoteSelection("a".repeat(SELECTION_QUOTE_LIMIT + 10));
    expect(quote.startsWith(`> ${"a".repeat(SELECTION_QUOTE_LIMIT)}…`)).toBe(true);
    expect(quote.endsWith("(Alıntı 4.000 karakterde kesildi.)")).toBe(true);
  });

  it("ignores whitespace and single-character selections", () => {
    expect(isUsableSelection("  \n ")).toBe(false);
    expect(isUsableSelection(" a ")).toBe(false);
    expect(isUsableSelection("ab")).toBe(true);
  });
});

describe("Selection Actions", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    Range.prototype.getClientRects = function getClientRects() { return [rect(100, 200, 300, 20)] as unknown as DOMRectList; };
    Range.prototype.getBoundingClientRect = function getBoundingClientRect() { return rect(100, 180, 300, 40); };
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.getSelection()?.removeAllRanges();
    document.body.innerHTML = "";
    vi.useRealTimers();
  });

  const anchor = { x: 250, top: 180, bottom: 220 };
  const bar = () => document.querySelector<HTMLElement>("[data-selection-actions-bar]");
  const action = (id: string) => document.querySelector<HTMLButtonElement>(`[data-selection-action="${id}"]`);

  it("offers Turkish actions without the demo passage or the Keep / Discard result", async () => {
    await render(<SelectionActions open anchor={anchor} onAction={vi.fn()} onClose={vi.fn()} />);
    expect(bar()!.hidden).toBe(false);
    expect(bar()!.querySelector('[role="toolbar"]')?.getAttribute("aria-label")).toBe("Seçim eylemleri");
    expect(bar()!.textContent).toContain("Açıkla");
    expect(bar()!.textContent).toContain("İyileştir");
    for (const demo of ["Pistachio", "Keep", "Discard", "Improving"]) expect(document.body.textContent).not.toContain(demo);
    expect(bar()!.querySelector('input[aria-label="Ne yapılsın?"]')).not.toBeNull();
  });

  it("expands to the other actions, keeping hidden ones out of the tab order, and runs one", async () => {
    const onAction = vi.fn();
    await render(<SelectionActions open anchor={anchor} onAction={onAction} onClose={vi.fn()} />);
    expect(action("shorten")!.closest("[inert]")).not.toBeNull();
    await act(async () => { bar()!.querySelector<HTMLButtonElement>('button[aria-label="Daha fazla eylem"]')!.click(); });
    expect(action("shorten")!.closest("[inert]")).toBeNull();
    expect(action("tone")!.textContent).toBe("Ton");
    expect(action("grammar")!.textContent).toBe("Dil bilgisi");
    await act(async () => { action("shorten")!.click(); });
    expect(onAction).toHaveBeenCalledWith("shorten", undefined);
  });

  it("sends a typed instruction, closes on Esc and moves between controls with the arrows", async () => {
    const onAction = vi.fn();
    const onClose = vi.fn();
    await render(<SelectionActions open anchor={anchor} onAction={onAction} onClose={onClose} />);
    const input = bar()!.querySelector<HTMLInputElement>("input")!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(input, "Tabloya çevir");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(action("explain")!.closest("[inert]")).not.toBeNull();
    await act(async () => { input.form!.requestSubmit(); });
    expect(onAction).toHaveBeenCalledWith("custom", "Tabloya çevir");

    await render(<SelectionActions open={false} anchor={null} onAction={onAction} onClose={onClose} />);
    await render(<SelectionActions open anchor={anchor} onAction={onAction} onClose={onClose} />);
    expect(bar()!.querySelector<HTMLInputElement>("input")!.value).toBe("");
    action("explain")!.focus();
    await act(async () => { action("explain")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true })); });
    expect(document.activeElement).toBe(action("improve"));
    await act(async () => { action("improve")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("is hidden while closed", async () => {
    await render(<SelectionActions open={false} anchor={null} onAction={vi.fn()} onClose={vi.fn()} />);
    expect(bar()!.hidden).toBe(true);
  });

  describe("over the transcript", () => {
    const onSend = vi.fn();
    beforeEach(async () => {
      onSend.mockReset();
      await render(<div>
        <div data-selection-actions="">
          <p id="reply">Yanıtın ilk cümlesi. İkinci cümle.</p>
          <pre id="code">go test ./...</pre>
        </div>
        <p id="outside">Dökümün dışında bir metin.</p>
        <TranscriptSelectionActions onSend={onSend} />
      </div>);
    });

    const select = (id: string, start: number, end: number) => {
      const node = document.getElementById(id)!.firstChild!;
      const range = document.createRange();
      range.setStart(node, start);
      range.setEnd(node, end);
      const selection = document.getSelection()!;
      selection.removeAllRanges();
      selection.addRange(range);
    };
    const mouseSelect = async (id: string, start: number, end: number) => {
      vi.useFakeTimers();
      document.getElementById(id)!.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
      select(id, start, end);
      document.dispatchEvent(new Event("selectionchange"));
      document.getElementById(id)!.dispatchEvent(new MouseEvent("pointerup", { bubbles: true, button: 0 }));
      await act(async () => { vi.advanceTimersByTime(1); });
      vi.useRealTimers();
    };

    it("appears for a mouse selection in a reply and sends the chosen action with the quote", async () => {
      await mouseSelect("reply", 0, 20);
      expect(bar()!.hidden).toBe(false);
      await act(async () => { action("explain")!.click(); });
      expect(onSend).toHaveBeenCalledWith("Şu bölümü açıkla:\n\n> Yanıtın ilk cümlesi.");
      expect(bar()!.hidden).toBe(true);
      expect(document.getSelection()!.isCollapsed).toBe(true);
    });

    it("does not appear in a code block, outside the transcript, or for whitespace", async () => {
      await mouseSelect("code", 0, 7);
      expect(bar()!.hidden).toBe(true);
      await mouseSelect("outside", 0, 8);
      expect(bar()!.hidden).toBe(true);
      await mouseSelect("reply", 20, 21);
      expect(bar()!.hidden).toBe(true);
    });

    it("follows a keyboard selection, takes Tab into the bar and gives focus back on Esc", async () => {
      vi.useFakeTimers();
      const reply = document.getElementById("reply")!;
      reply.tabIndex = -1;
      reply.focus();
      select("reply", 21, 34);
      document.dispatchEvent(new Event("selectionchange"));
      await act(async () => { vi.advanceTimersByTime(150); });
      vi.useRealTimers();
      expect(bar()!.hidden).toBe(false);

      await act(async () => { reply.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true })); });
      expect(document.activeElement).toBe(action("explain"));
      await act(async () => { action("explain")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
      expect(bar()!.hidden).toBe(true);
      expect(document.activeElement).toBe(reply);
    });

    it("closes when the selection goes away or on Esc, without touching the selection", async () => {
      await mouseSelect("reply", 0, 20);
      await act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
      expect(bar()!.hidden).toBe(true);
      expect(document.getSelection()!.toString()).toBe("Yanıtın ilk cümlesi.");

      await mouseSelect("reply", 0, 20);
      expect(bar()!.hidden).toBe(false);
      vi.useFakeTimers();
      document.getSelection()!.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
      await act(async () => { vi.advanceTimersByTime(150); });
      vi.useRealTimers();
      expect(bar()!.hidden).toBe(true);
    });
  });
});
