import { act, createElement, StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createComposerTransferSeed, parseComposerTransferSeed, restoreComposerTransferSeed, completeComposerTransferSeed, relinquishComposerTransferAttachments, readRestoredComposerTransferSeed, forgetRestoredComposerTransferSeed, MAX_COMPOSER_TEXT_BYTES, type PortableComposer } from "@/lib/composer-transfer";
import { clearAllWorkspaceDrafts, clearWorkspaceDraft, readWorkspaceDraft, readWorkspaceScroll, writeWorkspaceDraft, writeWorkspaceScroll } from "@/lib/chat-workspace";
import { getAttachmentsScope, releaseAllAttachmentsScopes } from "@/lib/attachment-draft-scopes";
import { createReadyAttachment, type AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { readPlanMode } from "@/hooks/use-chat-plan-mode";

const mocks = vi.hoisted(() => ({ deleted: vi.fn(async () => {}), api: vi.fn(async () => undefined) }));
vi.mock("@/lib/attachment-api", () => ({ deleteAttachment: mocks.deleted, uploadAttachment: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.api }));
let nextScope = 800;
const metadata: AttachmentMetadata = { id: "fixture-upload", name: "notes.txt", kind: "text", mime: "text/plain", size: 12 };
const composer: PortableComposer = { text: "unsent fixture\nsecond line", skillIds: ["fixture-skill"], projectId: 1, chatProjectId: 7,
  target: { kind: "brand", brand: "codex", accountId: "fixture-account", model: "fixture-model", effort: "high", fast: false },
  env: "local", approvalMode: "auto_risky", planMode: true };
function fixture() {
  const draftId = ++nextScope;
  return createComposerTransferSeed({ route: { page: "chat", sessionId: null, draftId }, scopeKey: `draft:${draftId}`,
    scopeRevision: 1, composer, attachments: [createReadyAttachment("local-file", metadata)] });
}
beforeEach(() => { mocks.deleted.mockClear(); mocks.api.mockClear(); localStorage.clear(); });
afterEach(() => { releaseAllAttachmentsScopes(); clearAllWorkspaceDrafts(); vi.restoreAllMocks(); });

describe("portable composer validation", () => {
  it("round trips only portable metadata and drops the local item/preview identity", () => {
    const seed = fixture();
    expect(parseComposerTransferSeed(JSON.parse(JSON.stringify(seed)))).toEqual(seed);
    expect(seed.attachments).toEqual([{ ...metadata, environmentId: "local" }]);
    expect(JSON.stringify(seed)).not.toContain("local-file");
  });
  it.each(["uploading", "error"] as const)("refuses %s attachments before any ownership is changed", (status) => {
    expect(() => createComposerTransferSeed({ route: { page: "chat", sessionId: null, draftId: 9 }, scopeKey: "draft:9",
      scopeRevision: 1, composer, attachments: [{ id: "file", fileName: "notes.txt", kind: "text", size: 12, status }] })).toThrow("composer_transfer_attachments_pending");
  });
  it("rejects scope mismatch, remote attachment mismatch and duplicate upload IDs", () => {
    const seed = fixture();
    expect(() => parseComposerTransferSeed({ ...seed, scopeKey: "session:42" })).toThrow();
    expect(() => parseComposerTransferSeed({ ...seed, attachments: [{ ...seed.attachments[0], environmentId: "other" }] })).toThrow();
    expect(() => parseComposerTransferSeed({ ...seed, attachments: [seed.attachments[0], seed.attachments[0]] })).toThrow();
  });
  it("rejects unapproved records, credentials and blob URLs at every boundary", () => {
    const seed = fixture();
    for (const invalid of [
      { ...seed, credentials: "fixture-private" },
      { ...seed, route: { ...seed.route, fork: {} } },
      { ...seed, composer: { ...seed.composer, headers: {} } },
      { ...seed, composer: { ...seed.composer, target: { kind: "agent", agent: { id: "fixture-agent" } } } },
      { ...seed, attachments: [{ ...seed.attachments[0], previewUrl: "blob:fixture" }] },
    ]) expect(() => parseComposerTransferSeed(invalid)).toThrow("composer_transfer_invalid");
  });
  it("enforces byte limits for multibyte text and the escaped JSON envelope", () => {
    const seed = fixture();
    expect(() => parseComposerTransferSeed({ ...seed, composer: { ...seed.composer, text: "ğ".repeat(MAX_COMPOSER_TEXT_BYTES / 2 + 1) } })).toThrow();
    expect(() => parseComposerTransferSeed({ ...seed, composer: { ...seed.composer, text: "\u0000".repeat(100000) } })).toThrow();
    expect(() => parseComposerTransferSeed({ ...seed, attachments: Array.from({ length: 11 }, (_, index) => ({ ...seed.attachments[0], id: `file-${index}` })) })).toThrow();
  });
});

describe("portable composer ownership", () => {
  it("restores text, chosen model, plan mode and ready attachment metadata, idempotently", () => {
    const seed = fixture();
    clearWorkspaceDraft(seed.scopeKey);
    expect(restoreComposerTransferSeed(seed)).toEqual(seed);
    expect(readWorkspaceDraft(seed.scopeKey)).toMatchObject({ text: composer.text, skillIds: composer.skillIds, target: composer.target, env: "local" });
    expect(readPlanMode(seed.scopeKey)).toBe(true);
    expect(getAttachmentsScope(seed.scopeKey).getSnapshot().items[0]).toMatchObject({ status: "ready", metadata });
    expect(getAttachmentsScope(seed.scopeKey).getSnapshot().items[0]).not.toHaveProperty("previewUrl");
    restoreComposerTransferSeed(seed);
    expect(getAttachmentsScope(seed.scopeKey).getSnapshot().items).toHaveLength(1);
    expect(mocks.deleted).not.toHaveBeenCalled();
  });
  it("leaves the source intact before ACK and completes without deleting transferred backend objects", () => {
    const seed = fixture();
    const scope = getAttachmentsScope(seed.scopeKey);
    scope.restore([createReadyAttachment("source-file", metadata)]);
    writeWorkspaceDraft(seed.scopeKey, { text: composer.text, skillIds: [], skills: [] });
    expect(scope.getSnapshot().items).toHaveLength(1);
    expect(readWorkspaceDraft(seed.scopeKey)?.text).toBe(composer.text);
    completeComposerTransferSeed(seed);
    expect(scope.getSnapshot().items).toEqual([]);
    expect(readWorkspaceDraft(seed.scopeKey)).toBeUndefined();
    expect(mocks.deleted).not.toHaveBeenCalled();
    expect(mocks.api).not.toHaveBeenCalled();
    writeWorkspaceDraft(seed.scopeKey, { text: "late unmount snapshot", skillIds: [], skills: [] });
    expect(readWorkspaceDraft(seed.scopeKey)).toBeUndefined();
  });
  it("rejects completion if attachments changed during a pending transfer", () => {
    const seed = fixture();
    const scope = getAttachmentsScope(seed.scopeKey);
    scope.restore([createReadyAttachment("source-file", metadata), createReadyAttachment("new-file", { ...metadata, id: "new-upload" })]);
    expect(() => completeComposerTransferSeed(seed)).toThrow("composer_transfer_stale");
    expect(scope.getSnapshot().items).toHaveLength(2);
    expect(mocks.deleted).not.toHaveBeenCalled();
  });
  it("does not replace a scope already holding input and rejects older restored revisions", () => {
    const seed = fixture();
    const scope = getAttachmentsScope(seed.scopeKey);
    scope.restore([createReadyAttachment("existing-file", metadata)]);
    expect(() => restoreComposerTransferSeed(seed)).toThrow("composer_transfer_scope_busy");
    scope.takeReady();
    restoreComposerTransferSeed({ ...seed, scopeRevision: 2 });
    expect(() => restoreComposerTransferSeed(seed)).toThrow("composer_transfer_stale");
  });
});


describe("portable composer contract parity", () => {
  it("uses UTF8 byte limits for bounded identifiers and validates JS-safe route IDs", () => {
    const seed = fixture();
    const env = "é".repeat(128);
    const multibyte = { ...seed, composer: { ...seed.composer, env }, attachments: seed.attachments.map((item) => ({ ...item, environmentId: env })) };
    expect(parseComposerTransferSeed(multibyte).composer.env).toBe(env);
    expect(() => parseComposerTransferSeed({ ...multibyte, composer: { ...multibyte.composer, env: env + "é" } })).toThrow();
    expect(() => parseComposerTransferSeed({ ...seed, composer: { ...seed.composer, skillIds: ["é".repeat(129)] } })).toThrow();
    expect(parseComposerTransferSeed({ ...seed, composer: { ...seed.composer, skillIds: Array.from({ length: 100 }, (_, i) => `skill-${i}`) } }).composer.skillIds).toHaveLength(100);
    for (const route of [
      { page: "chat", sessionId: 0 }, { page: "chat", sessionId: -1 },
      { page: "chat", sessionId: Number.MAX_SAFE_INTEGER + 1 }, { page: "chat", sessionId: 42, draftId: 1 },
      { page: "chat", sessionId: null, draftId: -1 }, { page: "chat", sessionId: null },
    ]) expect(() => parseComposerTransferSeed({ ...seed, route })).toThrow();
  });
  it("preserves separate chat project association and the reading position", () => {
    const seed = fixture();
    writeWorkspaceScroll(seed.scopeKey, 317.5);
    const exported = createComposerTransferSeed({ route: seed.route, scopeKey: seed.scopeKey, scopeRevision: 2,
      composer, attachments: [createReadyAttachment("source-file", metadata)] });
    expect(exported.composer.chatProjectId).toBe(7);
    expect(exported.scrollTop).toBe(317.5);
    writeWorkspaceScroll(seed.scopeKey, 0);
    restoreComposerTransferSeed(exported);
    expect(readWorkspaceScroll(seed.scopeKey)).toBe(317.5);
  });
  it("reads initial defaults through StrictMode double render and forgets them in an idempotent effect", async () => {
    (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
    const seed = fixture(); restoreComposerTransferSeed(seed);
    const node = document.createElement("div"); document.body.append(node); const root = createRoot(node);
    function Harness() {
      const [initial] = useState(() => readRestoredComposerTransferSeed(seed.scopeKey));
      useEffect(() => { if (initial) forgetRestoredComposerTransferSeed(initial.scopeKey, initial.scopeRevision); }, [initial]);
      return createElement("output", null, initial?.composer.approvalMode ?? "no-transfer");
    }
    try {
      await act(async () => root.render(createElement(StrictMode, null, createElement(Harness))));
      expect(node.textContent).toBe("auto_risky");
      expect(readRestoredComposerTransferSeed(seed.scopeKey)).toBeUndefined();
      restoreComposerTransferSeed(seed); // A duplicate IPC delivery must not restore consumed defaults.
      expect(readRestoredComposerTransferSeed(seed.scopeKey)).toBeUndefined();
      expect(getAttachmentsScope(seed.scopeKey).getSnapshot().items).toHaveLength(1);
    } finally { await act(async () => root.unmount()); node.remove(); }
  });
});


describe("post-ACK recovery ownership", () => {
  it("relinquishes child-owned uploads without deleting them and preserves newer input", async () => {
    const seed = fixture();
    const scope = getAttachmentsScope(seed.scopeKey);
    scope.restore([createReadyAttachment("source-file", metadata), createReadyAttachment("extra-file", { ...metadata, id: "extra-upload" }),
      { id: "pending-file", fileName: "pending.txt", kind: "text", size: 10, status: "uploading" }]);
    writeWorkspaceDraft(seed.scopeKey, { text: "newer recovery draft", skillIds: [], skills: [] });
    expect(() => completeComposerTransferSeed(seed)).toThrow("composer_transfer_stale");
    relinquishComposerTransferAttachments(seed);
    expect(scope.getSnapshot().items.map((item) => item.id).sort()).toEqual(["extra-file", "pending-file"]);
    expect(readWorkspaceDraft(seed.scopeKey)?.text).toBe("newer recovery draft");
    expect(mocks.deleted).not.toHaveBeenCalled();
    expect(mocks.api).not.toHaveBeenCalled();
    relinquishComposerTransferAttachments(seed); // Repeated notifications preserve the same recovery set.
    expect(scope.getSnapshot().items.map((item) => item.id).sort()).toEqual(["extra-file", "pending-file"]);
    releaseAllAttachmentsScopes();
    await Promise.resolve(); await Promise.resolve();
    expect(mocks.deleted).not.toHaveBeenCalledWith(metadata.id);
    expect(mocks.deleted).toHaveBeenCalledWith("extra-upload");
  });
});
