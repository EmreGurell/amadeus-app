import { useEffect, useState } from "react";
import { getCurrentWindow } from "@tauri-apps/api/window";
import { t } from "@amadeus/chat-core/i18n";
import "./window-controls.css";

// Windows draws no title bar here (lib.rs, chat_windows.rs): these sit in the app's own top row.
export function WindowControls() {
  const [maximized, setMaximized] = useState(false);
  useEffect(() => {
    let active = true, stop: (() => void) | undefined;
    const read = () => { void getCurrentWindow().isMaximized().then((value) => { if (active) setMaximized(value); }, () => {}); };
    try {
      void getCurrentWindow().onResized(read).then((unlisten) => { if (active) stop = unlisten; else unlisten(); }, () => {});
      read();
    } catch { /* outside the app: a browser preview */ }
    return () => { active = false; stop?.(); };
  }, []);
  const run = (action: "minimize" | "toggleMaximize" | "close") => () => {
    void getCurrentWindow()[action]().catch((error: unknown) => console.error("[window-controls]", action, error));
  };
  // An open dialog must not take the press for a click beside it.
  return <div className="window-controls" onPointerDown={(event) => event.stopPropagation()}>
    <button type="button" tabIndex={-1} aria-label={t("Simge durumuna küçült")} onClick={run("minimize")}>
      <svg aria-hidden="true" viewBox="0 0 10 10"><path d="M0 5.5h10" /></svg>
    </button>
    <button type="button" tabIndex={-1} aria-label={maximized ? t("Önceki boyuta getir") : t("Ekranı kapla")} onClick={run("toggleMaximize")}>
      <svg aria-hidden="true" viewBox="0 0 10 10">{maximized
        ? <path d="M.5 2.5h7v7h-7zM2.5 2.5v-2h7v7h-2" /> : <path d="M.5 .5h9v9h-9z" />}</svg>
    </button>
    <button type="button" tabIndex={-1} aria-label={t("Pencereyi kapat")} data-close="" onClick={run("close")}>
      <svg aria-hidden="true" viewBox="0 0 10 10"><path d="M0 0l10 10M10 0L0 10" /></svg>
    </button>
  </div>;
}
