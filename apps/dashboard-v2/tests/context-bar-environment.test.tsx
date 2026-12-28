import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ContextBar, type EnvironmentChip } from "@/components/app/chat-screen";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(), Channel: class {} }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => undefined), emit: vi.fn() }));
let root: Root, container: HTMLDivElement;
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; });

const servers = [
  { id: "a1", name: "Atölye", url: "https://amadeus.example.test", signed_in: true },
  { id: "b2", name: "Ev", url: "https://home.example.test", signed_in: false },
];
const environment = (patch: Partial<EnvironmentChip> = {}): EnvironmentChip => ({ value: "local", servers, onChange: vi.fn(), onSignIn: vi.fn(), ...patch });
async function render(chip: EnvironmentChip | undefined, locked = false) {
  await act(async () => { root.render(<ContextBar project={null} projects={[]} adhocWorkdir={null} branch={null} locked={locked}
    missingProject={false} onProject={() => {}} environment={chip} />); });
}
const trigger = () => document.querySelector<HTMLButtonElement>('button[aria-label="Ortam"]')!;
const open = () => act(async () => {
  trigger().dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 0, ctrlKey: false }));
  trigger().click();
});
const items = () => Array.from(document.querySelectorAll('[role="menuitem"]')).map((item) => item.textContent);

it("shows the static chip on this Mac when no server is saved", async () => {
  await render(environment({ servers: [] }));
  expect(trigger()).toBeNull();
  expect(document.body.textContent).toContain("Yerel");
});

it("names this Mac as Yerel and a server by its name", async () => {
  await render(environment());
  expect(trigger().textContent).toBe("Yerel");
  await render(environment({ value: "a1" }));
  expect(trigger().textContent).toBe("Atölye");
  expect(trigger().dataset.environment).toBe("a1");
});

it("lists this Mac and the servers, picks a signed-in one and sends a lapsed one to its sign-in", async () => {
  const chip = environment();
  await render(chip);
  await open();
  expect(items()).toEqual(["Bu bilgisayar", "Atölye", "Ev — giriş yap"]);
  expect(document.body.textContent).not.toContain("example.test");
  const menuItems = Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'));
  await act(async () => { menuItems[1].click(); });
  expect(chip.onChange).toHaveBeenCalledWith("a1");
  await open();
  await act(async () => { Array.from(document.querySelectorAll<HTMLElement>('[role="menuitem"]'))[2].click(); });
  expect(chip.onSignIn).toHaveBeenCalledOnce();
  expect(chip.onChange).toHaveBeenCalledTimes(1);
});

it("locks the chip once the chat has started", async () => {
  await render(environment({ value: "a1" }), true);
  expect(trigger().disabled).toBe(true);
  expect(trigger().textContent).toBe("Atölye");
  await open();
  expect(items()).toEqual([]);
});

it("keeps a server's chat visible as its server even if the server left the list", async () => {
  await render(environment({ value: "gone", servers }));
  expect(trigger().textContent).toBe("Sunucu");
});

it("locks the chip while the first answer is still coming, even though the chat has no id yet", async () => {
  await render(environment({ value: "a1", locked: true }));
  expect(trigger().disabled).toBe(true);
  await render(environment({ value: "a1", locked: false }));
  expect(trigger().disabled).toBe(false);
});
