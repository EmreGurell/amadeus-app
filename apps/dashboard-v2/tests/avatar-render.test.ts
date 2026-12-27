/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { renderStoredAvatarPng } from "@/lib/avatar-render";
import { paintCharacter } from "@/lib/bot-character-gl";
import { CHARACTER_PRESETS } from "@/lib/bot-character-presets";

// jsdom has no canvas; the drawing itself is looked at in a real browser.
vi.mock("@/lib/bot-character-gl", () => ({ paintCharacter: vi.fn(() => document.createElement("canvas")) }));

const definition = CHARACTER_PRESETS[2]!;

const PNG_BYTES = [0x89, 0x50, 0x4e, 0x47];
const PNG_BASE64 = btoa(String.fromCharCode(...PNG_BYTES));

let imageSize = { width: 256, height: 256 };
let loadedSources: string[] = [];
let context: ReturnType<typeof fakeContext>;
let toBlob: ReturnType<typeof vi.fn>;

function fakeContext() {
  return {
    drawImage: vi.fn(),
    imageSmoothingEnabled: false,
    imageSmoothingQuality: "low",
  };
}

class FakeImage {
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  naturalWidth = 0;
  naturalHeight = 0;
  set src(value: string) {
    loadedSources.push(value);
    this.naturalWidth = imageSize.width;
    this.naturalHeight = imageSize.height;
    queueMicrotask(() => this.onload?.());
  }
}

beforeEach(() => {
  imageSize = { width: 256, height: 256 };
  loadedSources = [];
  context = fakeContext();
  toBlob = vi.fn((callback: BlobCallback) => callback(new Blob([new Uint8Array(PNG_BYTES)], { type: "image/png" })));
  vi.stubGlobal("Image", FakeImage);
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(() => context as never);
  HTMLCanvasElement.prototype.toBlob = toBlob as never;
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("renderStoredAvatarPng", () => {
  it("paints a character onto one canvas and keeps its definition as source", async () => {
    const result = await renderStoredAvatarPng({ kind: "character", definition });

    expect(result).toEqual({ base64: PNG_BASE64, source: { system: "amadeus-character", data: definition } });
    expect(paintCharacter).toHaveBeenCalledWith(definition, 256);
    expect(toBlob).toHaveBeenCalledTimes(1);
    expect(loadedSources).toEqual([]);
  });

  it("passes on an error of the canvas", async () => {
    toBlob.mockImplementationOnce(() => { throw new Error("boom"); });

    await expect(renderStoredAvatarPng({ kind: "character", definition })).rejects.toThrow("boom");
  });

  it("center-crops a non-square image and scales it to the requested size", async () => {
    imageSize = { width: 400, height: 200 };
    const dataUrl = "data:image/jpeg;base64,AAAA";

    const result = await renderStoredAvatarPng({ kind: "image", dataUrl });

    expect(result).toEqual({ base64: PNG_BASE64, source: null });
    expect(loadedSources).toEqual([dataUrl]);
    expect(context.drawImage).toHaveBeenCalledWith(expect.any(FakeImage), 100, 0, 200, 200, 0, 0, 256, 256);
    expect(toBlob).toHaveBeenCalledWith(expect.any(Function), "image/png");
  });

  it("rejects an image that is not png, jpeg or webp", async () => {
    await expect(renderStoredAvatarPng({ kind: "image", dataUrl: "data:image/gif;base64,AAAA" })).rejects.toThrow();
  });

  it("rejects an invalid character", async () => {
    await expect(renderStoredAvatarPng({ kind: "character", definition: { nope: true } })).rejects.toThrow("Avatar tanımı geçersiz");
  });
});
