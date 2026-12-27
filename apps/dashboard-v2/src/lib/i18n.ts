import { setCatalog, type Catalog } from "@amadeus/chat-core/i18n";

export { locale, t, tServer, type Catalog } from "@amadeus/chat-core/i18n";

// Which language the app runs in. main.tsx loads it before any other module (see t), so a new choice reloads the window.
export const LANGUAGES = [
  { id: "tr", label: "Türkçe", locale: "tr-TR" },
  { id: "en", label: "English", locale: "en-US" },
] as const;
export type Language = (typeof LANGUAGES)[number]["id"];

export const LANGUAGE_KEY = "amadeus.v2.language";

let current: Language = "tr";

const isLanguage = (value: unknown): value is Language => LANGUAGES.some((one) => one.id === value);

export function language(): Language { return current; }

export function setLanguage(next: Language, entries: Catalog | null): void {
  current = next;
  setCatalog(entries, LANGUAGES.find((one) => one.id === next)!.locale);
}

/** The stored choice. Without one, a new install follows the system and an existing one stays Turkish, as it was. */
export function chooseLanguage(storage: Pick<Storage, "getItem" | "setItem" | "length" | "key">, system: string): Language {
  try {
    const stored = storage.getItem(LANGUAGE_KEY);
    if (isLanguage(stored)) return stored;
    let used = false;
    for (let index = 0; index < storage.length; index++) if (storage.key(index)?.startsWith("amadeus.")) used = true;
    const chosen: Language = used || system.toLowerCase().startsWith("tr") ? "tr" : "en";
    storage.setItem(LANGUAGE_KEY, chosen);
    return chosen;
  } catch {
    return "tr";
  }
}

export async function loadLanguage(): Promise<void> {
  const chosen = chooseLanguage(window.localStorage, navigator.language ?? "");
  try {
    setLanguage(chosen, chosen === "en" ? (await import("@/locales/en")).default : null);
  } catch (reason) {
    console.error("Language could not be loaded; Turkish is used:", reason);
    setLanguage("tr", null);
  }
  document.documentElement.lang = current;
}

export function changeLanguage(next: Language): void {
  if (next === current) return;
  window.localStorage.setItem(LANGUAGE_KEY, next);
  window.location.reload();
}
