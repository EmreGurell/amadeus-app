import { ApiError, apiJson } from "@/lib/api";
import type { GatewayMeta } from "@/lib/gateway-compat";

// The person's own notes (H4.4): the gateway's /v1/notes/*. One folder, the one the bots read; every write can be undone.

export interface Note { path: string; content: string; digest: string; modified_at: string }
export interface NoteHit { path: string; snippet: string }
export interface NoteLink { target: string; path: string }
export interface NoteLinks { links: NoteLink[]; backlinks: string[] }
export interface NoteLocation { folder: string; next: string; found: boolean; synced: boolean }
export interface NoteChange {
  id: string;
  at: string;
  action: "create" | "append" | "replace" | "delete";
  path: string;
  by: string;
  after?: string; // the digest of the note as the change left it
  undone?: boolean;
}

// An unknown gateway (old, not reached) does not have the notes.
export function notesAvailable(meta: GatewayMeta | null): boolean {
  return meta?.capabilities.includes("notes") === true;
}

const query = (path: string, params: Record<string, string>) => `${path}?${new URLSearchParams(params)}`;
const change = (method: string, path: string, body?: unknown) =>
  apiJson<{ change: NoteChange }>("gateway", method, path, body).then((answer) => answer.change);

export const readNote = (path: string) => apiJson<Note>("gateway", "GET", query("/v1/notes/file", { path }));
export const createNote = (path: string, content: string) => change("POST", "/v1/notes/file", { path, content });
export const saveNote = (path: string, content: string, digest: string) => change("PUT", "/v1/notes/file", { path, content, digest });
export const deleteNote = (path: string, digest: string) => change("DELETE", "/v1/notes/file", { path, digest });
export const undoNoteChange = (id: string) => change("POST", `/v1/notes/changes/${encodeURIComponent(id)}/undo`);
export const noteChanges = () =>
  apiJson<{ changes: NoteChange[] }>("gateway", "GET", "/v1/notes/changes?limit=100").then((answer) => answer.changes);
export const searchNotes = (q: string) =>
  apiJson<{ hits: NoteHit[] }>("gateway", "GET", query("/v1/notes/search", { q })).then((answer) => answer.hits);
export const noteLinks = (path: string) => apiJson<NoteLinks>("gateway", "GET", query("/v1/notes/links", { path }));
export const notesLocation = () => apiJson<NoteLocation>("gateway", "GET", "/v1/notes/location");
export const saveNotesLocation = (folder: string) => apiJson<NoteLocation>("gateway", "PUT", "/v1/notes/location", { folder });

// The gateway's refusals carry one plain sentence for the person in {"error": "..."}.
export function noteErrorText(error: unknown, fallback: string): string {
  if (!(error instanceof ApiError) || error.status < 400 || error.status >= 500) return fallback;
  try {
    const message = (JSON.parse(error.body) as { error?: unknown }).error;
    return typeof message === "string" && message.trim() ? message.trim() : fallback;
  } catch { return fallback; }
}

// The note is not as it was read: another text by now, or gone.
export const isNoteConflict = (error: unknown) => error instanceof ApiError && (error.status === 409 || error.status === 404);

export { NOTE_LINK_PREFIX, noteFolder, noteMarkdown, noteTitle } from "@amadeus/chat-core/notes";

// The path of a new note called name in folder; null for a name that cannot be a file's.
export function newNotePath(folder: string, name: string): string | null {
  const title = name.trim().replace(/\.md$/i, "").trim();
  if (!title || title.startsWith(".") || /[/\\:\u0000-\u001f]/.test(title) || title.length > 120) return null;
  return folder ? `${folder}/${title}.md` : `${title}.md`;
}

// What was being typed when the app went away, with the digest of the text it was begun on.
const DRAFT_KEY = "amadeus.notes.draft";
export interface NoteDraft { path: string; content: string; digest: string }

export function readNoteDraft(path?: string): NoteDraft | null {
  try {
    const draft = JSON.parse(localStorage.getItem(DRAFT_KEY) ?? "null") as NoteDraft | null;
    return draft && typeof draft.path === "string" && (path === undefined || draft.path === path) && typeof draft.content === "string" && typeof draft.digest === "string" ? draft : null;
  } catch { return null; }
}

export function keepNoteDraft(draft: NoteDraft): void {
  try { localStorage.setItem(DRAFT_KEY, JSON.stringify(draft)); } catch { /* full or closed: the open editor still has it */ }
}

export function forgetNoteDraft(path: string): void {
  if (readNoteDraft(path)) localStorage.removeItem(DRAFT_KEY);
}
