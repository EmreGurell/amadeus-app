import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { MAX_PROJECT_PHOTO_LENGTH, prepareProjectPhoto, readProjectPhoto, subscribeProjectPhotos, validProjectPhoto, writeProjectPhoto } from "@/lib/project-photo";
import { ProjectPhoto, ProjectPhotoPicker } from "@/components/app/project-photo";
const PHOTO = "data:image/webp;base64,aGVsbG8=";
let root: Root | undefined;
let host: HTMLDivElement;
beforeEach(() => { localStorage.clear(); globalThis.IS_REACT_ACT_ENVIRONMENT = true; host = document.createElement("div"); document.body.append(host); });
afterEach(() => { act(() => root?.unmount()); root = undefined; host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
it("stores only bounded local raster images and validates the project id", () => {
  for (const value of ["https://example.test/photo.png", "data:image/svg+xml;base64,aA==", "data:image/webp;base64,", "data:image/webp;base64," + "a".repeat(MAX_PROJECT_PHOTO_LENGTH)]) expect(validProjectPhoto(value)).toBe(false);
  for (const id of [0, -1, NaN, 1.5, Number.MAX_SAFE_INTEGER + 1]) expect(() => writeProjectPhoto(id, PHOTO)).toThrow();
  writeProjectPhoto(7, PHOTO); expect(readProjectPhoto(7)).toBe(PHOTO); expect(readProjectPhoto(8)).toBeNull();
  writeProjectPhoto(7, null); expect(readProjectPhoto(7)).toBeNull();
});
it("notifies the current window and matching storage changes only", () => {
  const notify = vi.fn(); const unsubscribe = subscribeProjectPhotos(notify);
  writeProjectPhoto(7, PHOTO); expect(notify).toHaveBeenCalledTimes(1);
  window.dispatchEvent(new StorageEvent("storage", { key: "unrelated" })); expect(notify).toHaveBeenCalledTimes(1);
  window.dispatchEvent(new StorageEvent("storage", { key: "amadeus.v2.projectPhoto:7" })); expect(notify).toHaveBeenCalledTimes(2);
  unsubscribe(); writeProjectPhoto(7, null); expect(notify).toHaveBeenCalledTimes(2);
});
it("reports persistence failure without claiming that the photo was saved", () => {
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new DOMException("blocked", "QuotaExceededError"); });
  expect(() => writeProjectPhoto(7, PHOTO)).toThrow("Fotoğraf bu bilgisayara kaydedilemedi."); expect(readProjectPhoto(7)).toBeNull();
});
it("updates visible project photos and falls back when image decoding fails", () => {
  root = createRoot(host); act(() => root!.render(<ProjectPhoto projectId={7} fallback={<span>Varsayılan</span>} />));
  expect(host.textContent).toBe("Varsayılan");
  act(() => writeProjectPhoto(7, PHOTO)); expect(host.querySelector("img")?.getAttribute("src")).toBe(PHOTO);
  act(() => host.querySelector("img")!.dispatchEvent(new Event("error"))); expect(host.textContent).toBe("Varsayılan");
});
it("rejects unsupported and oversized input before decoding", async () => {
  await expect(prepareProjectPhoto(new File(["x"], "image.svg", { type: "image/svg+xml" }))).rejects.toThrow("PNG, JPG veya WebP seç.");
  await expect(prepareProjectPhoto(new File([new Uint8Array(5 * 1024 * 1024 + 1)], "large.png", { type: "image/png" }))).rejects.toThrow("en fazla 5 MB");
});
function mockImage(decode: () => Promise<void> = () => Promise.resolve()) {
  const draw = vi.fn();
  vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:photo-test"); const revoke = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  vi.stubGlobal("Image", class { src = ""; naturalWidth = 800; naturalHeight = 400; decode = decode; });
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ drawImage: draw } as unknown as CanvasRenderingContext2D);
  vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockReturnValue(PHOTO);
  return { draw, revoke };
}
it("normalizes a photo to a bounded square and always releases the temporary URL", async () => {
  const { draw, revoke } = mockImage(); const file = new File(["image"], "photo.png", { type: "image/png" });
  await expect(prepareProjectPhoto(file)).resolves.toBe(PHOTO);
  expect(draw).toHaveBeenCalledWith(expect.anything(), 200, 0, 400, 400, 0, 0, 256, 256); expect(revoke).toHaveBeenCalledWith("blob:photo-test");
});
it("releases the URL and gives a readable error for a corrupted photo", async () => {
  const { revoke } = mockImage(() => Promise.reject(new Error("decode failed")));
  await expect(prepareProjectPhoto(new File(["bad"], "bad.png", { type: "image/png" }))).rejects.toThrow("Fotoğraf açılamadı."); expect(revoke).toHaveBeenCalled();
});
it("does not apply a delayed photo after its picker is closed", async () => {
  let finish!: () => void; mockImage(() => new Promise<void>((resolve) => { finish = resolve; }));
  const changed = vi.fn(); const busy = vi.fn(); root = createRoot(host);
  act(() => root!.render(<ProjectPhotoPicker value={null} onChange={changed} onBusyChange={busy} />));
  const input = host.querySelector("input")!; Object.defineProperty(input, "files", { configurable: true, value: [new File(["image"], "photo.png", { type: "image/png" })] });
  act(() => input.dispatchEvent(new Event("change", { bubbles: true }))); expect(busy).toHaveBeenCalledWith(true);
  act(() => root!.unmount()); root = undefined; await act(async () => { finish(); await Promise.resolve(); }); expect(changed).not.toHaveBeenCalled();
});
