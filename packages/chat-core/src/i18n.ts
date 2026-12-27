// The texts are written in Turkish in the code; `t` gives the same text in the chosen language. The Turkish text is its
// own key, so nothing is looked up while the app runs in Turkish, and a text without a translation shows as it was
// written. The app sets the catalog before it loads any other module, so constants may call `t` too.
export type Catalog = Readonly<Record<string, string>>;

let catalog: Catalog | null = null;
let localeName = "tr-TR";

/** Sets the language: null is Turkish, the language of the code. */
export function setCatalog(entries: Catalog | null, nextLocale: string): void {
  catalog = entries;
  localeName = nextLocale;
}

/** For dates, numbers and money. Searching and sorting keep the Turkish rules, which also hold for English words. */
export function locale(): string { return localeName; }

const find = (text: string): string => catalog !== null && Object.hasOwn(catalog, text) ? catalog[text]! : text;

export function t(text: string, values?: Readonly<Record<string, unknown>>): string {
  const found = find(text);
  if (!values) return found;
  // "{n} {n:file|files}": the first word for exactly one, the second otherwise. Turkish needs none of it.
  return found.replace(/\{(\w+)(?::([^{}|]*)\|([^{}|]*))?\}/g, (whole, name: string, one?: string, many?: string) => {
    if (!Object.hasOwn(values, name)) return whole;
    const value = values[name];
    if (one !== undefined) return String(value) === "1" ? one : many ?? "";
    return value === null || value === undefined || typeof value === "boolean" ? "" : String(value);
  });
}

/** A text of the app that is stored or compared as it is written here, and translated only where it is shown (tServer). */
export const tKey = (text: string): string => text;

/** A text that came from a service or the native layer: translated when it is one the app knows, otherwise as it came.
 *  "<known text>: <detail>" is known by its first part, written in the catalog as "<known text>: {error}". */
export function tServer(text: string): string {
  if (catalog === null) return text;
  const whole = find(text);
  if (whole !== text) return whole;
  for (let cut = text.indexOf(": "); cut > 0; cut = text.indexOf(": ", cut + 1)) {
    const key = `${text.slice(0, cut)}: {error}`;
    if (Object.hasOwn(catalog, key)) return t(key, { error: tServer(text.slice(cut + 2)) });
  }
  return text;
}

/** An error answer's body with its texts (message, error, reason) in the chosen language; its codes stay as they are. */
export function tServerBody(body: string): string {
  if (catalog === null || !body.startsWith("{")) return tServer(body);
  try {
    const parsed = JSON.parse(body) as Record<string, unknown>;
    let changed = false;
    const known = (value: unknown): unknown => {
      if (Array.isArray(value)) return value.map(known);
      if (typeof value !== "string") return value;
      const next = tServer(value);
      if (next !== value) changed = true;
      return next;
    };
    for (const field of ["message", "error", "reason"]) if (Object.hasOwn(parsed, field)) parsed[field] = known(parsed[field]);
    return changed ? JSON.stringify(parsed) : body;
  } catch { return body; }
}
