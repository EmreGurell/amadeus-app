import { Activity, createContext, useContext, type ReactNode } from "react";

const SessionVisible = createContext(true);

export function useSessionVisible() { return useContext(SessionVisible); }

// A temporary lock must not tear down draft/upload effects. A real unmount still does.
export function SessionContent({ visible, children }: { visible: boolean; children: ReactNode }) {
  return <SessionVisible.Provider value={visible}>
    <div data-session-content hidden={!visible} inert={!visible} style={{ display: visible ? "contents" : "none" }}>
      {children}
    </div>
  </SessionVisible.Provider>;
}

// Portals escape the hidden DOM container. Suspend only their contents so modal
// focus traps and pointer locks are released while the login form is visible.
export function SessionPortal({ children }: { children: ReactNode }) {
  const visible = useContext(SessionVisible);
  return <Activity mode={visible ? "visible" : "hidden"}>{children}</Activity>;
}
