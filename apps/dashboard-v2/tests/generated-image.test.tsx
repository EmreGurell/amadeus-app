import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { GeneratedImage } from "../src/components/app/generated-image";
import { AppErrorBoundary } from "../src/components/app/app-error-boundary";
import { setImageGenerationRenderError } from "./mocks/img-fx";

const attachment = {
  id: "0123456789abcdefghijklmnopqrstuv",
  name: "generated.png",
  kind: "image" as const,
  mime: "image/png",
  size: 8192,
  width: 1024,
  height: 1024,
};

let root: Root | undefined;
const originalMatchMedia = window.matchMedia;

globalThis.IS_REACT_ACT_ENVIRONMENT = true;

function mount(
  item: Parameters<typeof GeneratedImage>[0]["item"],
  includeAppTree = false,
): HTMLElement {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const content = includeAppTree ? (
    <AppErrorBoundary>
      <>
        <GeneratedImage item={item} />
        <div data-testid="application-tree">Sohbet kullanılabilir</div>
      </>
    </AppErrorBoundary>
  ) : (
    <GeneratedImage item={item} />
  );
  act(() => root?.render(content));
  return container;
}

async function settleLazyComponent(container: HTMLElement): Promise<void> {
  for (let attempt = 0; attempt < 10 && !container.querySelector('[data-testid="img-fx-mock"]'); attempt += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 5));
    });
  }
}

describe("GeneratedImage", () => {
  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    setImageGenerationRenderError(null);
    if (originalMatchMedia) Object.defineProperty(window, "matchMedia", { configurable: true, value: originalMatchMedia });
    else Reflect.deleteProperty(window, "matchMedia");
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("shows the animated loading mosaic while generation is in progress", async () => {
    const container = mount({ id: "image-1", kind: "image", callId: "call-1", completed: false });
    expect(container.querySelector('[role="status"]')?.textContent).toContain("Görsel oluşturuluyor…");
    expect((container.querySelector('[role="status"] > div') as HTMLDivElement).style.width).toBe("280px");

    await settleLazyComponent(container);
    expect(container.querySelector('[data-testid="img-fx-mock"]')).not.toBeNull();
  });

  it("keeps the loading card static when reduced motion is requested", () => {
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      value: () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }),
    });
    const container = mount({ id: "image-1", kind: "image", callId: "call-1", completed: false });

    expect(container.querySelector('[role="status"]')).not.toBeNull();
    expect(container.querySelector('[data-testid="img-fx-mock"]')).toBeNull();
  });

  it("keeps the app tree alive with a static card when image rendering throws", async () => {
    const error = new Error("WebGL initialization failed");
    setImageGenerationRenderError(error);
    const errorLog = vi.spyOn(console, "error").mockImplementation(() => {});
    const container = mount({ id: "image-1", kind: "image", callId: "call-1", completed: false }, true);

    for (
      let attempt = 0;
      attempt < 10 && !errorLog.mock.calls.some(([message]) => message === "[GeneratedImage] Image effect failed:");
      attempt += 1
    ) {
      await act(async () => {
        await new Promise((resolve) => setTimeout(resolve, 5));
      });
    }

    expect(container.querySelector('[data-testid="generated-image-static-loading-visual"]')).not.toBeNull();
    expect(container.querySelector('[role="status"]')?.textContent).toContain("Görsel oluşturuluyor…");
    expect(container.querySelector('[data-testid="img-fx-mock"]')).toBeNull();
    expect(container.querySelector('[data-testid="application-tree"]')?.textContent).toBe("Sohbet kullanılabilir");
    expect(container.textContent).not.toContain("Bir hata oluştu");
    expect(errorLog.mock.calls.filter(([message]) => message === "[GeneratedImage] Image effect failed:")).toHaveLength(1);
  });

  it("shows a completed image with its dimensions and opens the shared preview", () => {
    const container = mount({
      id: "image-1", kind: "image", callId: "call-1", completed: true, attachments: [attachment],
    });
    expect(container.textContent).toContain("1024×1024 · PNG");
    expect(container.querySelector('button[aria-label="generated.png görselini büyüt"]')).not.toBeNull();

    act(() => (container.querySelector('button[aria-label="generated.png görselini büyüt"]') as HTMLButtonElement).click());
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("generated.png görsel önizlemesi");
  });

  it("shows failures as a single line without an image card", () => {
    const container = mount({
      id: "image-1", kind: "image", callId: "call-1", completed: true, isError: true, text: "Görsel üretimi reddedildi.",
    });

    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Görsel üretimi reddedildi.");
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("button")).toBeNull();
  });

  it("downloads through the desktop bridge link without opening the preview", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({
      ok: true, status: 200, blob: async () => new Blob(["image"], { type: "image/png" }),
    }));
    vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:generated-image");
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    const container = mount({
      id: "image-1", kind: "image", callId: "call-1", completed: true, attachments: [attachment],
    });
    const downloadButton = container.querySelector('button[aria-label="Görseli indir"]') as HTMLButtonElement;

    await act(async () => {
      downloadButton.click();
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(click).toHaveBeenCalledTimes(1);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });
});
