import type { AttachmentCapabilities, AttachmentMetadata } from "./attachment-state.mjs";
import type { TranscriptItem } from "./transcript";

export const MAX_CONTEXT_CHARS: number;
export function contextTruncation(previousItems: TranscriptItem[]): { truncated: boolean; kept: number; total: number };
export function contextPrompt(prompt: string, previousItems: TranscriptItem[], attachmentNotes?: string[]): string;
export function contextAttachmentCandidates(
  previousItems: TranscriptItem[], currentAttachments?: AttachmentMetadata[],
): AttachmentMetadata[];
export function checkContextAttachmentAvailability(
  previousAttachments: AttachmentMetadata[], currentAttachments: AttachmentMetadata[], options: {
    checkAttachment: (id: string) => Promise<{ status: number; message?: string | null }>;
    ollama?: boolean;
    capabilities?: AttachmentCapabilities | null;
    onUnknown?: (attachment: AttachmentMetadata, error: unknown) => void;
    signal?: AbortSignal;
  },
): Promise<Map<string, "available" | "missing" | "unknown">>;
export function waitForChatPreflight<T>(
  promise: Promise<T>, signal?: AbortSignal, cancel?: () => Promise<void> | void,
): Promise<T>;
export function planContextAttachments(
  currentAttachments: AttachmentMetadata[], previousAttachments: AttachmentMetadata[], options?: {
    availability?: ReadonlyMap<string, "available" | "missing" | "unknown">;
    capabilities?: AttachmentCapabilities | null;
    ollama?: boolean;
  },
): { ids: string[]; notes: string[] };
