export type AttachmentUploadErrorKind = "connect" | "timeout" | "http" | "local";
export class AttachmentUploadError extends Error {
  kind: AttachmentUploadErrorKind;
  status?: number;
  constructor(kind: AttachmentUploadErrorKind, message: string, status?: number);
}
export function attachmentContentDisposition(fileName: string): string;
export function normalizeAttachmentUploadError(error: unknown): AttachmentUploadError;
export function shouldRetryAttachmentUpload(error: unknown): boolean;
