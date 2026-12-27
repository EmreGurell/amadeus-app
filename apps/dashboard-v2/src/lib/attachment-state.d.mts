import type { AttachmentKind, AttachmentMetadata } from "@amadeus/chat-core/attachment";
export type { AttachmentKind, AttachmentMetadata } from "@amadeus/chat-core/attachment";
export type AttachmentCapabilities = Record<AttachmentKind, boolean> & { reason?: string; model?: string };
export interface AttachmentStateItem {
  id: string;
  fileName: string;
  kind: AttachmentKind;
  size: number;
  status: "uploading" | "ready" | "error";
  metadata?: AttachmentMetadata;
  error?: string;
  previewUrl?: string;
}
export const MAX_CHAT_ATTACHMENTS: number;
export const MAX_ATTACHMENT_BYTES: number;
export function classifyAttachmentName(name: string): AttachmentKind | null;
export function preflightAttachmentFiles(files: ArrayLike<{ name: string; size: number }>, currentCount: number): {
  accepted: Array<{ file: File; kind: AttachmentKind }>;
  rejected: Array<{ name: string; reason: string }>;
};
export function createUploadingAttachment(id: string, fileName: string, kind: AttachmentKind, size: number): AttachmentStateItem;
export function createReadyAttachment(id: string, metadata: AttachmentMetadata): AttachmentStateItem;
export function forkAttachmentsForComposer(attachments: AttachmentMetadata[], newId?: () => string): AttachmentStateItem[];
export function retryMessagePayload(user: { text?: string; attachments?: AttachmentMetadata[] } | null | undefined): {
  prompt: string;
  attachments: AttachmentMetadata[];
};
export function transcriptAttachmentIds(items: Array<{ attachments?: AttachmentMetadata[] }>): Set<string>;
export function unreferencedAttachmentIds(attachments: Array<{ id: string }>, referencedIds: ReadonlySet<string>): string[];
export function attachmentReducer(items: AttachmentStateItem[], action: any): AttachmentStateItem[];
export function canSubmitAttachments(items: AttachmentStateItem[], capabilities: AttachmentCapabilities | null): boolean;
export function unsupportedAttachmentMessage(kind: AttachmentKind, model: string, reason?: string): string;
export function queuedMessage(text: string, items?: AttachmentStateItem[]): { text: string; attachments: AttachmentMetadata[] };
export function formatAttachmentSize(size: number): string;
