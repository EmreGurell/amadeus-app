// A notification's data comes from outside the app (a server push) or from the system's stored copy of a local one, so it
// is not trusted: the only thing a tap may do is open a chat of this app, named by its id.
const CHAT_HREF = /^\/sohbet\/[1-9][0-9]{0,15}$/;

export function chatHrefFromData(data: unknown): string | null {
  if (typeof data !== 'object' || data === null) return null;
  const href = (data as { href?: unknown }).href;
  return typeof href === 'string' && CHAT_HREF.test(href) ? href : null;
}
