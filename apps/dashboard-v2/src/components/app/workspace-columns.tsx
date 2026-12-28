import { createContext, useCallback, useContext, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { AnimatePresence, motion } from "motion/react";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { createPortal } from "react-dom";
import { TerminalPanel, TERMINAL_MIN_WIDTH, type TerminalPanelProps } from "./terminal-panel";

export const RIGHT_PANEL_BREAKPOINT = 1040;
// 400px content plus the shared 16px side padding.
const CHAT_MIN_WIDTH = 432;
const ColumnsContext = createContext<{
  availableWidth: number;
  reservedInfoWidth: number;
  target: HTMLDivElement | null;
  setInfoWidth: (width: number) => void;
} | null>(null);

// The right web panel's place for the bot's browser page (H9.1c). A chat (owner) asks for the tab and draws into target;
// one tab, the last asker's.
export interface SideBrowser {
  owner: string | null; target: HTMLDivElement | null; shown: boolean;
  show: (owner: string) => void; hide: (owner: string) => void;
}
const SideBrowserContext = createContext<SideBrowser | null>(null);
// null: this window has no such panel.
export const useSideBrowser = () => useContext(SideBrowserContext);

export function useWorkspaceWidth() {
  return useContext(ColumnsContext)?.availableWidth;
}

export function useWorkspaceInfoGutter() {
  return useContext(ColumnsContext)?.reservedInfoWidth ?? 0;
}

export function WorkspaceColumns({ children, titleBar, titleBarControls, titleBarHeight = 44, ...terminal }:
  Omit<TerminalPanelProps, "maxWidth" | "titleTarget" | "onWidthChange" | "browserView" | "onBrowserViewClose" | "browserViewTarget" | "onBrowserViewShown" | "onBrowserViewGone"> & {
    children: ReactNode; titleBar?: ReactNode; titleBarControls?: ReactNode;
  }) {
  const row = useRef<HTMLDivElement>(null);
  const [titleTarget, setTitleTarget] = useState<HTMLDivElement | null>(null);
  const [terminalWidth, setTerminalWidth] = useState(480);
  const [width, setWidth] = useState(0);
  const [infoWidth, setInfoWidth] = useState(0);
  const [target, setTarget] = useState<HTMLDivElement | null>(null);
  const [view, setView] = useState<{ owner: string; count: number } | null>(null);
  const [viewTarget, setViewTarget] = useState<HTMLDivElement | null>(null);
  const [viewShown, setViewShown] = useState(false);
  const panel = useRef({ open: terminal.open, change: terminal.onOpenChange, forView: false });
  panel.current.open = terminal.open;
  panel.current.change = terminal.onOpenChange;
  const show = useCallback((owner: string) => {
    if (!panel.current.open) { panel.current.forView = true; panel.current.change(true); }
    setView((previous) => ({ owner, count: (previous?.count ?? 0) + 1 }));
  }, []);
  const hide = useCallback((owner: string) => setView((previous) => previous?.owner === owner ? null : previous), []);
  const closeView = useCallback(() => setView(null), []);
  // The panel that was opened for the page goes with it, unless something else was opened there meanwhile.
  const viewGone = useCallback((tabsLeft: number) => {
    if (panel.current.forView && tabsLeft === 0) panel.current.change(false);
    panel.current.forView = false;
  }, []);
  const side = useMemo<SideBrowser>(() => ({ owner: view?.owner ?? null, target: viewTarget, shown: viewShown, show, hide }),
    [view?.owner, viewTarget, viewShown, show, hide]);
  useLayoutEffect(() => {
    const element = row.current;
    if (!element) return;
    const update = () => setWidth(element.getBoundingClientRect().width);
    const observer = new ResizeObserver(update);
    observer.observe(element);
    update();
    return () => observer.disconnect();
  }, []);
  return <SideBrowserContext.Provider value={side}><ColumnsContext.Provider value={{ availableWidth: width - (terminal.open ? terminalWidth : 0), reservedInfoWidth: infoWidth, target, setInfoWidth }}>
    <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
      <div data-tauri-drag-region="" className="relative flex shrink-0" style={{ height: titleBarHeight }}>
        {/* Beside an open right panel, the window's own buttons are over that. */}
        <div data-tauri-drag-region="" className="relative min-w-0 flex-1" style={terminal.open ? { "--window-controls-inset": "0px" } as CSSProperties : undefined}>{titleBar}</div>
        <div ref={setTitleTarget} hidden={!terminal.open} data-tauri-drag-region=""
          className={`min-w-0 shrink-0 content-center border-b border-border bg-[var(--workspace-background)] pl-[10px] pr-[calc(96px+var(--window-controls-inset,0px))]`}
          style={{ width: terminalWidth }} />
        <div className="absolute top-1/2 right-[calc(20px+var(--window-controls-inset,0px))] flex -translate-y-1/2 items-center gap-2">{titleBarControls}</div>
      </div>
      <div ref={row} className="flex min-h-0 min-w-0 flex-1 flex-row">
        <div className="relative flex min-h-0 min-w-0 flex-1 flex-col" data-workspace-chat-column="">{children}<div ref={setTarget} className="pointer-events-none absolute inset-0 z-10 flex justify-end" data-workspace-info-overlay="" /></div>
        <TerminalPanel {...terminal} titleTarget={titleTarget} onWidthChange={setTerminalWidth} titleBarHeight={titleBarHeight} maxWidth={Math.max(TERMINAL_MIN_WIDTH,
          width - CHAT_MIN_WIDTH)} browserView={view?.count ?? null} onBrowserViewClose={closeView} browserViewTarget={setViewTarget}
          onBrowserViewShown={setViewShown} onBrowserViewGone={viewGone} />
      </div>
    </div>
  </ColumnsContext.Provider></SideBrowserContext.Provider>;
}

export function WorkspaceRightPanel({ expanded, open = true, children }: { expanded: boolean; open?: boolean; children: ReactNode }) {
  const columns = useContext(ColumnsContext);
  const reduced = useReducedAppMotion();
  const setInfoWidth = columns?.setInfoWidth;
  const availableWidth = columns?.availableWidth ?? RIGHT_PANEL_BREAKPOINT;
  const visible = open && availableWidth >= RIGHT_PANEL_BREAKPOINT;
  const gutter = Math.max(0, Math.min((expanded ? 420 : 296) + 20, availableWidth - CHAT_MIN_WIDTH));
  useLayoutEffect(() => {
    setInfoWidth?.(visible ? gutter : 0);
    return () => setInfoWidth?.(0);
  }, [visible, gutter, setInfoWidth]);
  const panel = <AnimatePresence initial={false}>{visible && <motion.div key="workspace-info" data-workspace-right-panel=""
    initial={reduced ? false : { opacity: 0, x: 12 }} animate={{ opacity: 1, x: 0 }}
    exit={{ opacity: 0, x: reduced ? 0 : 12 }} transition={{ duration: reduced ? 0 : .18 }}
    className="pointer-events-auto mr-5 mt-[26px] shrink-0 self-start" style={{ width: Math.max(0, gutter - 20) }}>
    {children}
  </motion.div>}</AnimatePresence>;
  if (!columns) return panel;
  return columns.target ? createPortal(panel, columns.target) : null;
}

export function WorkspacePane({ focused, children }: { focused: boolean; children: ReactNode }) {
  const outer = useContext(ColumnsContext);
  const ref = useRef<HTMLDivElement>(null);
  const [target, setTarget] = useState<HTMLDivElement | null>(null);
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const node = ref.current;
    if (!node) return;
    const update = () => setWidth(node.getBoundingClientRect().width);
    const observer = new ResizeObserver(update); observer.observe(node); update();
    return () => observer.disconnect();
  }, []);
  const content = <div ref={ref} data-workspace-pane="" className="relative flex min-h-0 min-w-0 flex-1 flex-col">{children}
    <div ref={setTarget} data-workspace-info-overlay="" className="pointer-events-none absolute inset-0 z-10 flex justify-end" />
  </div>;
  if (!outer) return content;
  return <ColumnsContext.Provider value={{ ...outer,
    availableWidth: width, target,
    reservedInfoWidth: focused ? outer.reservedInfoWidth : 0,
    setInfoWidth: focused ? outer.setInfoWidth : () => {},
  }}>{content}</ColumnsContext.Provider>;
}
