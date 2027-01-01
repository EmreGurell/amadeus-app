import type { ChatProjectSummary, ChatSessionSummary } from '../domain/entities.ts';
import { appChatId, type Place } from '../domain/places.ts';
import { activityOf } from './chat-list-row-model.ts';

export interface SidebarProjectGroup {
  project: ChatProjectSummary;
  sessions: ChatSessionSummary[];
}

export interface SidebarGroups {
  projects: SidebarProjectGroup[];
  loose: ChatSessionSummary[];
}

// The last activity, newest first; the id settles equal times so the order is stable (matches the backend and desktop).
const newestFirst = (left: ChatSessionSummary, right: ChatSessionSummary) =>
  activityOf(right).localeCompare(activityOf(left)) || right.id - left.id;

// Ported from apps/dashboard-v2's sidebarReposForSessions; moves to chat-core
// in M1. Desktop drops a chat whose project no longer exists from the list;
// here it stays visible as a loose chat so nothing disappears from the drawer.
export function groupSidebar(sessions: ChatSessionSummary[], projects: ChatProjectSummary[]): SidebarGroups {
  const known = new Set(projects.map((project) => project.id));
  const sorted = [...sessions].sort(newestFirst);
  return {
    projects: projects.map((project) => ({ project, sessions: sorted.filter((session) => session.chatProjectId === project.id) })),
    loose: sorted.filter((session) => session.chatProjectId === null || !known.has(session.chatProjectId)),
  };
}

// The chats of both places in one list. Projects are the active place's; the other place's numbers mean other projects,
// so its chats stand loose.
export function chatsOfPlaces(active: Place, chats: Record<Place, ChatSessionSummary[]>): ChatSessionSummary[] {
  return (['server', 'mac'] as const).flatMap((place) => chats[place].map((chat) => ({
    ...chat, id: appChatId(place, chat.id), chatProjectId: place === active ? chat.chatProjectId : null,
  })));
}

// The drawer's search: chats whose title contains the query (Turkish-aware,
// case-insensitive). A project stays when its name matches (with all its
// chats) or when any of its chats matches (with just those).
export function filterSidebar(groups: SidebarGroups, query: string): SidebarGroups {
  const needle = query.trim().toLocaleLowerCase('tr-TR');
  if (needle === '') return groups;
  const matches = (text: string) => text.toLocaleLowerCase('tr-TR').includes(needle);
  return {
    projects: groups.projects.flatMap((group) => {
      if (matches(group.project.name)) return [group];
      const sessions = group.sessions.filter((session) => matches(session.title));
      return sessions.length > 0 ? [{ project: group.project, sessions }] : [];
    }),
    loose: groups.loose.filter((session) => matches(session.title)),
  };
}

// A search hit's snippet split around the matched text so the match can be emphasized.
// The backend counts in UTF-16 units of the snippet; out-of-range values fall back to no emphasis.
export function snippetParts(snippet: string, matchStart: number, matchLength: number): { before: string; match: string; after: string } {
  if (!Number.isInteger(matchStart) || !Number.isInteger(matchLength) || matchStart < 0 || matchLength <= 0 || matchStart + matchLength > snippet.length) {
    return { before: snippet, match: '', after: '' };
  }
  return { before: snippet.slice(0, matchStart), match: snippet.slice(matchStart, matchStart + matchLength), after: snippet.slice(matchStart + matchLength) };
}

/** A project's second line: "8 sohbet, 1 tanesi çalışıyor". */
export function projectLine(chats: number, counts: { working: number; awaitingApproval: number }): string {
  const now = counts.awaitingApproval > 0 ? `${counts.awaitingApproval} tanesi onay bekliyor` : counts.working > 0 ? `${counts.working} tanesi çalışıyor` : null;
  return [chats === 0 ? 'Henüz sohbet yok' : `${chats} sohbet`, now].filter(Boolean).join(', ');
}
