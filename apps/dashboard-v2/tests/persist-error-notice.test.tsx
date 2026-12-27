import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PersistErrorNotice } from "@/components/app/chat-screen";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(), Channel: class {} }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => undefined), emit: vi.fn() }));
let root: Root, container: HTMLDivElement;
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; });

it("keeps the save notice short and shows its reason on one clipped line, all of it in the title", async () => {
  const error = `HTTP 409: ${"conflict ".repeat(40)}end`;
  await act(async () => { root.render(<PersistErrorNotice error={error} />); });
  const notice = container.querySelector('[role="status"]')!;
  expect(notice.querySelector("p")!.textContent).toBe("Sohbet kaydedilemedi");
  const reason = notice.querySelector<HTMLElement>("[data-persist-error]")!;
  expect(reason.textContent).toBe(error);
  expect(reason.title).toBe(error);
  expect(reason.className).toContain("truncate");
});
