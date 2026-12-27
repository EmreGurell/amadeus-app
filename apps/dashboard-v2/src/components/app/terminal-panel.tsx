import { motion } from "motion/react";
import { useReducedAppMotion } from "@/hooks/use-reduced-app-motion";
import { reconcileNativeBrowsers } from "@/lib/native-browser";
import { withNativeOverlay } from "@/components/ui/native-overlay";
import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { ContextMenu } from "radix-ui";
import { Channel, invoke } from "@tauri-apps/api/core";
import { Terminal, type IDisposable } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { Bot, Copy, ClipboardPaste, Globe, Plus, Terminal as TerminalIcon, X } from "@/components/icons";
import { EMPTY_SECONDARY } from "@/components/app/empty-state";
import { PreviewPanel } from "@/components/app/preview-panel";
import { normalizePreviewUrl } from "@/lib/preview-url";
import "@xterm/xterm/css/xterm.css";
import { projectRunInput, type ProjectRunRequest, type ProjectRunState } from "@/lib/project-run";
import { t, tServer } from "@amadeus/chat-core/i18n";

export type WorkspaceTab = { id: number; kind: "terminal" | "browser"; title: string; initialUrl?: string };

export type TerminalPanelProps = {
  browserActive?: boolean;
  projectRunRequest?: ProjectRunRequest; onProjectRunStateChange?: (state: ProjectRunState) => void;
  cwd: string; open: boolean; onOpenChange: (open: boolean) => void;
  viewerKey?: string; maxWidth?: number;
  titleTarget?: HTMLDivElement | null; onWidthChange?: (width: number) => void; titleBarHeight?: number;
  // The bot's browser page as a tab of its own (H9.1c), drawn by the chat into browserViewTarget. browserView counts the
  // times it was asked for: each brings its tab to the front.
  browserView?: number | null; onBrowserViewClose?: () => void; browserViewTarget?: (node: HTMLDivElement | null) => void;
  onBrowserViewShown?: (shown: boolean) => void; onBrowserViewGone?: (tabsLeft: number) => void;
};
export const TERMINAL_MIN_WIDTH = 320;
const DEFAULT_WIDTH = 480;
const VIEW_TAB = -1; // the bot's page among the tabs, whose own ids count from 1
const VIEW_WIDTH = 760;
function widthKey(viewerKey: string) { return `amadeus.v2.terminalWidth:${encodeURIComponent(viewerKey)}`; }
function readWidth(viewerKey: string) {
  try {
    const value = Number(localStorage.getItem(widthKey(viewerKey)));
    return Number.isFinite(value) && value > 0 ? Math.max(TERMINAL_MIN_WIDTH, value) : DEFAULT_WIDTH;
  } catch { return DEFAULT_WIDTH; }
}
type TerminalEvent =
  | { kind: "data"; id: string; seq: number; bytes: number[] }
  | { kind: "exit"; id: string; code: number | null; signal: string | null };
type Session = {
  tab: WorkspaceTab; key: number; id?: string; terminal: Terminal; fit: FitAddon; element: HTMLDivElement;
  input?: IDisposable; writes: Promise<void>; disposed: boolean; exited: boolean; closing: boolean;
  size?: string; exitCode?: number | null; projectKey?: string;
};
const INPUT_RETRY_MS = 50;
const INPUT_WAIT_MS = 5000;

function appearance() {
  const style = getComputedStyle(document.documentElement);
  const token = (name: string, fallback: string) => style.getPropertyValue(name).trim() || fallback;
  return {
    fontFamily: token("--chat-font-family", "ui-monospace, SFMono-Regular, Menlo, monospace"),
    theme: {
      background: token("--workspace-background", "#16171a"), foreground: token("--foreground", "#f0f0f1"),
      cursor: token("--foreground", "#f0f0f1"), selectionBackground: token("--picker-selected", "#2a2b2f"),
      black: token("--workspace-background", "#16171a"), red: token("--error", "#ff5c5c"),
      green: token("--added", "#82c99c"), yellow: token("--warning", "#c9973f"),
      white: token("--foreground", "#f0f0f1"), brightBlack: token("--muted-foreground", "#96969a"),
    },
  };
}

