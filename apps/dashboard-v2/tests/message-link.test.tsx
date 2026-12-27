import { act } from "react";
import { createRoot } from "react-dom/client";
import { MessageResponse } from "@/components/ai-elements/message";
import { openAndCopyLink } from "@/lib/open-link";

const openUrl = vi.hoisted(() => vi.fn(async (_url: string) => {}));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl }));

const writeText = vi.fn(async (_text: string) => {});

beforeEach(() => {
  openUrl.mockReset().mockResolvedValue(undefined);
  writeText.mockReset().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
});
afterEach(() => { document.body.innerHTML = ""; });

describe("mesajdaki bağlantı", () => {
  it("tek tıkla açılır ve kopyalanır, pencere sormaz", async () => {
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    await act(async () => root.render(<MessageResponse>{"Bak: [sayfa](https://example.com/a?b=1)"}</MessageResponse>));
    const link = container.querySelector<HTMLAnchorElement>("a[data-streamdown=link]")!;
    expect(link.textContent).toBe("sayfa");
    await act(async () => { link.click(); });
    expect(openUrl).toHaveBeenCalledExactlyOnceWith("https://example.com/a?b=1");
    expect(writeText).toHaveBeenCalledExactlyOnceWith("https://example.com/a?b=1");
    expect(document.querySelector("[data-streamdown=link-safety-modal]")).toBeNull();
    expect(document.querySelector("[data-link-notice]")?.textContent).toBe("Kopyalandı");
    await act(async () => root.unmount());
  });

  it("tarayıcıda açılamayan yolu yalnız kopyalar", async () => {
    await openAndCopyLink("/tmp/bir%20dosya.txt");
    expect(openUrl).not.toHaveBeenCalled();
    expect(writeText).toHaveBeenCalledWith("/tmp/bir dosya.txt");
  });

  it("açılamazsa söyler, tek bildirim kalır", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    openUrl.mockRejectedValue(new Error("x"));
    await openAndCopyLink("https://example.com");
    await openAndCopyLink("https://example.com");
    const notices = document.querySelectorAll("[data-link-notice]");
    expect(notices).toHaveLength(1);
    expect(notices[0].textContent).toBe("Bağlantı açılamadı, adresi kopyalandı");
  });
});
