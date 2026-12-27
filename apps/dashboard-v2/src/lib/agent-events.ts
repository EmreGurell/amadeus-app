export const AGENTS_CHANGED_EVENT = "amadeus:agents-changed";

export function announceAgentsChanged(): void {
  window.dispatchEvent(new Event(AGENTS_CHANGED_EVENT));
}
