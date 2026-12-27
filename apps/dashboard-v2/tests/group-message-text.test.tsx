/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, expect, it } from "vitest";
import { GroupMessageText } from "@/components/app/group-message-text";

let root: Root;
let host: HTMLDivElement;
async function render(text: string, members: string[]) {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  if (!host?.isConnected) { host = document.createElement("div"); document.body.append(host); root = createRoot(host); }
  await act(async () => { root.render(<GroupMessageText members={members} text={text} />); });
}
const coloured = () => [...host.querySelectorAll("span")].filter((node) => node.className.includes("text-[color:var(--foreground)]")).map((node) => node.textContent);
afterEach(async () => { await act(async () => root.unmount()); host.remove(); });

it("draws a bot's message as Markdown, not as its marks", async () => {
  await render("Üç sayfa:\n\n- **Kullanım** sıkışık\n- Ses", ["hera"]);
  expect(host.textContent).not.toContain("**");
  expect(host.querySelectorAll("li")).toHaveLength(2);
});

it("colours only the names of the room, and never inside code or a link", async () => {
  await render("@hera baksın, @yok değil. `@hera` ve [@hera](https://ornek.com)", ["hera"]);
  expect(coloured()).toEqual(["@hera"]);
});

it("colours a name that joins later", async () => {
  await render("@hades başlasın", ["hera"]);
  expect(coloured()).toEqual([]);
  await render("@hades başlasın", ["hera", "hades"]);
  expect(coloured()).toEqual(["@hades"]);
});
