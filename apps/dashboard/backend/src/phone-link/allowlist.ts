// What a phone may ask of this computer through the link: exactly what the
// Amadeus phone app uses. A paired device may do more on the backend itself;
// here a bot runs commands on the owner's own computer, so the list is its own
// and short. Everything under /gateway still passes the device rules of
// gateway-proxy.ts behind this.
const ID = '[^/]+';
const ALLOWED: ReadonlyArray<readonly [string, RegExp]> = [
  ['GET', /^\/chat\/sessions(?:\/search)?$/],
  ['POST', /^\/chat\/sessions$/],
  // A chat's project, archive and approval mode; and deleting it.
  ['PATCH', new RegExp(`^/chat/sessions/${ID}$`)],
  ['DELETE', new RegExp(`^/chat/sessions/${ID}$`)],
  ['GET', new RegExp(`^/chat/sessions/${ID}/messages(?:/snapshot)?$`)],
  ['PATCH', new RegExp(`^/chat/sessions/${ID}/messages$`)],
  ['GET', /^\/chat-projects$/],
  ['POST', /^\/chat-projects$/],
  ['PATCH', new RegExp(`^/chat-projects/${ID}$`)],
  ['GET', new RegExp(`^/chat-projects/${ID}/(?:sessions|sources)$`)],
  ['GET', new RegExp(`^/chat-projects/${ID}/sources/${ID}$`)],
  ['POST', new RegExp(`^/chat-projects/${ID}/activity$`)],
  ['GET', /^\/accounts(?:\/providers)?$/],
  ['GET', /^\/(?:agents|skills|projects|tasks)$/],
  ['GET', new RegExp(`^/agents/${ID}/avatar$`)],
  // Bots: make, change and delete one, give it a skill or take it back.
  ['POST', /^\/agents$/],
  ['PUT', new RegExp(`^/agents/${ID}$`)],
  ['DELETE', new RegExp(`^/agents/${ID}$`)],
  ['POST', new RegExp(`^/agents/${ID}/skills/${ID}$`)],
  ['DELETE', new RegExp(`^/agents/${ID}/skills/${ID}$`)],
  ['GET', new RegExp(`^/tasks/${ID}$`)],
  ['GET', /^\/harness\/events$/],
  // Automations: read them, turn one on or off, run one now. What a rule does
  // is never written from the phone, so PATCH, POST and DELETE stay out.
  ['GET', /^\/rules$/],
  ['GET', new RegExp(`^/rules/${ID}(?:/runs)?$`)],
  ['PUT', new RegExp(`^/rules/${ID}/enabled$`)],
  ['POST', new RegExp(`^/rules/${ID}/run$`)],
];
const GATEWAY = /^\/gateway\/v1\//;

/** `path` may carry a query. Anything that is not a plain path is refused. */
export function linkMayCall(method: string, path: string): boolean {
  // eslint-disable-next-line no-control-regex
  if (!/^\/[^\u0000-\u0020\u007f\\#]*$/.test(path)) return false;
  const [route] = path.split('?', 1);
  let segments: string[];
  try {
    segments = route.slice(1).split('/').map(decodeURIComponent);
  } catch {
    return false;
  }
  if (segments.some((part) => /^\.{0,2}$/.test(part) || /[/\\]/.test(part))) {
    return false;
  }
  if (GATEWAY.test(route)) return true;
  return ALLOWED.some(
    ([allowed, pattern]) => allowed === method && pattern.test(route),
  );
}
