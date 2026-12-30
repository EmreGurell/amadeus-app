import { exploreModelName } from "@amadeus/chat-core/explore-activity";

// The names of models as their provider last listed them, by brand and id. The lists themselves are kept for minutes
// and are gone after a restart; a chat's model must not turn back into its id meanwhile.
const KEY = "amadeus.modelNames";
type Names = Record<string, Record<string, string>>;
let names: Names | null = null;

function load(): Names {
  if (names) return names;
  names = {};
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(KEY) ?? "{}");
    if (raw && typeof raw === "object" && !Array.isArray(raw)) {
      for (const [brand, list] of Object.entries(raw)) {
        if (!list || typeof list !== "object") continue;
        names[brand] = Object.fromEntries(Object.entries(list).filter((entry): entry is [string, string] => typeof entry[1] === "string" && entry[1] !== ""));
      }
    }
  } catch { /* unreadable: learned again with the next list */ }
  return names;
}

export function rememberModelNames(brand: string, models: readonly { id: string; label: string }[]): void {
  const all = load();
  const known = Object.hasOwn(all, brand) ? all[brand]! : {};
  const news = models.filter((model) => model.label && model.label !== model.id && known[model.id] !== model.label);
  if (news.length === 0) return;
  all[brand] = { ...known, ...Object.fromEntries(news.map((model) => [model.id, model.label])) };
  try { localStorage.setItem(KEY, JSON.stringify(all)); } catch { /* no room: known until the app closes */ }
}

export function rememberedModelName(brand: string, id: string): string | undefined {
  const all = load();
  return Object.hasOwn(all, brand) && Object.hasOwn(all[brand]!, id) ? all[brand]![id] : undefined;
}

/** A model's name without its provider's list: the remembered one, else one read from the id, else the id. */
export function modelNameOf(brand: string, id: string): string {
  const name = rememberedModelName(brand, id);
  if (name) return name;
  const read = exploreModelName(id);
  if (read === id) return id;
  return /^claude-/u.test(id) ? `Claude ${read}` : read;
}

export function resetModelNames(): void { names = null; }
