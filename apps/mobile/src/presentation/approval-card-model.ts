import { approvalDecision } from '../application/chat-activity.ts';
import {
  approvalPartRows, approvalSummaryWithoutParts, filesystemPermission, permissionLabel, visibleText,
  type ApprovalDecision, type ApprovalPartRow, type TranscriptItem,
} from '@amadeus/chat-core';

// What an approval card shows, derived from the transcript item, as the desktop card does (message-parts.tsx).
export interface ApprovalCardModel {
  approvalId: string;
  title: string;
  // The command, path or folder the agent wants; the one line worth reading before answering.
  target: string;
  description: string | null;
  // Full tool input, behind "Ayrıntılar".
  details: string | null;
  onceOnlyNote: boolean;
  // What "Her zaman izin ver" would cover; null when the gateway does not offer it.
  always: { note: string | null } | null;
  // A Bash chain's commands with their state (K2); empty for everything else.
  parts: ApprovalPartRow[];
  // Why the chain can only be approved once, when the gateway said so.
  alwaysUnavailableReason: string | null;
  decision: ApprovalDecision | null;
  decisionText: string | null;
  accepted: boolean;
  error: string | null;
}

const TARGET_FIELDS = ['command', 'file_path', 'path', 'query', 'pattern', 'url'];

function asRecord(value: unknown): Record<string, unknown> | null {
  return typeof value === 'object' && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

function primaryArgument(input: unknown): string | undefined {
  const record = asRecord(input);
  if (record) for (const field of TARGET_FIELDS) if (typeof record[field] === 'string') return record[field];
  if (Array.isArray(input)) {
    const first = asRecord(input.find((entry) => asRecord(entry)?.path));
    if (first && typeof first.path === 'string') return `${first.path}${typeof first.kind === 'string' ? ` · ${first.kind}` : ''}`;
  }
  return undefined;
}

function title(risk: string | undefined, tool: string | undefined): string {
  if (tool === 'fs_access') return 'Klasör erişimi';
  if (risk === 'exec') return 'Komut çalıştırmak için izin gerekiyor';
  if (risk === 'write') return 'Dosya yazmak için izin gerekiyor';
  return 'İzin gerekiyor';
}

// Tool input as readable text: JSON, but "\n" and "\r" inside strings become real line breaks so a
// multi-line command or file body reads as written.
function inputText(input: unknown): string | null {
  if (input == null) return null;
  if (typeof input === 'string') return input || null;
  let json: string;
  try { json = JSON.stringify(input, null, 2) ?? String(input); } catch { json = String(input); }
  let output = '';
  let inString = false;
  let escaped = false;
  for (let index = 0; index < json.length; index += 1) {
    const character = json[index]!;
    if (inString && !escaped && character === '\\') {
      const next = json[index + 1];
      if (next === 'n' || next === 'r') {
        output += next === 'n' ? '\n' : '\r';
        index += 1;
      } else {
        output += character;
        escaped = true;
      }
      continue;
    }
    output += character;
    if (inString) {
      if (escaped) escaped = false;
      else if (character === '"') inString = false;
    } else if (character === '"') {
      inString = true;
    }
  }
  return output || null;
}

const ACCEPTED: ReadonlySet<ApprovalDecision> = new Set(['auto', 'once', 'session', 'always']);

function decisionText(decision: ApprovalDecision): string {
  switch (decision) {
    case 'once': return 'izin verildi · bu seferlik';
    case 'session': return 'izin verildi · bu oturum için';
    case 'always': return 'izin verildi · her zaman';
    case 'deny': return 'reddedildi';
    case 'auto': return 'otomatik onaylandı';
    case 'canceled': return 'iptal edildi';
    // A question's ends; its own card shows them (question-card-model.ts).
    case 'answered': return 'yanıtlandı';
    case 'dismissed': return 'yanıtlanmadan kapatıldı';
    // A plugin install request's (plugin-install-card-model.ts).
    case 'installed': return 'kuruldu';
  }
}

// A mail is approved one by one (desktop lib/mail-approval.ts).
const isMail = (tool: string | undefined): boolean => /_gmail_(?:send_reply|send_new|trash_senders|untrash)$/.test(tool ?? '');

function alwaysNote(item: TranscriptItem): string | null {
  // A chain keeps only the parts that wait for approval, so listing every signature would be wrong.
  if (item.parts) return 'Her zaman izin ver yalnız onay bekleyen parçaları kaydeder.';
  return item.signatures?.length ? `Her zaman izin ver şunu kapsar: ${item.signatures.map(permissionLabel).join(', ')}` : null;
}

export function approvalCardModel(item: TranscriptItem): ApprovalCardModel | null {
  if (item.kind !== 'approval' || !item.approvalId) return null;
  const folder = item.tool === 'fs_access' ? filesystemPermission(item.signatures?.[0] ?? '') : null;
  const argument = primaryArgument(item.input);
  const target = folder?.root
    ?? argument
    ?? (typeof item.input === 'string' && item.input.trim() ? item.input : null)
    ?? (item.summary || item.tool || '');
  const summary = approvalSummaryWithoutParts(item)?.trim();
  const description = folder ? `${folder.access} erişimi` : summary && target && summary !== target ? summary : null;
  const decision = approvalDecision(item);
  return {
    approvalId: item.approvalId, title: title(item.risk, item.tool), target, description,
    details: inputText(item.input), onceOnlyNote: item.onceOnly === true,
    always: item.onceOnly === false && !isMail(item.tool) ? { note: alwaysNote(item) } : null,
    parts: approvalPartRows(item),
    alwaysUnavailableReason: item.alwaysUnavailableReason ? visibleText(item.alwaysUnavailableReason) : null,
    decision, decisionText: decision ? decisionText(decision) : null,
    accepted: decision !== null && ACCEPTED.has(decision), error: item.approvalError ?? null,
  };
}
