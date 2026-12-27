import type { PromptSkill } from '../domain/entities.ts';

// Which skills the selected chat target can use. Mirrors apps/dashboard-v2/src/lib/chat-skills.ts
// (availableChatSkills, e1e2fbe9) and the gateway's validateChatSkillTarget, which has to agree with it.
export type SkillTarget =
  | { kind: 'brand'; brand: string }
  | { kind: 'agent'; agent: { brand: string; engine?: string | null; skillIds?: string[] } };

// Explicit prompt content is injected for one turn for every provider.
// A source-only GitHub skill instead needs the assigned CLI materialization.
export function availableChatSkills<T extends PromptSkill>(skills: T[], target: SkillTarget | null): T[] {
  if (!target) return [];
  return skills.filter((skill) => {
    if (!skill.active || !skill.gatewaySynced) return false;
    if (skill.content?.trim()) return true;
    if (skill.source !== 'github' || target.kind !== 'agent') return false;
    const agent = target.agent;
    return (agent.brand === 'claude' || agent.brand === 'codex')
      && agent.engine !== 'native' && (agent.skillIds ?? []).includes(skill.id);
  });
}

// Chosen skills the target cannot use are dropped before sending (the gateway would answer 400).
export function splitChosenSkills<T extends PromptSkill>(eligible: T[], chosen: T[]): { kept: T[]; removed: T[] } {
  const ids = new Set(eligible.map((skill) => skill.id));
  return { kept: chosen.filter((skill) => ids.has(skill.id)), removed: chosen.filter((skill) => !ids.has(skill.id)) };
}

// Same wording as the desktop notice (chatSkillRemovalNotice).
export function chatSkillRemovalNotice(names: string[]): string {
  return names.map((name) => `"${name}" skill'i bu hedefte kullanılamıyor, kaldırıldı.`).join(' ');
}

// Whether a chat's chosen skills can be checked before sending.
// - 'pending': the target is not known yet (agent list still loading, or it failed). Skills go out unchecked, as before:
//   dropping them on a transient failure would lose the person's choice.
// - 'ready': the target is known; skills are filtered against it.
// - 'agent-missing': the agent list loaded but this stored chat's agent is not in it (deleted). No target means no
//   eligible skills, so chosen ones are dropped instead of being sent unchecked (the gateway would answer 400).
export type ChatSkillCheck = 'pending' | 'ready' | 'agent-missing';
export function chatSkillCheck({ agentsReady, agentsFailed, agentId, target }: {
  agentsReady: boolean; agentsFailed: boolean; agentId: string | null | undefined; target: SkillTarget | null;
}): ChatSkillCheck {
  if (target) return agentsReady ? 'ready' : 'pending';
  if (agentsReady && !agentsFailed && agentId) return 'agent-missing';
  return 'pending';
}

export function chatSkillAgentMissingNotice(names: string[]): string {
  return `Bu sohbetin ajanı bulunamadı; ${names.map((name) => `"${name}"`).join(', ')} skill'i kaldırıldı.`;
}

// Prompt preparation. Ported from apps/dashboard-v2/src/lib/chat-skills.ts (parseLeadingSkills,
// serializeLeadingSkills, resolveChatSkillSelection, prepareChatPrompt). The mobile skill list only
// holds prompt skills (http-skills-repository), so the desktop `type === "prompt"` checks are dropped.
export const MAX_CHAT_SKILLS = 3;

type NamedSkill = Pick<PromptSkill, 'id' | 'name'>;

// A skill name can contain spaces; the "/name" token in a message cannot, so whitespace runs become one hyphen.
export function skillToken(name: string): string {
  return name.trim().replace(/\s+/g, '-');
}

export function foldTr(value: string): string {
  return value.toLocaleLowerCase('tr-TR').replace(/ı/g, 'i');
}

export function parseLeadingSkills<T extends NamedSkill>(text: string, skills: T[]): { skills: T[]; rest: string } {
  const byName = new Map(skills.map((skill) => [foldTr(skillToken(skill.name)), skill]));
  const found: T[] = [];
  let rest = text;
  while (true) {
    const match = /^\/([^\s]+)(?:\s+|$)/u.exec(rest);
    if (!match) break;
    const skill = byName.get(foldTr(match[1]!));
    if (!skill) break;
    if (found.some((entry) => entry.id === skill.id)) {
      rest = rest.slice(match[0].length);
      continue;
    }
    if (found.length >= MAX_CHAT_SKILLS) break;
    found.push(skill);
    rest = rest.slice(match[0].length);
  }
  return { skills: found, rest: rest.replace(/^\s+/, '') };
}

function skillNameCandidates<T extends NamedSkill>(skillIds: string[], skills: T[]): string[] {
  const byId = new Map(skills.map((skill) => [skill.id, skill]));
  return skillIds.flatMap((id) => {
    const skill = byId.get(id);
    const idName = id.replace(/-[\da-f]{6}$/i, '');
    return [...new Set([skill ? skillToken(skill.name) : undefined, id, idName].filter((name): name is string => Boolean(name)))];
  });
}

function stripSelectedLeadingSkills(text: string, names: string[]): string {
  const orderedNames = [...new Set(names.map((name) => name.trim()).filter(Boolean))]
    .sort((left, right) => right.length - left.length);
  // Nothing selected: the message is the user's own text, never rewrite it.
  if (orderedNames.length === 0) return text;
  const isSelected = (token: string) => orderedNames.some((name) => foldTr(token) === foldTr(`/${name}`));
  // Selected skill tokens are dropped; other leading "/word" tokens stay as typed, with their own separator.
  let rest = text.trimStart();
  let kept = '';
  for (;;) {
    const match = /^(\/[^\s]+)(\s+|$)/u.exec(rest);
    if (!match) break;
    if (!isSelected(match[1]!)) kept += match[0];
    rest = rest.slice(match[0].length);
  }
  return `${kept}${rest}`.trimEnd();
}

export function serializeLeadingSkills(skills: NamedSkill[], text: string): string {
  const seen = new Set<string>();
  const selected = skills.filter((skill) => {
    if (seen.has(skill.id) || seen.size >= MAX_CHAT_SKILLS) return false;
    seen.add(skill.id);
    return true;
  });
  const names = selected.map((skill) => `/${skillToken(skill.name)}`);
  const body = stripSelectedLeadingSkills(text, skillNameCandidates(selected.map((skill) => skill.id), selected));
  return names.length ? `${names.join(' ')}${body ? ` ${body}` : ''}` : body;
}

export function resolveChatSkillSelection<T extends NamedSkill>(
  skills: T[], skillIds: string[], catalogLoaded = true,
): { skills: T[]; skillIds: string[]; missingIds: string[] } {
  if (!catalogLoaded) return { skills: [], skillIds: [...skillIds], missingIds: [] };
  const byId = new Map(skills.map((skill) => [skill.id, skill]));
  const selected: T[] = [];
  const seenIds = new Set<string>();
  const missingIds: string[] = [];
  for (const id of skillIds) {
    if (seenIds.has(id)) continue;
    seenIds.add(id);
    const skill = byId.get(id);
    if (!skill) { missingIds.push(id); continue; }
    selected.push(skill);
  }
  return { skills: selected, skillIds: selected.map((skill) => skill.id), missingIds };
}

// The text that goes out always starts with `/name` tokens for exactly the skills whose ids go out
// as skill_ids. `skills` is the target's eligible list: typed tokens of other skills stay plain text.
export function prepareChatPrompt<T extends NamedSkill>(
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
