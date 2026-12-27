// Pure view logic for the read-only sub-agent and room screens (mirrors the desktop's subagents-view.tsx labels).
import { subagentDelivery, type TranscriptItem } from '@amadeus/chat-core';
import type { RoomMessage, RoomSummary, Subagent, SubagentEvent } from '../domain/subagents.ts';
import { toChatRows, type ChatRow } from './chat-view-model.ts';

export type StatusTone = 'running' | 'done' | 'error' | 'muted';

export function subagentStatus(subagent: Subagent): { label: string; tone: StatusTone } {
  const working = subagent.state === 'working';
  if (working && subagent.awaitingApproval) return { label: 'Onay bekliyor', tone: 'running' };
  if (working && !subagent.activeTurnId && subagent.queuedTurnId) return { label: 'Başlıyor…', tone: 'running' };
  if (working) return { label: 'Çalışıyor', tone: 'running' };
  if (subagent.state === 'failed') return { label: 'Başarısız', tone: 'error' };
  if (subagent.state === 'left') return { label: 'Ayrıldı', tone: 'muted' };
  return { label: 'Bitti', tone: 'done' };
}

// "Durdur" is offered only for a working sub-agent (running, queued or waiting for approval) whose room is known.
export function canStop(subagent: Subagent, roomId: string | null): boolean {
  return roomId !== null && subagent.state === 'working';
}

export function formatElapsed(from: string | null, now: number): string {
  const start = from ? Date.parse(from) : Number.NaN;
  if (Number.isNaN(start)) return '—';
  const seconds = Math.max(0, Math.floor((now - start) / 1000));
  if (seconds < 60) return `${seconds} sn`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} dk ${String(seconds % 60).padStart(2, '0')} sn`;
  return `${Math.floor(minutes / 60)} sa ${String(minutes % 60).padStart(2, '0')} dk`;
}

export function formatRelative(at: string | null, now: number): string {
  const time = at ? Date.parse(at) : Number.NaN;
  if (Number.isNaN(time)) return '—';
  const minutes = Math.floor(Math.max(0, now - time) / 60_000);
  if (minutes < 1) return 'az önce';
  if (minutes < 60) return `${minutes} dk önce`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} sa önce`;
  return `${Math.floor(hours / 24)} g önce`;
}

// Running: how long this turn has been going. Otherwise: how long ago it last did anything.
export function subagentTime(subagent: Subagent, now: number): string {
  if (subagent.state === 'working') return subagent.activeTurnId ? formatElapsed(subagent.turnStartedAt, now) : '—';
  return formatRelative(subagent.leftAt ?? subagent.lastActivityAt, now);
}

// The first line of the task is the row title; an empty task falls back to the agent's name.
export function displayTask(task: string, fallback: string): string {
  const line = task.trim().split('\n', 1)[0]?.trim() ?? '';
  if (line === '') return fallback;
  return line.length > 120 ? `${line.slice(0, 119).trimEnd()}…` : line;
}

export function splitSubagents(subagents: Subagent[]): { active: Subagent[]; finished: Subagent[] } {
  const active: Subagent[] = [];
  const finished: Subagent[] = [];
  for (const subagent of subagents) (subagent.state === 'working' ? active : finished).push(subagent);
  return { active, finished };
}

// Finished (left) project-search workers are counted, not listed: they would crowd out the real sub-agents. A running
// or failed search stays in the list (the first can be stopped, the second says what went wrong).
export function foldFinishedSearches(subagents: Subagent[], isSearchWorker: (agentId: string) => boolean): { rest: Subagent[]; folded: number } {
  const rest = subagents.filter((subagent) => !(subagent.state === 'left' && isSearchWorker(subagent.agentId)));
  return { rest, folded: subagents.length - rest.length };
}

export function foldedSearchesLabel(count: number): string { return `${count} arama`; }

export type SubagentLineKind = 'task' | 'text' | 'tool' | 'approval' | 'delivery' | 'note' | 'error' | 'done';

export interface SubagentLine {
  key: string;
  kind: SubagentLineKind;
  text: string;
  // Tools: finished flag and failure flag; approvals: the decision once made.
  completed?: boolean;
  failed?: boolean;
  // Deliveries: the main chat's row of the same notice, files or page.
  row?: ChatRow;
}

function str(value: unknown): string { return typeof value === 'string' ? value : ''; }

function clip(text: string, limit: number): string {
  const trimmed = text.trim();
  return trimmed.length <= limit ? trimmed : `${trimmed.slice(0, limit - 1).trimEnd()}…`;
}

// One short line about a tool call's input, for a transcript that is read on a phone.
export function toolSummary(input: unknown): string {
  if (input === null || typeof input !== 'object' || Array.isArray(input)) return '';
  const record = input as Record<string, unknown>;
  for (const key of ['command', 'file_path', 'path', 'pattern', 'query', 'url', 'description', 'message']) {
    const value = str(record[key]);
    if (value !== '') return clip(value.split('\n', 1)[0] ?? '', 120);
  }
  return '';
}

const APPROVAL_DECISIONS: Record<string, string> = {
  once: 'Bir kez onaylandı', session: 'Oturum için onaylandı', always: 'Her zaman onaylandı', deny: 'Reddedildi',
};

