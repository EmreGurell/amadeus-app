import type { AttachmentCapabilities, PickedFile } from '../domain/entities.ts';

// The gateway refuses a file over 20 MiB and a message with more than 10 files.
export const MAX_ATTACHMENT_BYTES = 20 * 1024 * 1024;
export const MAX_ATTACHMENTS_PER_MESSAGE = 10;

export type PickedKind = 'image' | 'pdf' | 'text';

// The kind the gateway will most likely give the file; it decides from content, this only picks which
// capability to check before spending an upload.
export function guessKind(file: Pick<PickedFile, 'mimeType' | 'name'>): PickedKind {
  const mime = file.mimeType.toLowerCase();
  if (mime.startsWith('image/')) return 'image';
  if (mime === 'application/pdf' || file.name.toLowerCase().endsWith('.pdf')) return 'pdf';
  return 'text';
}

// Why a picked file cannot be attached, or null when it can. `count` is how many are already on the message.
export function attachmentProblem(file: PickedFile, capabilities: AttachmentCapabilities, count: number): string | null {
  if (count >= MAX_ATTACHMENTS_PER_MESSAGE) return `Bir mesaja en çok ${MAX_ATTACHMENTS_PER_MESSAGE} dosya eklenir.`;
  if (file.size !== null && file.size > MAX_ATTACHMENT_BYTES) return 'Dosya 20 MB sınırını aşıyor.';
  const kind = guessKind(file);
  if (!capabilities[kind]) {
    const label = kind === 'image' ? 'görsel' : kind === 'pdf' ? 'PDF' : 'metin dosyası';
    return capabilities.reason ?? `Bu hedef ${label} eki kabul etmiyor.`;
  }
  return null;
}
