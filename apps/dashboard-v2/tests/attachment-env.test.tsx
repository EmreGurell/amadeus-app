import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MessageAttachments } from "@/components/app/attachment-views";
import { attachmentPreviewUrl, checkAttachment, deleteAttachment, openAttachment } from "@/lib/attachment-api";
import { AttachmentEnvContext } from "@/lib/attachment-env";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => undefined) }));

const id = "a".repeat(32);
beforeEach(() => { mocks.invoke.mockReset().mockResolvedValue({ status: 200, path: null, message: null }); });

it("asks this Mac with exactly the old arguments, and a server with its target", async () => {
  await checkAttachment(id);
  await openAttachment(id, "a.pdf");
  await deleteAttachment(id);
  expect(mocks.invoke.mock.calls).toEqual([
    ["attachment_status", { id }], ["attachment_open", { id, name: "a.pdf" }], ["attachment_delete", { id }],
  ]);
  mocks.invoke.mockClear();
  await checkAttachment(id, "srv1");
  await openAttachment(id, "a.pdf", "srv1");
  await deleteAttachment(id, "srv1");
  await checkAttachment(id, "local");
  expect(mocks.invoke.mock.calls).toEqual([
    ["attachment_status", { id, target: "srv1" }], ["attachment_open", { id, name: "a.pdf", target: "srv1" }],
    ["attachment_delete", { id, target: "srv1" }], ["attachment_status", { id }],
  ]);
});

it("builds a preview address that names the server only when there is one", () => {
  expect(attachmentPreviewUrl(id)).toBe(`amadeus-attachment://localhost/${id}`);
  expect(attachmentPreviewUrl(id, "local")).toBe(`amadeus-attachment://localhost/${id}`);
  expect(attachmentPreviewUrl(id, "srv1")).toBe(`amadeus-attachment://localhost/${id}?target=srv1`);
  expect(attachmentPreviewUrl("short", "srv1")).toBeNull();
});

it("uses the address WebView2 answers on Windows", () => {
  const platform = vi.spyOn(navigator, "platform", "get").mockReturnValue("Win32");
  expect(attachmentPreviewUrl(id)).toBe(`http://amadeus-attachment.localhost/${id}`);
  expect(attachmentPreviewUrl(id, "srv1")).toBe(`http://amadeus-attachment.localhost/${id}?target=srv1`);
  platform.mockRestore();
});

describe("transcript attachments", () => {
  let root: Root, container: HTMLDivElement;
  beforeEach(() => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  });
  afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; });
  const files = [{ id, name: "rapor.pdf", kind: "pdf" as const, mime: "application/pdf", size: 10 }];
  const images = [{ id: "b".repeat(32), name: "foto.png", kind: "image" as const, mime: "image/png", size: 10 }];

  it("opens a file of a server chat on that server", async () => {
    await act(async () => { root.render(<AttachmentEnvContext.Provider value="srv1"><MessageAttachments attachments={files} /></AttachmentEnvContext.Provider>); });
    await act(async () => { container.querySelector<HTMLButtonElement>("button")!.click(); });
    expect(mocks.invoke).toHaveBeenCalledWith("attachment_open", { id, name: "rapor.pdf", target: "srv1" });
  });

  it("opens a file of this Mac's chat without a target", async () => {
    await act(async () => { root.render(<MessageAttachments attachments={files} />); });
    await act(async () => { container.querySelector<HTMLButtonElement>("button")!.click(); });
    expect(mocks.invoke).toHaveBeenCalledWith("attachment_open", { id, name: "rapor.pdf" });
  });

  it("shows the image of a server chat from that server", async () => {
    await act(async () => { root.render(<AttachmentEnvContext.Provider value="srv1"><MessageAttachments attachments={images} /></AttachmentEnvContext.Provider>); });
    expect(container.querySelector("img")?.getAttribute("src")).toBe(`amadeus-attachment://localhost/${"b".repeat(32)}?target=srv1`);
  });
});
