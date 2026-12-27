import { t } from "@amadeus/chat-core/i18n";
export const MAX_CHAT_SKILLS = 3;

export interface ChatPromptSkill {
  id: string;
  name: string;
  description: string;
  type: string;
}

export interface AvailableChatSkill extends ChatPromptSkill {
  active: boolean;
  gateway_synced: boolean;
  source: string;
  content: string | null;
}

export type SkillTarget = { kind: "brand"; brand: string } | {
  kind: "agent"; agent: { brand: string; engine: string | null; skill_ids?: string[] };
};

// Explicit prompt content is injected for one turn for every provider.
// A source-only GitHub skill instead needs the assigned CLI materialization.
export function availableChatSkills<T extends AvailableChatSkill>(skills: T[], target: SkillTarget | null): T[] {
  if (!target) return [];
  return skills.filter((skill) => {
    if (skill.type !== "prompt" || !skill.active || !skill.gateway_synced) return false;
    if (skill.content?.trim()) return true;
    if (skill.source !== "github" || target.kind !== "agent") return false;
    const agent = target.agent;
    return (agent.brand === "claude" || agent.brand === "codex")
      && agent.engine !== "native" && (agent.skill_ids ?? []).includes(skill.id);
  });
}

// A skill name can contain spaces (authored skills); the "/name" token in a
// message cannot, so whitespace runs become one hyphen. Matching, serializing
// and parsing all go through this one form.
export function skillToken(name: string): string {
  return name.trim().replace(/\s+/g, "-");
}

export function foldTr(value: string): string {
  return value.toLocaleLowerCase("tr-TR").replace(/ı/g, "i");
}

export function slashMenuQuery(text: string): string | null {
  return /^\/[^\s]*$/.test(text) ? text.slice(1) : null;
}

export function matchesSlashQuery(values: string[], query: string): boolean {
  const foldedQuery = foldTr(query);
  return !foldedQuery || values.some((value) => foldTr(value).includes(foldedQuery));
}

export function filterPromptSkills<T extends ChatPromptSkill>(skills: T[], query: string): T[] {
  return skills.filter((skill) => skill.type === "prompt"
    && matchesSlashQuery([skill.name, skill.description], query));
}

export function parseLeadingSkills<T extends ChatPromptSkill>(text: string, skills: T[]): { skills: T[]; rest: string } {
  const byName = new Map(skills.filter((skill) => skill.type === "prompt")
    .map((skill) => [foldTr(skillToken(skill.name)), skill]));
  const found: T[] = [];
  let rest = text;
  while (true) {
    const match = /^\/([^\s]+)(?:\s+|$)/u.exec(rest);
    if (!match) break;
    const skill = byName.get(foldTr(match[1]));
    if (!skill) break;
    if (found.some((entry) => entry.id === skill.id)) {
      rest = rest.slice(match[0].length);
      continue;
    }
    if (found.length >= MAX_CHAT_SKILLS) break;
    found.push(skill);
    rest = rest.slice(match[0].length);
  }
  return { skills: found, rest: rest.replace(/^\s+/, "") };
}

function skillNameCandidates<T extends ChatPromptSkill>(skillIds: string[], skills: T[]): string[] {
  const byId = new Map(skills.map((skill) => [skill.id, skill]));
  return skillIds.flatMap((id) => {
    const skill = byId.get(id);
    const idName = id.replace(/-[\da-f]{6}$/i, "");
    return [...new Set([skill ? skillToken(skill.name) : undefined, id, idName].filter((name): name is string => Boolean(name)))];
  });
}

