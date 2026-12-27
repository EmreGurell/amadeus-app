import type { StoredChatTarget } from "@/components/app/model-picker";
import type { ApprovalMode } from "@/lib/api";
import { chatWorkspaceKey, clearWorkspaceDraft, openWorkspaceTab, readWorkspaceScroll, writeWorkspaceDraft, writeWorkspaceScroll, type ChatRoute } from "@/lib/chat-workspace";
import { getAttachmentsScope, releaseAttachmentsScope } from "@/lib/attachment-draft-scopes";
import { createReadyAttachment, type AttachmentMetadata, type AttachmentStateItem } from "@/lib/attachment-state.mjs";
import { writePlanMode } from "@/hooks/use-chat-plan-mode";

export const MAX_COMPOSER_TRANSFER_BYTES = 512 * 1024;
export const MAX_COMPOSER_TEXT_BYTES = 256 * 1024;
export interface PortableComposer {
  text: string; skillIds: string[]; projectId: number | null; chatProjectId?: number | null; target: StoredChatTarget | null;
  env: string; approvalMode: ApprovalMode; planMode: boolean;
}
export interface PortableAttachment extends AttachmentMetadata { environmentId: string; }
export interface ComposerTransferSeed {
  version: 1; scopeKey: string; scopeRevision: number; route: ChatRoute;
  composer: PortableComposer; attachments: PortableAttachment[]; scrollTop?: number;
}
const restored = new Map<string, ComposerTransferSeed>();
const accepted = new Map<string, ComposerTransferSeed>();
const fail = (): never => { throw new Error("composer_transfer_invalid"); };
function object(value: unknown, keys: string[]): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value) || Object.keys(value).some((key) => !keys.includes(key))) fail();
  return value as Record<string, unknown>;
}
function text(value: unknown, max: number, empty = false): string {
  if (typeof value !== "string" || new TextEncoder().encode(value as string).length > max || !empty && !value.trim() || /[\x00-\x1f\x7f-\x9f]/.test(value)) fail();
  return value as string;
}
function integer(value: unknown, min = 0): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < min) fail();
  return value as number;
}
function target(value: unknown): StoredChatTarget | null {
  if (value === null) return null;
  const item = object(value, ["kind", "agentId", "brand", "accountId", "model", "effort", "fast"]);
  if (item.kind === "agent") {
    // A native agent's effort (H3.6d) crosses as a brand's does; the gateway checks it against the model's list.
    object(item, ["kind", "agentId", "effort"]);
    return { kind: "agent", agentId: text(item.agentId, 256),
      ...(item.effort === undefined ? {} : { effort: text(item.effort, 64) }) };
  }
  if (item.kind !== "brand") fail();
  object(item, ["kind", "brand", "accountId", "model", "effort", "fast"]);
  if (item.fast !== undefined && typeof item.fast !== "boolean") fail();
  return { kind: "brand", brand: text(item.brand, 64),
    ...(item.accountId === undefined ? {} : { accountId: text(item.accountId, 256) }),
    ...(item.model === undefined ? {} : { model: text(item.model, 256) }),
    ...(item.effort === undefined ? {} : { effort: text(item.effort, 64) }),
    ...(item.fast === undefined ? {} : { fast: item.fast as boolean }) };
}
function normalizedRoute(value: unknown): ChatRoute {
  const route = object(value, ["page", "sessionId", "draftId"]);
  if (route.page !== "chat") fail();
  if (route.sessionId === null) return { page: "chat", sessionId: null, draftId: integer(route.draftId) };
  if (route.draftId !== undefined) fail();
  return { page: "chat", sessionId: integer(route.sessionId, 1) };
}

// IPC input is an explicit allowlist. No account records, credentials, File,
// preview URL, local file paths, or controller objects enter a portable seed.
export function parseComposerTransferSeed(value: unknown): ComposerTransferSeed {
  const seed = object(value, ["version", "scopeKey", "scopeRevision", "route", "composer", "attachments", "scrollTop"]);
  if (seed.version !== 1) fail();
  const route = normalizedRoute(seed.route);
  const scopeKey = text(seed.scopeKey, 128);
  if (scopeKey !== chatWorkspaceKey(route)) fail();
  const composer = object(seed.composer, ["text", "skillIds", "projectId", "chatProjectId", "target", "env", "approvalMode", "planMode"]);
  if (typeof composer.text !== "string" || new TextEncoder().encode(composer.text).length > MAX_COMPOSER_TEXT_BYTES) fail();
  if (!Array.isArray(composer.skillIds) || composer.skillIds.length > 100) fail();
  const skillIds = (composer.skillIds as unknown[]).map((id) => text(id, 256));
  if (new Set(skillIds).size !== skillIds.length) fail();
  const env = text(composer.env, 256);
  if (!["ask", "auto_risky", "full_auto"].includes(composer.approvalMode as string) || typeof composer.planMode !== "boolean") fail();
  if (!Array.isArray(seed.attachments) || seed.attachments.length > 10) fail();
  const attachments = (seed.attachments as unknown[]).map((value): PortableAttachment => {
    const item = object(value, ["id", "name", "kind", "mime", "size", "environmentId"]);
    if (!["image", "pdf", "text"].includes(item.kind as string) || item.environmentId !== env) fail();
    const size = integer(item.size);
    if (size > 20 * 1024 * 1024) fail();
    return { id: text(item.id, 256), name: text(item.name, 1024), kind: item.kind as PortableAttachment["kind"],
      mime: text(item.mime, 256), size, environmentId: env };
  });
  if (new Set(attachments.map((item) => item.id)).size !== attachments.length) fail();
  const scrollTop = seed.scrollTop ?? 0;
  if (typeof scrollTop !== "number" || !Number.isFinite(scrollTop) || scrollTop < 0 || scrollTop > Number.MAX_SAFE_INTEGER) fail();
  const result: ComposerTransferSeed = { version: 1, scopeKey, scopeRevision: integer(seed.scopeRevision), route,
    composer: { text: composer.text as string, skillIds, env, projectId: composer.projectId === null ? null : integer(composer.projectId, 1),
      chatProjectId: composer.chatProjectId == null ? null : integer(composer.chatProjectId, 1),
      target: target(composer.target), approvalMode: composer.approvalMode as ApprovalMode, planMode: composer.planMode as boolean }, attachments, scrollTop: scrollTop as number };
  if (new TextEncoder().encode(JSON.stringify(result)).length > MAX_COMPOSER_TRANSFER_BYTES) fail();
  return result;
}