// A sub-agent's journal as a short, read-only transcript: the task, what it said, which tools it ran and how
// they ended, approvals and the turn's outcome. Tool results are not shown, only whether the call succeeded.
export function eventsToLines(events: SubagentEvent[]): SubagentLine[] {
  const lines: SubagentLine[] = [];
  const toolIndex = new Map<string, number>();
  const approvalIndex = new Map<string, number>();
  const deliveries: TranscriptItem[] = [];
  for (const event of [...events].sort((a, b) => a.seq - b.seq)) {
    const key = String(event.seq);
    const payload = event.payload;
    switch (event.type) {
      case 'user.message': {
        const text = str(payload.content) || str(payload.text);
        if (text.trim() !== '') lines.push({ key, kind: 'task', text: clip(text, 600) });
        break;
      }
      case 'assistant.message': {
        const text = str(payload.content) || str(payload.text);
        if (text.trim() !== '') lines.push({ key, kind: 'text', text: text.trim() });
        break;
      }
      case 'tool.called': {
        const tool = str(payload.tool) || 'Tool';
        const summary = toolSummary(payload.input);
        const index = lines.push({ key, kind: 'tool', text: summary ? `${tool} · ${summary}` : tool, completed: false }) - 1;
        const id = str(payload.call_id) || event.itemId || '';
        if (id) toolIndex.set(id, index);
        break;
      }
      case 'tool.completed': {
        const id = str(payload.call_id) || event.itemId || '';
        const index = toolIndex.get(id);
        const current = index === undefined ? undefined : lines[index];
        if (index !== undefined && current) lines[index] = { ...current, completed: true, failed: payload.is_error === true };
        break;
      }
      case 'approval.asked': {
        const tool = str(payload.tool);
        const summary = str(payload.summary) || toolSummary(payload.input);
        const text = [tool, summary].filter((part) => part !== '').join(' · ') || 'İzin istendi';
        const index = lines.push({ key, kind: 'approval', text: clip(text, 160) }) - 1;
        const id = str(payload.approval_id) || event.itemId || '';
        if (id) approvalIndex.set(id, index);
        break;
      }
      case 'approval.decided': {
        const id = event.itemId || str(payload.approval_id);
        const index = approvalIndex.get(id);
        const current = index === undefined ? undefined : lines[index];
        if (index !== undefined && current) {
          lines[index] = { ...current, completed: true, failed: payload.decision === 'deny', text: `${current.text} — ${APPROVAL_DECISIONS[str(payload.decision)] ?? 'İptal edildi'}` };
        }
        break;
      }
      case 'turn.interrupted': lines.push({ key, kind: 'note', text: 'Durduruldu' }); break;
      case 'turn.waiting': lines.push({ key, kind: 'note', text: 'Hesap bekleniyor' }); break;
      case 'turn.failed': lines.push({ key, kind: 'error', text: str(payload.message) || 'Tur başarısız oldu' }); break;
      case 'turn.completed': lines.push({ key, kind: 'done', text: 'Tur bitti' }); break;
      // What it handed to the person (H7.3e-1); a damaged one, or one that is there already, is none.
      case 'user_notice':
      case 'user_file':
      case 'user_artifact': {
        const item = subagentDelivery(event, key, deliveries);
        if (!item) break;
        deliveries.push(item);
        const [row] = toChatRows([item], false);
        if (row) lines.push({ key, kind: 'delivery', text: '', row });
        break;
      }
      default: break;
    }
  }
  return lines;
}

export function roomTitle(room: RoomSummary, nameOf: (agentId: string) => string): string {
  if (room.title.trim() !== '') return room.title.trim();
  const names = room.participants.map((p) => nameOf(p.agentId));
  return names.length > 0 ? names.join(', ') : 'Oda';
}

export function roomStatusLabel(room: RoomSummary): string {
  return room.status === 'closed' ? 'Kapalı' : room.participants.some((p) => p.running) ? 'Konuşuyor' : 'Açık';
}

// Rooms the person sees: group chats only (sub-agent rooms belong to a chat and show under its sub-agents),
// the most recently active first.
export function groupRooms(rooms: RoomSummary[]): RoomSummary[] {
  const stamp = (room: RoomSummary): number => Date.parse(room.lastMessageAt ?? room.createdAt) || 0;
  return rooms.filter((room) => room.kind === 'group').sort((a, b) => stamp(b) - stamp(a));
}

export type RoomRow =
  | { kind: 'message'; key: string; agentId: string; text: string; mentions: string[]; at: string }
  | { kind: 'note'; key: string; text: string; at: string };

// A result is the sub-agent's final answer (plain text with JSON); it is shown as a message, not dropped.
// An invite carries the task given to the invitee, so it reads as a message; leaves and the close mark are quiet notes.
export function roomRows(messages: RoomMessage[], nameOf: (agentId: string) => string): RoomRow[] {
  const rows: RoomRow[] = [];
  for (const message of [...messages].sort((a, b) => a.seq - b.seq)) {
    const key = String(message.seq);
    const name = nameOf(message.agentId);
    switch (message.type) {
      case 'message':
      case 'result':
      case 'invite': rows.push({ kind: 'message', key, agentId: message.agentId, text: message.content, mentions: message.mentions, at: message.createdAt }); break;
      case 'leave': rows.push({ kind: 'note', key, text: `${name} odadan ayrıldı`, at: message.createdAt }); break;
      case 'room_closed': rows.push({ kind: 'note', key, text: 'Oda kapatıldı', at: message.createdAt }); break;
      default: break;
    }
  }
  return rows;
}

export function initialOf(name: string): string {
  return (name.trim().charAt(0) || '?').toUpperCase();
}
