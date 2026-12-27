// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ChatSkillRemovalNotice } from "@/components/app/chat-skill-removal-notice";
import { chatSkillRemovalNotice } from "@/lib/chat-skills";

let root: Root | undefined;
let container: HTMLDivElement;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

it("renders the small composer status row for a removed skill", () => {
  act(() => root?.render(<ChatSkillRemovalNotice message={chatSkillRemovalNotice("Planning")} />));

  expect(container.querySelector('[role="status"]')?.textContent)
    .toBe('"Planning" skill\'i bu hedefte kullanılamıyor, kaldırıldı.');
});
