import { createContext, useContext } from 'react';
import type { ChatSearchHit, VaultSearchResult } from '../domain/entities.ts';
import type { SidebarStatus } from './hooks/use-sidebar-data.ts';
import type { SidebarGroups } from './sidebar-model.ts';

export interface SidebarActions {
  // Reloads the chat and project lists (after a project is created, renamed or deleted).
  refresh: () => void;
  // The lists the side menu, the projects page and the search page share.
  groups: SidebarGroups;
  status: SidebarStatus;
  createProject: () => void;
  // Server-side search over titles and message text.
  onSearch: (query: string, signal: AbortSignal) => Promise<ChatSearchHit[]>;
  // Notes, when the server can search them; the result is null when it cannot.
  onVaultSearch: (query: string, signal: AbortSignal) => Promise<VaultSearchResult | null>;
}

export const SidebarContext = createContext<SidebarActions>({
  refresh: () => {}, groups: { projects: [], loose: [] }, status: 'loading', createProject: () => {}, onSearch: async () => [], onVaultSearch: async () => null,
});

export function useSidebarActions(): SidebarActions {
  return useContext(SidebarContext);
}
