/** @vitest-environment jsdom */
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AgentAvatarStep } from "@/components/app/customize/agent-avatar-step";
import type { AvatarLibraryEntry, StoredAvatar } from "@/lib/api";
import type { BotCharacter } from "@/lib/bot-character";
import { CHARACTER_PRESETS } from "@/lib/bot-character-presets";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));

let root: Root;
let container: HTMLDivElement;
let current: StoredAvatar | null;
const save = vi.fn().mockResolvedValue(undefined);
const remove = vi.fn();

function Step({ start, library }: { start: StoredAvatar | null; library: AvatarLibraryEntry[] }) {
  const [avatar, setAvatar] = useState(start);
  current = avatar;
  return <AgentAvatarStep agentId="a" agentName="A" avatar={avatar} error={null} library={library} loading={false} onAvatarChange={setAvatar}
    onRemoveFromLibrary={remove} onSaveToLibrary={save} storageAvailable storageUnavailableMessage={null} />;
}

const button = (name: string) => [...container.querySelectorAll("button")].find((item) => (item.getAttribute("aria-label") ?? item.textContent) === name)!;
const click = (name: string) => act(async () => { button(name).click(); });
const slide = (name: string, value: number) => act(async () => {
  const input = container.querySelector<HTMLInputElement>(`input[aria-label="${name}"]`)!;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, String(value));
  input.dispatchEvent(new Event("input", { bubbles: true }));
});
const character = () => (current as { definition: BotCharacter }).definition;
const render = (start: StoredAvatar | null, library: AvatarLibraryEntry[] = []) => act(async () => { root.render(<Step library={library} start={start} />); });

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  save.mockClear(); remove.mockClear();
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("makes a character in the page, and the bot wears every change at once", async () => {
  await render(null);
  await click("Yeni karakter");
  await click("Kutu");
  await click("Yüz");
  await click("Gülen");
  await click("Kahkaha");
  await click("Düğme");
  await click("Parçalar");
  await click("Kedi");
  await click("Kollar");
  await click("Yanaklar");
  await click("Renkler");
  await click("Gövde #5a5f86");
  expect(character()).toMatchObject({ body: { shape: "box" }, eyes: { style: "laugh" }, mouth: { style: "laugh" }, nose: "button", ears: "cat", extras: ["arms"], colors: { body: "#5a5f86" } });
  await click("Kitaplığa kaydet");
  expect(save).toHaveBeenCalledWith(character());
  await click("Bitti");
  expect(container.querySelector('[aria-label="Karakter düzenleyici"]')).toBeNull();
  expect(character().body.shape).toBe("box");
});

it("puts the old look back when the changes are undone", async () => {
  const image: StoredAvatar = { kind: "image", dataUrl: "data:image/png;base64,AAAA" };
  await render(image);
  await click("Yeni karakter");
  await click("Rastgele");
  expect(current).not.toEqual(image);
  await click("Değişiklikleri geri al");
  expect(current).toEqual(image);
});

it("changes sizes with the sliders and starts another kind of eye at its own size", async () => {
  await render({ kind: "character", definition: CHARACTER_PRESETS[1] });
  await click("Düzenle");
  await slide("Gövde genişliği", 1.2);
  await click("Yüz");
  await slide("Göz yüksekliği", 0.2);
  expect(character()).toMatchObject({ body: { width: 1.2 }, eyes: { height: 0.2 } });
  const { y } = character().eyes;
  await click("Kocaman");
  expect(character().eyes).toMatchObject({ style: "big", width: 0.2, height: 0.2, y });
});

it("turns the character with the arrow keys, within bounds", async () => {
  await render({ kind: "character", definition: CHARACTER_PRESETS[1] });
  await click("Düzenle");
  const table = container.querySelector('[aria-label="Karakteri çevir"]')!;
  const press = (key: string) => act(async () => { table.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })); });
  const { turn } = character().view;
  await press("ArrowRight");
  expect(character().view.turn).toBe(turn + 5);
  for (let i = 0; i < 30; i += 1) await press("ArrowRight");
  expect(character().view.turn).toBe(60);
});

it("knows the worn character in the list whatever its field order, and offers to delete it", async () => {
  const { schema, ...rest } = CHARACTER_PRESETS[1]!;
  const entry = { id: "avatar-1", name: "Kutup", definition: { ...rest, schema } };
  await render({ kind: "character", definition: CHARACTER_PRESETS[1] }, [entry]);
  expect(container.querySelector('[aria-pressed="true"]')?.textContent).toBe("Kutup");
  await click("Listeden sil");
  expect(remove).toHaveBeenCalledWith(entry);
});

it("says so when a file is not a character", async () => {
  await render(null);
  const input = container.querySelector<HTMLInputElement>('input[type="file"]')!;
  Object.defineProperty(input, "files", { value: [new File(["{}"], "x.avatar.json")], configurable: true });
  await act(async () => { input.dispatchEvent(new Event("change", { bubbles: true })); await new Promise((resolve) => setTimeout(resolve, 10)); });
  expect(container.querySelector('[role="alert"]')?.textContent).toContain("karakter dosyası");
});
