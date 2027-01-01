import { NOTE_LINK_PREFIX, noteMarkdown } from '@amadeus/chat-core/notes';
import type { ChatProject, MemoryFile, NoteLink } from '../domain/entities.ts';

// What a failed read says. 403 / 404: this server does not let the phone read (an older one, or the way to its gateway
// is off); 503: it has no notes folder. Everything else may work on the next try.
export function readFailure(error: unknown, what: 'notlar' | 'bellek'): string {
  const status = (error as { status?: unknown } | null)?.status;
  if (status === 403 || status === 404) return what === 'notlar' ? 'Bu sunucuda notlar telefona açık değil' : 'Bu sunucuda bellek telefona açık değil';
  if (status === 503 && what === 'notlar') return 'Not klasörü bulunamadı';
  return what === 'notlar' ? 'Notlar yüklenemedi' : 'Bellek yüklenemedi';
}

// Laying out a very long text would freeze the phone; its beginning is shown.
export const NOTE_SHOWN_MAX = 60_000;

export function shownNote(content: string): { markdown: string; cut: boolean } {
  const cut = content.length > NOTE_SHOWN_MAX;
  const kept = cut ? content.slice(0, Math.max(content.lastIndexOf('\n', NOTE_SHOWN_MAX), NOTE_SHOWN_MAX / 2)) : content;
  return { markdown: noteMarkdown(kept), cut };
}

// The note a tapped [[link]] names: null for an ordinary link, '' for a note that is not there.
export function linkedNote(url: string, links: NoteLink[]): string | null {
  if (!url.startsWith(NOTE_LINK_PREFIX)) return null;
  let target: string;
  try { target = decodeURIComponent(url.slice(NOTE_LINK_PREFIX.length)); } catch { return ''; }
  return links.find((link) => link.target === target)?.path ?? '';
}

export function memoryTitle(file: MemoryFile, projects: Pick<ChatProject, 'id' | 'name'>[]): string {
  if (file.file === 'ARCHIVE') return `${memoryTitle({ ...file, file: 'MEMORY' }, projects)} · uzun süreli`;
  if (file.layer === 'shared') return file.file === 'USER' ? 'Senin hakkında' : 'Bütün botlar';
  if (file.layer === 'agent') return file.name || file.id;
  return projects.find((project) => String(project.id) === file.id)?.name ?? `Proje ${file.id}`;
}
