import { StrictMode, act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useAttachments, releaseAttachmentsScope, releaseAllAttachmentsScopes } from "@/hooks/use-attachments";
const mocks = vi.hoisted(() => ({ upload: vi.fn(), remove: vi.fn(), api: vi.fn() }));
vi.mock("@/lib/attachment-api", () => ({ uploadAttachment: mocks.upload, deleteAttachment: mocks.remove }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.api }));
let root: Root, container: HTMLDivElement;
let draft!: ReturnType<typeof useAttachments>;
let referenced = new Set<string>();
const getReferences = () => referenced;
const meta = (id: string) => ({ id, name: `${id}.txt`, kind: "text" as const, mime: "text/plain", size: 1 });
const file = () => new File(["a"], "a.txt", { type: "text/plain" });
function deferred<T>() { let resolve!: (value: T) => void; return { promise: new Promise<T>((yes) => { resolve = yes; }), resolve: (value: T) => resolve(value) }; }
function Workspace({ scope, retain = true }: { scope: string; retain?: boolean }) {
  draft = useAttachments(scope, getReferences, { retainOnScopeChange: retain });
  return <span>{draft.items.map((item) => `${item.fileName}:${item.status}`).join(",")}</span>;
}
async function render(scope: string, retain = true, strict = false) {
  const workspace = <Workspace scope={scope} retain={retain} />;
  await act(async () => root.render(strict ? <StrictMode>{workspace}</StrictMode> : workspace));
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true; referenced = new Set();
  mocks.upload.mockReset().mockResolvedValue(meta("uploaded"));
  mocks.remove.mockReset().mockResolvedValue(undefined); mocks.api.mockReset().mockResolvedValue(undefined);
  URL.createObjectURL = vi.fn(() => "blob:preview"); URL.revokeObjectURL = vi.fn();
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => {
  await act(async () => { root.unmount(); releaseAllAttachmentsScopes(); }); container.remove();
});
it("retains ready attachments across tab switches until explicitly closed", async () => {
  await render("draft:a"); await act(async () => { await draft.addFiles([file()]); });
  await render("draft:b"); expect(draft.items).toHaveLength(0); expect(mocks.remove).not.toHaveBeenCalled();
  await render("draft:a"); expect(draft.items[0]?.metadata?.id).toBe("uploaded");
  await act(async () => releaseAttachmentsScope("draft:a")); expect(mocks.remove).toHaveBeenCalledWith("uploaded");
});
it("keeps pending uploads and previews in their original scope", async () => {
  const pending = deferred<ReturnType<typeof meta>>(); mocks.upload.mockReturnValue(pending.promise);
  await render("draft:a"); let adding!: Promise<void>;
  await act(async () => { adding = draft.addFiles([new File(["a"], "a.png", { type: "image/png" })]); });
  const signal = mocks.upload.mock.calls[0]![2].signal as AbortSignal;
  await render("draft:b"); expect(signal.aborted).toBe(false); expect(URL.revokeObjectURL).not.toHaveBeenCalled();
  await act(async () => { pending.resolve(meta("old")); await adding; });
  expect(draft.items).toHaveLength(0); expect(mocks.remove).not.toHaveBeenCalled();
  await render("draft:a"); expect(draft.items[0]?.metadata?.id).toBe("old");
});
it("closes an uploading scope and deletes its late unbound result", async () => {
  const pending = deferred<ReturnType<typeof meta>>(); mocks.upload.mockReturnValue(pending.promise);
  await render("draft:a"); let adding!: Promise<void>;
  await act(async () => { adding = draft.addFiles([file()]); });
  const signal = mocks.upload.mock.calls[0]![2].signal as AbortSignal;
  await render("draft:b"); await act(async () => releaseAttachmentsScope("draft:a")); expect(signal.aborted).toBe(true);
  await act(async () => { pending.resolve(meta("late")); await adding; });
  expect(mocks.remove).toHaveBeenCalledWith("late"); expect(draft.items).toHaveLength(0);
});
it("preserves sent and referenced restored attachments on close", async () => {
  await render("session:1"); await act(async () => { await draft.addFiles([file()]); });
  let sent!: ReturnType<typeof draft.takeReady>;
  await act(async () => { sent = draft.takeReady(); }); referenced = new Set(["uploaded"]);
  await act(async () => draft.restore(sent)); await render("draft:b"); referenced = new Set();
  await act(async () => releaseAttachmentsScope("session:1")); expect(mocks.remove).not.toHaveBeenCalled();
});
it("adopts the originating draft while another tab is active", async () => {
  await render("draft:a"); await act(async () => { await draft.addFiles([file()]); }); const adoptA = draft.adoptScope;
  await render("draft:b"); await act(async () => adoptA("session:1")); expect(draft.items).toHaveLength(0);
  await render("session:1"); expect(draft.items[0]?.metadata?.id).toBe("uploaded");
  await act(async () => releaseAttachmentsScope("draft:a")); expect(mocks.remove).not.toHaveBeenCalled();
});
it("releases default scopes on departure and survives StrictMode effect replay", async () => {
  await render("draft:legacy", false, true); await act(async () => { await draft.addFiles([file()]); });
  expect(draft.items[0]?.status).toBe("ready"); await render("draft:other", false, true);
  expect(mocks.remove).toHaveBeenCalledWith("uploaded"); expect(draft.items).toHaveLength(0);
});