export function createComposerTransferSeed(input: {
  route: ChatRoute; scopeKey: string; scopeRevision: number; composer: PortableComposer;
  attachments: readonly AttachmentStateItem[]; scrollTop?: number;
}): ComposerTransferSeed {
  if (input.attachments.some((item) => item.status !== "ready" || !item.metadata)) throw new Error("composer_transfer_attachments_pending");
  const route = input.route.sessionId === null
    ? { page: "chat", sessionId: null, draftId: input.route.draftId ?? 0 }
    : { page: "chat", sessionId: input.route.sessionId };
  const attachments = input.attachments.map(({ metadata }) => ({ id: metadata!.id, name: metadata!.name,
    kind: metadata!.kind, mime: metadata!.mime, size: metadata!.size, environmentId: input.composer.env }));
  return parseComposerTransferSeed({ version: 1, scopeKey: input.scopeKey, scopeRevision: input.scopeRevision,
    route, composer: input.composer, attachments, scrollTop: input.scrollTop ?? readWorkspaceScroll(input.scopeKey) ?? 0 });
}

export function readRestoredComposerTransferSeed(scopeKey: string): ComposerTransferSeed | undefined { return restored.get(scopeKey); }
// Read during initialization, then forget in a mount effect. Consuming in a
// render initializer would lose the seed under StrictMode's double invocation.
export function forgetRestoredComposerTransferSeed(scopeKey: string, scopeRevision: number): void {
  if (restored.get(scopeKey)?.scopeRevision === scopeRevision) restored.delete(scopeKey);
}
export function restoreComposerTransferSeed(value: unknown): ComposerTransferSeed {
  const seed = parseComposerTransferSeed(value);
  const previous = accepted.get(seed.scopeKey);
  if (previous && previous.scopeRevision >= seed.scopeRevision) {
    if (previous.scopeRevision === seed.scopeRevision) return previous;
    throw new Error("composer_transfer_stale");
  }
  const scope = getAttachmentsScope(seed.scopeKey);
  if (scope.getSnapshot().items.length) throw new Error("composer_transfer_scope_busy");
  // Reattaching may reuse a key deliberately discarded on the previous owner.
  openWorkspaceTab([], seed.route);
  writeWorkspaceDraft(seed.scopeKey, { text: seed.composer.text, skillIds: [...seed.composer.skillIds], skills: [],
    projectId: seed.composer.projectId, target: seed.composer.target, env: seed.composer.env });
  scope.restore(seed.attachments.map(({ environmentId: _environmentId, ...metadata }) => createReadyAttachment(metadata.id, metadata)));
  writePlanMode(seed.scopeKey, seed.composer.planMode);
  writeWorkspaceScroll(seed.scopeKey, seed.scrollTop ?? 0);
  accepted.set(seed.scopeKey, seed);
  restored.set(seed.scopeKey, seed);
  return seed;
}

// Invoke only after the native child-ready ACK. Taking ready items transfers
// their ownership without deleting the uploaded backend objects. A changed
// upload set rejects completion instead of accidentally discarding new input.
export function completeComposerTransferSeed(value: unknown): void {
  const seed = parseComposerTransferSeed(value);
  const scope = getAttachmentsScope(seed.scopeKey);
  const items = scope.getSnapshot().items;
  const ids = new Set(seed.attachments.map((item) => item.id));
  if (items.length !== ids.size || items.some((item) => item.status !== "ready" || !item.metadata || !ids.has(item.metadata.id))) {
    throw new Error("composer_transfer_stale");
  }
  scope.takeReady();
  releaseAttachmentsScope(seed.scopeKey);
  clearWorkspaceDraft(seed.scopeKey);
  restored.delete(seed.scopeKey);
  accepted.delete(seed.scopeKey);
}


// Native ACK has already made the child authoritative. If strict completion
// finds newer source input, relinquish only the transferred upload references;
// preserve all other source input for recovery without deleting backend files.
export function relinquishComposerTransferAttachments(value: unknown): void {
  const seed = parseComposerTransferSeed(value);
  const scope = getAttachmentsScope(seed.scopeKey);
  const transferred = new Set(seed.attachments.map((item) => item.id));
  const ready = scope.takeReady();
  scope.restore(ready.filter((item) => !item.metadata || !transferred.has(item.metadata.id)));
}
