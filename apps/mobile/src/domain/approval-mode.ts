import type { ApprovalMode } from './entities.ts';

// From the most careful to the freest. Words as on the desktop (permission-preset-picker.tsx).
export const APPROVAL_MODES: readonly { id: ApprovalMode; label: string; detail: string }[] = [
  { id: 'ask', label: 'Her seferinde sor', detail: 'Yazma, komut ve klasör dışı erişimlerde sorar.' },
  { id: 'auto_risky', label: 'Benim için onayla', detail: 'Sıradan işleri sormadan yapar, riskli olanları sorar.' },
  { id: 'full_auto', label: 'Tam otomatik', detail: 'Engelli komutlar dışında her şeyi sormadan yapar. Konuşmaya çağrılan yardımcı botlara da geçer.' },
];

const rank = (mode: ApprovalMode): number => APPROVAL_MODES.findIndex((entry) => entry.id === mode);

/** A mode as the other side wrote it; anything else is no choice. */
export const parseApprovalMode = (value: unknown): ApprovalMode | null => APPROVAL_MODES.find((entry) => entry.id === value)?.id ?? null;
export const approvalModeLabel = (mode: ApprovalMode): string => APPROVAL_MODES[rank(mode)]!.label;
/** Whether the bot may do more without asking than before. */
export const widensApproval = (from: ApprovalMode, to: ApprovalMode): boolean => rank(to) > rank(from);
