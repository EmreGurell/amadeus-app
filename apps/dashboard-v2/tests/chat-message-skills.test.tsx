import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { UserMessage } from "@/components/app/message-parts";
import type { DashboardSkill } from "@/lib/api";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const planning = { id: "skill-plan", name: "planning", description: "Plan", type: "prompt" } as DashboardSkill;
let root: Root | undefined;
let container: HTMLDivElement;

function mount(text: string, onEdit?: ReturnType<typeof vi.fn>) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const item = { kind: "user", id: "user-1", text } as TranscriptItem;
  act(() => root?.render(<UserMessage item={item} skills={[planning]} onEdit={onEdit} />));
}

function click(element: Element | null) {
  if (!element) throw new Error("Expected message control was not rendered");
  act(() => element.dispatchEvent(new MouseEvent("click", { bubbles: true })));
}

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

describe("skill tokens in user messages", () => {
  it("renders known leading skill names as pills and leaves unknown slash text intact", () => {
    mount("/planning Keep this concise");
    const bubble = container.querySelector(".bg-surface")!;
    expect(bubble.textContent).toContain("/planning");
    expect(bubble.textContent).toContain("Keep this concise");
    expect(bubble.querySelector(".font-mono")?.textContent).toBe("/planning");

    act(() => root?.render(<UserMessage item={{ kind: "user", id: "user-2", text: "/unknown keep this" } as TranscriptItem}
      skills={[planning]} />));
    const unknownBubble = container.querySelector(".bg-surface")!;
    expect(unknownBubble.textContent).toContain("/unknown keep this");
    expect(unknownBubble.querySelector(".font-mono")).toBeNull();
  });

  it("reconstructs skill ids and body when a message is edited and resubmitted", () => {
    const onEdit = vi.fn();
    mount("/planning Keep this", onEdit);
    click(container.querySelector('[aria-label="Düzenle ve yeniden gönder"]'));
    const textarea = container.querySelector<HTMLTextAreaElement>('[aria-label="Mesajı düzenle"]');
    expect(textarea?.value).toBe("Keep this");
    expect(container.textContent).toContain("/planning");
    click([...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Yeni sohbette gönder")) ?? null);
    expect(onEdit).toHaveBeenCalledWith("Keep this", [], ["skill-plan"]);
  });
});
