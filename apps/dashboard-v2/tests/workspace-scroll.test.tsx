import { act } from "react";
import { createRoot } from "react-dom/client";
import { WorkspaceScroll } from "@/components/app/workspace-scroll";
const mocks = vi.hoisted(() => ({ context: { scrollToBottom: vi.fn() } }));
vi.mock("use-stick-to-bottom", async (original) => ({ ...await original<any>(), useStickToBottomContext: () => mocks.context }));

async function mount(scope: string | undefined, loading: boolean) {
 globalThis.IS_REACT_ACT_ENVIRONMENT = true;
 const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
 await act(async () => root.render(<WorkspaceScroll scope={scope} loading={loading} />));
 const render = (nextScope: string | undefined, nextLoading: boolean) =>
  act(async () => root.render(<WorkspaceScroll scope={nextScope} loading={nextLoading} />));
 const unmount = async () => { await act(async () => root.unmount()); node.remove(); };
 return { render, unmount };
}

describe("WorkspaceScroll", () => {
 let frames: FrameRequestCallback[];
 beforeEach(() => {
  mocks.context.scrollToBottom.mockClear();
  frames = [];
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => { frames.push(callback); return frames.length; });
  vi.stubGlobal("cancelAnimationFrame", vi.fn());
 });
 afterEach(() => { vi.unstubAllGlobals(); });

 it("waits for the history, then jumps instantly to the newest message and once more after layout", async () => {
  const view = await mount("session:1", true);
  expect(mocks.context.scrollToBottom).not.toHaveBeenCalled();
  await view.render("session:1", false);
  expect(mocks.context.scrollToBottom).toHaveBeenCalledTimes(1);
  expect(mocks.context.scrollToBottom).toHaveBeenLastCalledWith({ animation: "instant", ignoreEscapes: true });
  frames.forEach((frame) => frame(0));
  expect(mocks.context.scrollToBottom).toHaveBeenCalledTimes(2);
  await view.unmount();
 });

 it("does not pull the reader back down when the same chat re-renders", async () => {
  const view = await mount("session:1", false);
  frames.forEach((frame) => frame(0));
  mocks.context.scrollToBottom.mockClear();
  await view.render("session:1", false);
  expect(mocks.context.scrollToBottom).not.toHaveBeenCalled();
  await view.unmount();
 });

 it("jumps again when another chat opens, ignoring any earlier scroll position", async () => {
  const view = await mount("session:1", false);
  mocks.context.scrollToBottom.mockClear();
  await view.render("session:2", true);
  await view.render("session:2", false);
  expect(mocks.context.scrollToBottom).toHaveBeenCalledWith({ animation: "instant", ignoreEscapes: true });
  await view.unmount();
 });

 it("does nothing without a scope", async () => {
  const view = await mount(undefined, false);
  expect(mocks.context.scrollToBottom).not.toHaveBeenCalled();
  await view.unmount();
 });
});
