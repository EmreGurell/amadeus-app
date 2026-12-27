import { createContext, useContext } from 'react';

export interface DrawerControls {
  open: () => void;
  close: () => void;
}

export const DrawerContext = createContext<DrawerControls>({ open: () => {}, close: () => {} });

export function useDrawer(): DrawerControls {
  return useContext(DrawerContext);
}
