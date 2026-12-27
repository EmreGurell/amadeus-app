// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ChatBackground } from "@/components/app/chat-background";
import { ChatBackgroundSettings } from "@/components/app/settings-chat-background";
import { AsciiRenderer } from "@/lib/ascii-scenes/renderer";
import { applyChatTransparency, CHAT_BACKGROUND_SCENES, readChatBackground, writeChatBackground } from "@/lib/chat-background";

const KEY = "amadeus.v2.chat-background";
let root: Root, host: HTMLDivElement;

function fakeContext() {
  return { setTransform: vi.fn(), clearRect: vi.fn(), fillText: vi.fn(), measureText: () => ({ width: 720 }), font: "", fillStyle: "", textBaseline: "" };
}
const radio = (label: string) => [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((option) => option.textContent === label)!;
const backgroundCanvas = () => host.querySelector("canvas[data-chat-background]");

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} }));
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => fakeContext()) as never);
  localStorage.clear();
  window.dispatchEvent(new StorageEvent("storage", { key: null }));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals();
});

it("starts blank and keeps what the user chose", () => {
  expect(readChatBackground().scene).toBe("none");
  writeChatBackground({ scene: "aurora" });
  writeChatBackground({ brightness: 900 });
  expect(readChatBackground()).toEqual({ scene: "aurora", brightness: 100, transparency: 38 });
  expect(JSON.parse(localStorage.getItem(KEY)!)).toEqual({ scene: "aurora", brightness: 100, transparency: 38 });
});

it("reads an unknown scene or broken storage as blank", () => {
  for (const stored of ['{"scene":"removed-scene"}', "{", "null"]) {
    localStorage.setItem(KEY, stored);
    window.dispatchEvent(new StorageEvent("storage", { key: KEY, newValue: stored }));
    expect(readChatBackground().scene).toBe("none");
  }
});

it("sets how much shows through the page, also without a scene", async () => {
  const alpha = () => document.documentElement.style.getPropertyValue("--chat-page-alpha");
  applyChatTransparency();
  expect(alpha()).toBe("0.62");
  await act(async () => root.render(<ChatBackgroundSettings />));
  const slider = host.querySelector<HTMLInputElement>('input[aria-label="Arkaplan saydamlığı"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(slider, "70");
    slider.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(readChatBackground()).toMatchObject({ scene: "none", transparency: 70 });
  expect(alpha()).toBe("0.3");
  // A choice stored before the setting existed keeps the look it had.
  localStorage.setItem(KEY, '{"scene":"wig","brightness":60}');
  window.dispatchEvent(new StorageEvent("storage", { key: KEY }));
  expect(alpha()).toBe("0.62");
});

it("draws a canvas only while a scene is chosen", async () => {
  await act(async () => root.render(<ChatBackground working={false} conversation={false} />));
  expect(backgroundCanvas()).toBeNull();
  await act(async () => writeChatBackground({ scene: "wig" }));
  expect(backgroundCanvas()?.getAttribute("data-chat-background")).toBe("wig");
  await act(async () => writeChatBackground({ scene: "none" }));
  expect(backgroundCanvas()).toBeNull();
});

it("offers every scene and a blank background in settings", async () => {
  await act(async () => root.render(<ChatBackgroundSettings />));
  expect(host.querySelectorAll('[role="radio"]')).toHaveLength(CHAT_BACKGROUND_SCENES.length + 1);
  expect(radio("Yok").getAttribute("aria-checked")).toBe("true");
  expect(host.querySelector('input[aria-label="Arkaplan belirginliği"]')).toBeNull();

  await act(async () => radio("Kara Delik").click());
  expect(readChatBackground().scene).toBe("black-hole");
  expect(radio("Kara Delik").getAttribute("aria-checked")).toBe("true");
  expect(host.querySelector('input[aria-label="Arkaplan belirginliği"]')).not.toBeNull();

  await act(async () => radio("Yok").click());
  expect(readChatBackground().scene).toBe("none");
  expect(host.querySelector('input[aria-label="Arkaplan belirginliği"]')).toBeNull();
});

it.each(CHAT_BACKGROUND_SCENES.map((scene) => scene.id))("draws %s at wide, narrow and tiny sizes", (scene) => {
  const context = fakeContext(), canvas = document.createElement("canvas");
  vi.spyOn(canvas, "getContext").mockReturnValue(context as never);
  const renderer = new AsciiRenderer(canvas, scene);
  for (const [width, height] of [[1440, 860], [360, 700], [10, 10]]) {
    context.fillText.mockClear();
    renderer.resize(width, height);
    for (let frame = 0; frame < 5; frame++) renderer.render(.05, { working: frame > 2, dimmed: frame > 2 });
    if (width > 10) expect(context.fillText).toHaveBeenCalled();
  }
});
