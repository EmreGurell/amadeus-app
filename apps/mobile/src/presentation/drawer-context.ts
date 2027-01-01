import { createContext, useContext } from 'react';

export interface DrawerControls {
  open: () => void;
  close: () => void;
  // The sidebar covers the screen: what moves behind it can rest.
  isOpen: boolean;
}

export const DrawerContext = createContext<DrawerControls>({ open: () => {}, close: () => {}, isOpen: false });

export function useDrawer(): DrawerControls {
  return useContext(DrawerContext);
}
