import { t } from "@amadeus/chat-core/i18n";
interface ParsedModel {
  brand: "claude" | "gpt";
  family: string;
  major: number;
  minor: number;
  // yyyymmdd; 0 for an undated id.
  date: number;
}

const CLAUDE_ID = /^claude-([a-z][a-z0-9]*)-(\d+)(?:-(\d{1,2}))?(?:-(\d{8}))?$/u;
const GPT_ID = /^gpt-(\d+)(?:\.(\d+))?(?:-([a-z][a-z0-9]*(?:-[a-z][a-z0-9]*)*))?$/u;

function parseModelId(id: string): ParsedModel | null {
  const claude = CLAUDE_ID.exec(id);
  if (claude) {
    return { brand: "claude", family: claude[1], major: Number(claude[2]), minor: Number(claude[3] ?? 0), date: Number(claude[4] ?? 0) };
  }
  const gpt = GPT_ID.exec(id);
  if (gpt) return { brand: "gpt", family: gpt[3] ?? "", major: Number(gpt[1]), minor: Number(gpt[2] ?? 0), date: 0 };
  return null;
}

function compareVersion(a: ParsedModel, b: ParsedModel): number {
  return a.major - b.major || a.minor - b.minor;
}

// An undated id of a version is the model itself; a dated one is a snapshot of it.
function isBetter(candidate: ParsedModel, current: ParsedModel): boolean {
  const version = compareVersion(candidate, current);
  if (version !== 0) return version > 0;
  if ((candidate.date === 0) !== (current.date === 0)) return candidate.date === 0;
  return candidate.date > current.date;
}

export function splitLatestModels<T extends { id: string }>(models: readonly T[]): { latest: T[]; rest: T[] } {
  const parsed = models.map((model) => (model.id === "default" ? null : parseModelId(model.id)));
  const highestMajor = new Map<string, number>();
  for (const entry of parsed) {
    if (entry) highestMajor.set(entry.brand, Math.max(highestMajor.get(entry.brand) ?? 0, entry.major));
  }
  const newest = new Map<string, number>();
  parsed.forEach((entry, index) => {
    if (!entry) return;
    const key = `${entry.brand}:${entry.family}`;
    const current = newest.get(key);
    if (current === undefined || isBetter(entry, parsed[current] as ParsedModel)) newest.set(key, index);
  });
  const latestIndexes = [...newest.values()]
    .filter((index) => (parsed[index] as ParsedModel).major >= (highestMajor.get((parsed[index] as ParsedModel).brand) ?? 0))
    .sort((a, b) => compareVersion(parsed[b] as ParsedModel, parsed[a] as ParsedModel) || a - b);
  const chosen = new Set(latestIndexes);
  return {
    latest: latestIndexes.map((index) => models[index]),
    rest: models.filter((_, index) => !chosen.has(index)),
  };
}

// The newest model of one family ("opus"), whatever the other families or brands in the list.
export function newestOfFamily<T extends { id: string }>(models: readonly T[], family: string): T | undefined {
  let best: { model: T; parsed: ParsedModel } | undefined;
  for (const model of models) {
    const parsed = parseModelId(model.id);
    if (!parsed || parsed.brand !== "claude" || parsed.family !== family) continue;
    if (!best || isBetter(parsed, best.parsed)) best = { model, parsed };
  }
  return best?.model;
}

const capitalize = (word: string) => `${word.charAt(0).toUpperCase()}${word.slice(1)}`;

// A short readable name for a stored model id; an id that does not parse is shown as it is.
export function formatModelName(id: string): string {
  // The Claude CLI's own aliases always point at the newest model of the family.
  if (/^(opus|sonnet|haiku|fable)$/u.test(id)) return t("{capitalize} (en güncel)", { capitalize: capitalize(id) });
  const parsed = parseModelId(id);
  if (!parsed) return id;
  const version = parsed.minor > 0 ? `${parsed.major}.${parsed.minor}` : String(parsed.major);
  if (parsed.brand === "claude") return `${capitalize(parsed.family)} ${version}`;
  return `GPT-${version}${parsed.family ? ` ${capitalize(parsed.family)}` : ""}`;
}
