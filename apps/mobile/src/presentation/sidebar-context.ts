import { createContext, useContext } from 'react';

export interface SidebarActions {
  // Reloads the drawer's chat and project lists (after a project is created, renamed or deleted).
  refresh: () => void;
}

export const SidebarContext = createContext<SidebarActions>({ refresh: () => {} });

export function useSidebarActions(): SidebarActions {
  return useContext(SidebarContext);
}
