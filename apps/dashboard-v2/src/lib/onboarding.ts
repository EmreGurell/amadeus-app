// The welcome tour: offered once on the main window, and again whenever the person asks for it.
const TOUR_KEY = "amadeus.v2.tour";
const TOUR_VERSION = "1";
const OPEN_EVENT = "amadeus:open-tour";

let offered = false;

/** Called by the main window's entry; without it (tests, other windows) the tour never opens on its own. */
export function offerTour(): void { offered = true; }

export function tourIsDue(): boolean {
  if (!offered) return false;
  try { return window.localStorage.getItem(TOUR_KEY) !== TOUR_VERSION; } catch { return false; }
}

export function markTourSeen(): void {
  offered = false;
  try { window.localStorage.setItem(TOUR_KEY, TOUR_VERSION); } catch { /* It is offered again next time. */ }
}

export function openTour(): void { window.dispatchEvent(new Event(OPEN_EVENT)); }

export function onOpenTour(listener: () => void): () => void {
  window.addEventListener(OPEN_EVENT, listener);
  return () => window.removeEventListener(OPEN_EVENT, listener);
}
