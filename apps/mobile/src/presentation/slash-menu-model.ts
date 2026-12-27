// The "/" menu's pure rules, mirroring the desktop client's lib/chat-skills.ts
// (same query shape, same Turkish folding, same limit of three skills a message).
import { foldTr, MAX_CHAT_SKILLS } from '../application/chat-skills.ts';

export { MAX_CHAT_SKILLS };

export interface SlashSkill { id: string; name: string; description: string }

// "/" or "/word" with nothing else typed opens the menu; any space ends it.
export function slashMenuQuery(text: string): string | null {
  return /^\/[^\s]*$/.test(text) ? text.slice(1) : null;
}

export function matchesSlashQuery(values: string[], query: string): boolean {
  const folded = foldTr(query);
  return !folded || values.some((value) => foldTr(value).includes(folded));
}

// Skills still pickable for this query: not chosen yet, none at all once three are chosen.
export function pickableSkills<T extends SlashSkill>(skills: T[], query: string, chosenIds: string[]): T[] {
  if (chosenIds.length >= MAX_CHAT_SKILLS) return [];
  return skills.filter((skill) => !chosenIds.includes(skill.id) && matchesSlashQuery([skill.name, skill.description], query));
}
