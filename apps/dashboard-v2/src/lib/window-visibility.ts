// Mirrors document.hidden onto <html data-window-hidden> so index.css can pause
// every infinite CSS animation (spinners, pulses) while the window is not shown.
export function installWindowVisibility(doc: Document = document): () => void {
  const sync = () => { doc.documentElement.dataset.windowHidden = doc.hidden ? "true" : "false"; };
  sync();
  doc.addEventListener("visibilitychange", sync);
  return () => doc.removeEventListener("visibilitychange", sync);
}