function disposeSession(session: Session) {
  session.disposed = true;
  session.input?.dispose();
  session.terminal.dispose(); // Also disposes the fit addon and xterm's DOM listeners.
  session.element.remove();
}

// USER-ONLY: PTY input originates in this window's xterm/clipboard actions.
// No gateway, agent tool, or shared chat runtime is connected to these sessions.
const TerminalContextMenu = withNativeOverlay(ContextMenu.Root);

export function TerminalPanel({ cwd, open, projectRunRequest, onProjectRunStateChange, browserActive = true, viewerKey = "local", maxWidth = Infinity, titleTarget, onWidthChange, titleBarHeight = 44, browserView = null, onBrowserViewClose, browserViewTarget, onBrowserViewShown, onBrowserViewGone }: TerminalPanelProps) {
  const reducedMotion = useReducedAppMotion();
  const host = useRef<HTMLDivElement>(null);
  const handledRun = useRef<number | null>(null);
  const runState = useRef(onProjectRunStateChange);
  runState.current = onProjectRunStateChange;
  const sessions = useRef<Session[]>([]);
  const nextKey = useRef(0);
  const mounted = useRef(false);
  const opening = useRef(false);
  const openRef = useRef(open);
  openRef.current = open;
  const [tabs, setTabs] = useState<WorkspaceTab[]>([]);
  const tabsRef = useRef(tabs);
  tabsRef.current = tabs;
  const lastPreviewUrls = useRef(new Map<string, string>());
  const [active, setActive] = useState<number | null>(null);
  const activeRef = useRef(active);
  activeRef.current = active;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [preference, setPreference] = useState(() => ({ viewerKey, width: readWidth(viewerKey) }));
  const [windowWidth, setWindowWidth] = useState(window.innerWidth);
  const [viewWidth, setViewWidth] = useState(VIEW_WIDTH);
  const viewActive = browserView !== null && active === VIEW_TAB;
  const ownWidth = preference.viewerKey === viewerKey ? preference.width : readWidth(viewerKey);
  const preferredWidth = viewActive ? viewWidth : ownWidth;
  const widthLimit = Math.max(TERMINAL_MIN_WIDTH, Math.min(windowWidth * 0.6, maxWidth));
  const minWidth = TERMINAL_MIN_WIDTH;
  const width = Math.max(minWidth, Math.min(widthLimit, preferredWidth));
  useLayoutEffect(() => { onWidthChange?.(width); }, [width, onWidthChange]);
  const drag = useRef<{ x: number; width: number } | null>(null);
  const resizeWidth = (value: number) => {
    const next = Math.max(minWidth, Math.min(widthLimit, value));
    if (viewActive) { setViewWidth(next); return; }
    setPreference({ viewerKey, width: next });
    try { localStorage.setItem(widthKey(viewerKey), String(next)); } catch { /* Keep in-memory resizing available. */ }
  };
  useEffect(() => {
    if (preference.viewerKey !== viewerKey) setPreference({ viewerKey, width: ownWidth });
  }, [viewerKey, ownWidth, preference.viewerKey]);
  useEffect(() => {
    const update = () => setWindowWidth(window.innerWidth);
    window.addEventListener("resize", update);
    return () => window.removeEventListener("resize", update);
  }, []);
  const report = (message: string) => { if (mounted.current) setError(message); };
  const refresh = () => {
    if (!mounted.current) return;
    setTabs((previous) => {
      const terminals = sessions.current.map((session) => session.tab);
      return [
        ...previous.filter((tab) => tab.kind === "browser" || terminals.some((item) => item.id === tab.id)),
        ...terminals.filter((tab) => !previous.some((item) => item.id === tab.id)),
      ];
    });
  };
  useEffect(() => { void reconcileNativeBrowsers().catch(() => {}); }, []);
  const probeTabs = useRef(new Set<number>());
  const remainingActive = (removed: number) => tabsRef.current.filter((tab) => tab.id !== removed).at(-1)?.id ?? (viewRef.current === null ? null : VIEW_TAB);
  const viewRef = useRef(browserView);
  viewRef.current = browserView;
  const viewWas = useRef<number | null>(null);
  useEffect(() => {
    const was = viewWas.current;
    viewWas.current = browserView;
    if (browserView !== null) setActive(VIEW_TAB);
    else if (was !== null) {
      setActive((key) => key === VIEW_TAB ? tabsRef.current.at(-1)?.id ?? null : key);
      onBrowserViewGone?.(tabsRef.current.length);
    }
  }, [browserView]); // eslint-disable-line react-hooks/exhaustive-deps
  const viewShown = open && browserActive && viewActive;
  useLayoutEffect(() => { onBrowserViewShown?.(viewShown); }, [viewShown, onBrowserViewShown]);
  function newPreview() {
    if (tabsRef.current.length >= 8) return;
    const key = ++nextKey.current;
    let initialUrl = lastPreviewUrls.current.get(viewerKey) ?? "";
    try { initialUrl = localStorage.getItem(`amadeus.v2.previewUrl:${encodeURIComponent(viewerKey)}`) ?? initialUrl; } catch { /* In-memory fallback. */ }
    initialUrl = normalizePreviewUrl(initialUrl) ?? "";
    setTabs((previous) => [...previous, { id: key, kind: "browser", title: initialUrl ? new URL(initialUrl).host : t("Önizleme"), initialUrl }]);
    setActive(key);
  }
  useEffect(() => {
    if (!import.meta.env.DEV || typeof __BROWSER_SPIKE_PROBE__ === "undefined" || !__BROWSER_SPIKE_PROBE__) return;
    const probe = (event: Event) => {
      const url = (event as CustomEvent<string>).detail;
      if (typeof url !== "string" || !normalizePreviewUrl(url) || tabsRef.current.length >= 8) return;
      const key = ++nextKey.current;
      probeTabs.current.add(key);
      setTabs(previous => [...previous, { id: key, kind: "browser", title: new URL(url).host, initialUrl: url }]);
      setActive(key);
    };
    window.addEventListener("browser-spike-open-preview", probe);
    return () => window.removeEventListener("browser-spike-open-preview", probe);
    // Only the native feature-gated bootstrap dispatches this dev-only event.
  }, []);
  function previewNavigated(id: number, url: string) {
    if (!probeTabs.current.has(id)) {
      lastPreviewUrls.current.set(viewerKey, url);
      try { localStorage.setItem(`amadeus.v2.previewUrl:${encodeURIComponent(viewerKey)}`, url); } catch { /* In-memory fallback. */ }
    }
    setTabs((previous) => previous.map((tab) => tab.id === id ? { ...tab, title: new URL(url).host } : tab));
  }
  function closePreview(id: number) {
    setTabs((previous) => previous.filter((tab) => tab.id !== id));
    if (activeRef.current === id) setActive(remainingActive(id));
  }

  function fitSession(session: Session) {
    if (session.disposed || !openRef.current || session.element.style.display === "none"
      || !host.current?.clientWidth || !host.current.clientHeight) return;
    const previousSize = `${session.terminal.cols}:${session.terminal.rows}`;
    session.fit.fit();
    const { cols, rows } = session.terminal;
    const size = `${cols}:${rows}`;
    if (!session.id || session.exited || (session.size === size && previousSize === size)) return;
    session.size = size;
    void invoke("terminal_resize", { id: session.id, cols, rows }).catch(() => {
      session.size = undefined;
      if (!session.disposed && !session.exited && !session.closing) report(t("Terminal boyutu güncellenemedi."));
    });
  }

  async function copy(session: Session) {
    const text = session.terminal.getSelection();
    if (!text) return;
    try { await navigator.clipboard.writeText(text); }
    catch { report(t("Seçim kopyalanamadı.")); }
  }
  async function paste(session: Session) {
    if (session.exited || session.closing) return;
    try {
      const text = await navigator.clipboard.readText();
      if (!session.disposed && !session.exited && !session.closing) {
        session.terminal.paste(text); // xterm handles bracketed paste; onData is the sole input path.
        session.terminal.focus();
      }
    } catch { report(t("Pano okunamadı.")); }
  }

  async function newTerminal(run?: ProjectRunRequest) {
    const requestedCwd = run?.cwd ?? cwd;
    if (run) {
      const existing = sessions.current.find((item) => item.projectKey === run.projectKey && !item.exited && !item.disposed);
      if (existing) {
        setActive(existing.key);
        existing.terminal.focus();
        runState.current?.({ projectKey: run.projectKey, status: existing.id ? "running" : "starting" });
        return;
      }
    }
    if (!host.current || opening.current || !requestedCwd) return;
    if (tabsRef.current.length >= 8) {
      if (run) runState.current?.({ projectKey: run.projectKey, status: "error", error: t("Yeni proje çalıştırmak için bir terminal sekmesini kapat.") });
      return;
    }
    opening.current = true;
    setBusy(true);
    setError(null);
    if (run) runState.current?.({ projectKey: run.projectKey, status: "starting" });
    const element = document.createElement("div");
    element.className = "absolute inset-0";
    element.role = "tabpanel";
    element.id = `terminal-output-${nextKey.current + 1}`;
    element.setAttribute("aria-labelledby", `terminal-tab-${nextKey.current + 1}`);
    host.current.append(element);
    const terminal = new Terminal({ ...appearance(), fontSize: 12.5, cursorBlink: true, scrollback: 5000 });
    const fit = new FitAddon();
    const key = ++nextKey.current;
    const session: Session = { key, tab: { id: key, kind: "terminal", title: run?.title ?? (requestedCwd.split(/[\\/]/).filter(Boolean).at(-1) || t("Terminal {key}", { key })) }, terminal, fit, element,
      writes: Promise.resolve(), disposed: false, exited: false, closing: false, projectKey: run?.projectKey };
    sessions.current.push(session);
    setActive(session.key);
    refresh();
    try {
      terminal.loadAddon(fit);
      terminal.open(element);
      fitSession(session);
      terminal.attachCustomKeyEventHandler((event) => {
        const mac = /Mac/.test(navigator.platform);
        const modifier = mac ? event.metaKey : event.ctrlKey && event.shiftKey;
        if (!modifier || event.altKey || !["c", "v"].includes(event.key.toLowerCase())) return true;
        if (event.type === "keydown") {
          event.preventDefault();
          if (event.key.toLowerCase() === "c") void copy(session); else void paste(session);
        }
        return false;
      });
      const onEvent = new Channel<TerminalEvent>();
      onEvent.onmessage = (event) => {
        if (session.disposed || (session.id && event.id !== session.id)) return;
        if (event.kind === "data") {
          // Preserve UTF-8 fragments across messages. ACK only when xterm's bounded parser consumes them.
          terminal.write(new Uint8Array(event.bytes), () => {
            if (session.disposed) return;
            void invoke("terminal_write", { id: event.id, data: "", ack: event.seq }).catch(() => {
              if (!session.exited && !session.closing) report(t("Terminal çıktısı onaylanamadı."));
            });
          });
        } else {
          session.exited = true;
          session.exitCode = event.code;
          if (session.projectKey) runState.current?.({ projectKey: session.projectKey, status: "exited" });
          terminal.options.disableStdin = true;
          refresh();
        }
      };
      const initialSize = `${terminal.cols}:${terminal.rows}`;
      session.id = await invoke<string>("terminal_open", { cwd: requestedCwd, cols: terminal.cols, rows: terminal.rows, onEvent });
      if (session.disposed) {
        await invoke("terminal_close", { id: session.id });
        return;
      }
      session.size = initialSize;
      session.input = terminal.onData((data) => {
        if (session.exited || session.closing || session.disposed) return;
        // Serialize input and split large pastes below the backend's 64 KiB message limit.
        session.writes = session.writes.then(async () => {
          let offset = 0;
          while (offset < data.length) {
            if (session.exited || session.closing || session.disposed) return;
            let end = Math.min(offset + 8192, data.length);
            if (end < data.length && /[\uD800-\uDBFF]/.test(data[end - 1])) end--;
            const chunk = data.slice(offset, end);
            const deadline = Date.now() + INPUT_WAIT_MS;
            while (true) {
              if (session.exited || session.closing || session.disposed) return;
              try {
                await invoke("terminal_write", { id: session.id, data: chunk });
                break;
              } catch (error) {
                // Only busy guarantees that the chunk was not accepted. Retrying
                // any other failure could duplicate input already sent to the PTY.
                if (error !== "terminal_input_busy" || Date.now() >= deadline) throw error;
                await new Promise((resolve) => setTimeout(resolve, INPUT_RETRY_MS));
              }
              if (Date.now() >= deadline) throw new Error("terminal_input_busy");
            }
            offset = end;
          }
        }).catch(() => {
          if (!session.exited && !session.closing && !session.disposed) report(t("Yapıştırma tamamlanamadı."));
        });
      });
      if (run) {
        await invoke("terminal_write", { id: session.id, data: projectRunInput(run.command) });
        if (!session.exited && !session.disposed) runState.current?.({ projectKey: run.projectKey, status: "running" });
      }
      fitSession(session);
      if (openRef.current && activeRef.current === session.key) terminal.focus();
    } catch (error) {
      if (!session.disposed) {
        disposeSession(session);
        if (session.id) void invoke("terminal_close", { id: session.id }).catch(() => {});
      }
      sessions.current = sessions.current.filter((item) => item !== session);
      if (mounted.current) setActive((key) => key === session.key ? remainingActive(session.key) : key);
      refresh();
      // The desktop says why in words of its own (terminal.rs).
      report(typeof error === "string" && error ? t("Terminal açılamadı: {reason}", { reason: tServer(error) })
        : t("Terminal açılamadı. Proje klasörünü ve masaüstü bağlantısını kontrol et."));
      if (run) runState.current?.({ projectKey: run.projectKey, status: "error", error: t("Proje başlatılamadı. Yerel klasörü ve masaüstü bağlantısını kontrol et.") });
    } finally {
      opening.current = false;
      if (mounted.current) setBusy(false);
    }
  }

  async function closeTerminal(session: Session) {
    if (!session.id || session.closing) return;
    session.closing = true;
    refresh();
    try {
      // The v1 backend exposes no foreground-process query, so tab close is a plain close.
      await invoke("terminal_close", { id: session.id });
      if (session.disposed) return;
      disposeSession(session);
      if (session.projectKey) runState.current?.({ projectKey: session.projectKey, status: "closed" });
      sessions.current = sessions.current.filter((item) => item !== session);
      if (activeRef.current === session.key) setActive(remainingActive(session.key));
      refresh();
    } catch {
      session.closing = false;
      refresh();
      report(t("Terminal kapatılamadı. Tekrar deneyebilirsin."));
    }
  }

  useEffect(() => {
    mounted.current = true;
    const fitActive = () => {
      const session = sessions.current.find((item) => item.key === activeRef.current);
      if (session) fitSession(session);
    };
    const updateAppearance = () => {
      const options = appearance();
      for (const session of sessions.current) Object.assign(session.terminal.options, options);
      fitActive();
    };
    const resize = new ResizeObserver(fitActive);
    if (host.current) resize.observe(host.current);
    const theme = new MutationObserver(updateAppearance);
    theme.observe(document.documentElement, { attributes: true, attributeFilter: ["style", "class", "data-theme", "data-theme-preset"] });
    window.addEventListener("resize", fitActive);
    document.fonts?.addEventListener("loadingdone", updateAppearance);
    return () => {
      mounted.current = false;
      resize.disconnect(); theme.disconnect();
      window.removeEventListener("resize", fitActive);
      document.fonts?.removeEventListener("loadingdone", updateAppearance);
      for (const session of sessions.current) {
        disposeSession(session);
        if (session.id) void invoke("terminal_close", { id: session.id }).catch(() => {});
      }
      sessions.current = [];
    };
  }, []);

  useEffect(() => {
    if (!projectRunRequest || handledRun.current === projectRunRequest.id || opening.current || !mounted.current) return;
    handledRun.current = projectRunRequest.id;
    void newTerminal(projectRunRequest);
  }, [projectRunRequest, busy]);

  useEffect(() => {
    for (const session of sessions.current) {
      session.element.style.display = session.key === active ? "" : "none";
      if (session.key === active && open) {
        fitSession(session);
      }
    }
  }, [active, open, width]);

  useEffect(() => {
    if (!open) return;
    sessions.current.find((session) => session.key === active)?.terminal.focus();
  }, [active, open]);

  const current = sessions.current.find((item) => item.key === active);
  const noDrag = { WebkitAppRegion: "no-drag" } as CSSProperties;
  const buttonClass = "flex size-7 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-40";
  const tabBar = <div className="flex min-w-0 items-center gap-[6px]" style={noDrag}>
    <div aria-label={t("Çalışma alanı sekmeleri")} role="tablist" className="flex min-w-0 items-center gap-[6px] overflow-x-auto">
      {browserView !== null && <div className={`flex h-7 w-[170px] shrink-0 items-center rounded-sm ${viewActive ? "bg-accent" : "bg-transparent"}`}>
        <button aria-selected={viewActive} aria-controls="bot-browser-output" id="bot-browser-tab" role="tab" type="button" onClick={() => setActive(VIEW_TAB)} style={noDrag}
          className={`flex h-7 min-w-0 flex-1 items-center gap-2 pl-[10px] text-[12px] ${viewActive ? "text-foreground" : "text-muted-foreground"}`}>
          <Bot size={13} aria-hidden="true" className="shrink-0" /><span className="truncate">{t("Botun tarayıcısı")}</span>
        </button>
        <button aria-label={t("Botun tarayıcısı sekmesini kapat")} className={buttonClass} style={noDrag} onClick={onBrowserViewClose} type="button"><X size={12} aria-hidden="true" /></button>
      </div>}
      {tabs.map((tab) => {
        const session = sessions.current.find((item) => item.key === tab.id);
        return <div className={`flex h-7 w-[170px] shrink-0 items-center rounded-sm ${active === tab.id ? "bg-accent" : "bg-transparent"}`} key={tab.id}>
          <button aria-selected={active === tab.id} aria-controls={`${tab.kind}-output-${tab.id}`} id={`${tab.kind}-tab-${tab.id}`}
            role="tab" type="button" onClick={() => setActive(tab.id)} style={noDrag}
            className={`flex h-7 min-w-0 flex-1 items-center gap-2 pl-[10px] text-[12px] ${active === tab.id ? "text-foreground" : "text-muted-foreground"}`}>
            {tab.kind === "browser" ? <Globe size={12} aria-hidden="true" className="shrink-0" /> : <span aria-hidden="true" className="font-mono text-[12px] font-medium">&gt;_</span>}
            <span className="truncate">{tab.title}{session?.exited ? t(" · Çıktı{part}", { part: session.exitCode == null ? "" : ` (${session.exitCode})` }) : ""}</span>
          </button>
          <button aria-label={t("{part} {tabId} kapat", { part: tab.kind === "browser" ? t("Önizleme") : "Terminal", tabId: tab.id })} className={buttonClass} disabled={tab.kind === "terminal" && (!session?.id || session.closing)} style={noDrag}
            onClick={() => { if (session) void closeTerminal(session); else closePreview(tab.id); }} type="button"><X size={12} aria-hidden="true" /></button>
        </div>;
      })}
    </div>
    <button aria-label={t("Yeni terminal")} title={t("Yeni terminal")} className={buttonClass} style={noDrag} type="button"
      disabled={busy || !cwd || tabs.length >= 8} onClick={() => { void newTerminal(); }}><Plus size={14} aria-hidden="true" /></button>
    <button aria-label={t("Yeni önizleme")} title={t("Yeni önizleme")} className={buttonClass} style={noDrag} type="button"
      disabled={tabs.length >= 8} onClick={() => newPreview()}><Globe size={14} aria-hidden="true" /></button>
  </div>;
  return <motion.section initial={false} animate={{ opacity: open ? 1 : 0, x: open || reducedMotion ? 0 : 12 }} transition={{ duration: reducedMotion ? 0 : .18, ease: "easeOut" }} aria-label={t("Terminal paneli")} className="workspace-terminal relative min-h-0 shrink-0 bg-[var(--workspace-background)]" hidden={!open}
    style={{ width }}>
    {open && titleTarget && createPortal(tabBar, titleTarget)}
    <div aria-label={t("Terminal genişliği")} aria-orientation="vertical" aria-valuemin={minWidth} aria-valuemax={widthLimit}
      aria-valuenow={width} role="separator" tabIndex={0} className="absolute bottom-0 left-0 z-10 w-1 cursor-col-resize touch-none border-l border-border hover:bg-ring focus-visible:bg-ring"
      style={{ top: -titleBarHeight }}
      onPointerDown={(event) => { if (event.button !== 0) return; drag.current = { x: event.clientX, width }; event.currentTarget.setPointerCapture(event.pointerId); }}
      onPointerMove={(event) => { if (drag.current) resizeWidth(drag.current.width + drag.current.x - event.clientX); }}
      onPointerUp={() => { drag.current = null; }} onPointerCancel={() => { drag.current = null; }}
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
        event.preventDefault();
        resizeWidth(width + (event.key === "ArrowLeft" ? 20 : -20));
      }} />
    <TerminalContextMenu>
      <ContextMenu.Trigger asChild>
        <div aria-label={t("Terminal içeriği")} className="flex h-full min-h-0 min-w-0 flex-col" style={{ display: viewActive || tabs.find((tab) => tab.id === active)?.kind === "browser" ? "none" : undefined }}>
          {error && <p role="alert" className="shrink-0 py-1 text-[12px] text-error">{error}</p>}
          <div className="relative min-h-0 flex-1 overflow-hidden" ref={host}>
            {tabs.length === 0 && <div className="flex h-full flex-col items-center justify-center gap-4 px-6 text-center">
              <p className="max-w-[300px] text-pretty text-[13px] leading-5 text-muted-foreground">{t("Komut çalıştırmak için terminal, yaptığın siteyi burada görmek için önizleme aç.")}</p>
              <div className="flex flex-wrap justify-center gap-2">
                <button className={EMPTY_SECONDARY} disabled={busy || !cwd} onClick={() => { void newTerminal(); }} type="button"><TerminalIcon size={14} aria-hidden="true" />{t("Terminal aç")}</button>
                <button className={EMPTY_SECONDARY} onClick={() => newPreview()} type="button"><Globe size={14} aria-hidden="true" />{t("Önizleme aç")}</button>
              </div>
            </div>}
          </div>
        </div>
      </ContextMenu.Trigger>
      <ContextMenu.Portal><ContextMenu.Content className="z-50 min-w-40 rounded-lg border border-border bg-popover p-1 text-popover-foreground shadow-md" onCloseAutoFocus={(event) => event.preventDefault()}>
        <ContextMenu.Item aria-label={t("Terminal seçimini kopyala")} className="flex items-center gap-2 rounded-sm px-2 py-1 text-[12px] outline-none focus:bg-accent data-disabled:opacity-40" disabled={!current}
          onSelect={() => { if (current) void copy(current); }}><Copy size={13} aria-hidden="true" />{t("Seçimi kopyala")}</ContextMenu.Item>
        <ContextMenu.Item aria-label={t("Terminale yapıştır")} className="flex items-center gap-2 rounded-sm px-2 py-1 text-[12px] outline-none focus:bg-accent data-disabled:opacity-40" disabled={!current?.id || current.exited || current.closing}
          onSelect={() => { if (current) void paste(current); }}><ClipboardPaste size={13} aria-hidden="true" />{t("Yapıştır")}</ContextMenu.Item>
      </ContextMenu.Content></ContextMenu.Portal>
    </TerminalContextMenu>
    {browserView !== null && <div ref={browserViewTarget} role="tabpanel" id="bot-browser-output" aria-labelledby="bot-browser-tab" hidden={!viewActive}
      className="ml-px h-full min-h-0 flex-col" style={{ display: viewActive ? "flex" : "none" }} />}
    {tabs.filter((tab) => tab.kind === "browser").map((tab) => <PreviewPanel key={tab.id} id={tab.id} initialUrl={tab.initialUrl ?? ""}
      active={open && browserActive && active === tab.id} onNavigate={(url) => previewNavigated(tab.id, url)} />)}
  </motion.section>;
}
