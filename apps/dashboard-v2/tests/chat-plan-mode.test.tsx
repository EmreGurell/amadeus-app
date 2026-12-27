// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { readPlanMode, resetPlanModeMemory, useChatPlanMode, writePlanMode } from "@/hooks/use-chat-plan-mode";

let root: Root;
let container: HTMLDivElement;
let plan: ReturnType<typeof useChatPlanMode>;
function Harness({ scope }: { scope: string }) {
  plan = useChatPlanMode(scope);
  return null;
}
beforeEach(() => {
  localStorage.clear();
  resetPlanModeMemory();
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("is off by default and per chat: a saved chat keeps its choice, others are untouched", async () => {
  await act(async () => root.render(<Harness scope="session:7" />));
  expect(plan.on).toBe(false);
  await act(async () => plan.change(true));
  expect(plan.on).toBe(true);
  expect(readPlanMode("session:7")).toBe(true);
  await act(async () => root.render(<Harness scope="session:8" />));
  expect(plan.on).toBe(false);
  await act(async () => root.render(<Harness scope="session:7" />));
  expect(plan.on).toBe(true);
  await act(async () => plan.change(false));
  expect(readPlanMode("session:7")).toBe(false);
});

it("keeps a draft's choice in memory only and hands it to the chat it becomes", async () => {
  await act(async () => root.render(<Harness scope="draft:3" />));
  await act(async () => plan.change(true));
  expect(plan.on).toBe(true);
  expect(localStorage.length).toBe(0);
  // useChatSession does this when the first message creates the chat.
  writePlanMode("session:12", true);
  await act(async () => root.render(<Harness scope="session:12" />));
  expect(plan.on).toBe(true);
});

it("keeps each draft's own choice while other chats are open", async () => {
  await act(async () => root.render(<Harness scope="draft:1" />));
  await act(async () => plan.change(true));
  await act(async () => root.render(<Harness scope="draft:2" />));
  expect(plan.on).toBe(false);
  await act(async () => plan.change(false));
  await act(async () => root.render(<Harness scope="draft:1" />));
  expect(plan.on).toBe(true);
});

it("survives a storage that throws", async () => {
  const get = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
  const set = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
  await act(async () => root.render(<Harness scope="session:7" />));
  expect(plan.on).toBe(false);
  await act(async () => plan.change(true));
  expect(plan.on).toBe(true);
  get.mockRestore(); set.mockRestore();
});