function stripSelectedLeadingSkills(text: string, names: string[]): string {
  const orderedNames = [...new Set(names.map((name) => name.trim()).filter(Boolean))]
    .sort((left, right) => right.length - left.length);
  // Nothing selected: the message is the user's own text, never rewrite it
  // (a message that starts with a path or an unknown /word keeps its newlines
  // and indentation).
  if (orderedNames.length === 0) return text;

  const isSelected = (token: string) => orderedNames.some((name) => foldTr(token) === foldTr(`/${name}`));
  // Walk the leading run of "/word" tokens. Selected skill tokens are dropped;
  // any other token stays exactly where and how it was typed, with its own
  // separator, and the run ends at the first non-slash word.
  let rest = text.trimStart();
  let kept = "";
  for (;;) {
    const match = /^(\/[^\s]+)(\s+|$)/u.exec(rest);
    if (!match) break;
    if (!isSelected(match[1])) kept += match[0];
    rest = rest.slice(match[0].length);
  }
  return `${kept}${rest}`.trimEnd();
}

export function serializeLeadingSkills(skills: ChatPromptSkill[], text: string): string {
  const seen = new Set<string>();
  const selected = skills.filter((skill) => {
    if (skill.type !== "prompt" || seen.has(skill.id) || seen.size >= MAX_CHAT_SKILLS) return false;
    seen.add(skill.id);
    return true;
  });
  const names = selected.map((skill) => `/${skillToken(skill.name)}`);
  const body = stripSelectedLeadingSkills(text, skillNameCandidates(selected.map((skill) => skill.id), selected));
  return names.length ? `${names.join(" ")}${body ? ` ${body}` : ""}` : body;
}

export function resolveChatSkillSelection<T extends ChatPromptSkill>(
  skills: T[], skillIds: string[], catalogLoaded = true,
): { skills: T[]; skillIds: string[]; missingIds: string[] } {
  if (!catalogLoaded) return { skills: [], skillIds: [...skillIds], missingIds: [] };
  const byId = new Map(skills.filter((skill) => skill.type === "prompt").map((skill) => [skill.id, skill]));
  const selected: T[] = [];
  const seenIds = new Set<string>();
  const selectedIds = new Set<string>();
  const missingIds: string[] = [];
  for (const id of skillIds) {
    if (seenIds.has(id)) continue;
    seenIds.add(id);
    const skill = byId.get(id);
    if (!skill) {
      missingIds.push(id);
      continue;
    }
    selectedIds.add(id);
    selected.push(skill);
  }
  return { skills: selected, skillIds: selected.map((skill) => skill.id), missingIds };
}

export function prepareChatPrompt<T extends ChatPromptSkill>(
  skills: T[], skillIds: string[], text: string,
  options: { catalogLoaded?: boolean; knownSkills?: T[] } = {},
): { skills: T[]; skillIds: string[]; missingIds: string[]; text: string } {
  const catalogLoaded = options.catalogLoaded ?? true;
  if (!catalogLoaded) return { ...resolveChatSkillSelection(skills, skillIds, false), text };
  const allKnownSkills = [...(options.knownSkills ?? []), ...skills];
  const typed = parseLeadingSkills(text, skills).skills.map((skill) => skill.id);
  const requested = [...new Set([...skillIds, ...typed])];
  const selection = resolveChatSkillSelection(skills, requested);
  const selected = selection.skills.slice(0, MAX_CHAT_SKILLS);
  const cleanText = stripSelectedLeadingSkills(text,
    skillNameCandidates([...selected.map((skill) => skill.id), ...selection.missingIds], allKnownSkills));
  return { skills: selected, skillIds: selected.map((skill) => skill.id), missingIds: selection.missingIds,
    text: serializeLeadingSkills(selected, cleanText) };
}

export function chatSkillRemovalNotice(name: string): string {
  return t("\"{name}\" skill'i bu hedefte kullanılamıyor, kaldırıldı.", { name });
}

export function addChatSkill<T extends ChatPromptSkill>(skills: T[], candidate: T): T[] {
  if (candidate.type !== "prompt" || skills.some((skill) => skill.id === candidate.id)
    || skills.length >= MAX_CHAT_SKILLS) return skills;
  return [...skills, candidate];
}

export function backspaceChatSkillId(text: string, skillIds: string[]): string | null {
  return text.length === 0 ? skillIds.at(-1) ?? null : null;
}

export function moveSlashSelection(index: number, count: number, direction: -1 | 1): number {
  if (count <= 0) return -1;
  return (index + direction + count) % count;
}
