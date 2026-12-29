// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";

vi.mock("@/lib/api", () => ({ apiJson: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => {}), Channel: class {} }));
vi.mock("@xterm/xterm", () => ({ Terminal: class {} }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: class {} }));

it("draws only the newest of the pictures that came while one was drawn, and lets go of each", async () => {
  const waiting: (() => void)[] = [];
  const close = vi.fn();
  const read: string[] = [];
  vi.stubGlobal("createImageBitmap", async (blob: Blob) => {
    read.push(await new Promise<string>((done) => { const reader = new FileReader(); reader.onload = () => done(String(reader.result)); reader.readAsText(blob); }));
    await new Promise<void>((done) => waiting.push(done));
    return { width: 1280, height: 1500, close };
  });
  const drawImage = vi.fn();
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ drawImage } as never);
  const { BrowserCard } = await import("@/components/app/browser-strip"); // after the stub: it looks once
  const { BrowserPictures, parseChatBrowser } = await import("@/lib/chat-browser");
  const pictures = new BrowserPictures();
  const page = (image?: string) => parseChatBrowser({ open: true, url: "https://a.com/", ...(image ? { image: btoa(image) } : {}) })!;
  const browser = { page: page(), pictures, error: null, pending: null, watching: true, setWatching() {}, act() {} } as never;
  const container = document.createElement("div");
  const root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const settle = () => act(async () => { await new Promise((done) => setTimeout(done, 20)); });
  await act(async () => root.render(<BrowserCard browser={browser} place={{ shows: () => false, enlarge() {} } as never} />));
  expect(container.querySelector("canvas")).toBeNull();
  await act(async () => pictures.take(page("bir")));
  await settle();
  await act(async () => { pictures.take(page("iki")); pictures.take(page("uc")); });
  waiting.shift()!(); await settle();
  waiting.shift()!(); await settle();
  expect(read).toEqual(["bir", "uc"]);
  expect(drawImage).toHaveBeenCalledTimes(2);
  expect(close).toHaveBeenCalledTimes(2);
  expect(container.querySelector("canvas")!.height).toBe(1500);
  await act(async () => root.unmount());
});
