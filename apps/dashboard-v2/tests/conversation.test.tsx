import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { writeGeneralDisplayPreferences } from "@/lib/general-preferences";
import { Conversation } from "@/components/ai-elements/conversation";

vi.mock("use-stick-to-bottom", async () => {
  const { createElement } = await import("react");
  const StickToBottom = ({ children, initial, resize, ...props }: Record<string, unknown>) => createElement(
    "div",
    { ...props, "data-initial": initial, "data-resize": resize },
    children as React.ReactNode,
  );
  const Content = ({ children, ...props }: Record<string, unknown>) => createElement(
    "div",
    props,
    children as React.ReactNode,
  );
  Object.assign(StickToBottom, { Content });
  return {
    StickToBottom,
    useStickToBottomContext: () => ({ isAtBottom: true, scrollToBottom: vi.fn() }),
  };
});

describe("Conversation reduced motion", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    window.localStorage.clear();
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    writeGeneralDisplayPreferences({ fontFamily: "", reduceMotion: false });
  });

  it("uses instant initial and resize scrolling when reduced motion is enabled", async () => {
    writeGeneralDisplayPreferences({ fontFamily: "", reduceMotion: true });

    await act(async () => { root?.render(<Conversation />); });

    const conversation = container.querySelector('[role="log"]');
    expect(conversation?.getAttribute("data-initial")).toBe("instant");
    expect(conversation?.getAttribute("data-resize")).toBe("instant");
  });
});
