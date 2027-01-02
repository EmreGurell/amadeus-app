import { botIdFor, personaWithMailRules, type BotDetail, type BotForm, type BotSkill } from '../domain/bot.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { BotsRepository } from '../domain/repositories.ts';

export interface SavedBot { bot: BotDetail; failed: string[] }

/** Saves a bot, then gives and takes its skills. `before` is the bot as stored (null: a new one). What could not be
 *  given or taken is named in `failed`; `bot` is then how it stands, so a second try does only the rest. */
export async function saveBot({ bots, config, before, form, skillIds, skills, taken }: {
  bots: BotsRepository; config: MobileConnectionConfig; before: BotDetail | null; form: BotForm; skillIds: readonly string[]; skills: readonly BotSkill[]; taken: readonly string[];
}): Promise<SavedBot> {
  const ready = { ...form, name: form.name.trim(), task: form.task.trim(), persona: personaWithMailRules(form.persona.trim(), skillIds, skills) };
  if (!ready.name) throw new Error('Bir ad yaz');
  if (!ready.task) throw new Error('Botun ne yapacağını yaz');
  if (!ready.persona) throw new Error('Botun nasıl davranacağını yaz');
  const id = before?.id ?? botIdFor(ready.name, taken);
  if (!id) throw new Error('Ad için en az bir harf ya da rakam kullan');
  const saved = before ? await bots.update(config, id, ready, ready.brand !== before.brand) : await bots.create(config, id, ready);
  const given = new Set(saved.skillIds);
  const failed: string[] = [];
  const changes = [...skillIds.filter((skill) => !given.has(skill)).map((skill) => [skill, true] as const), ...saved.skillIds.filter((skill) => !skillIds.includes(skill)).map((skill) => [skill, false] as const)];
  for (const [skill, on] of changes) {
    try {
      await bots.setSkill(config, id, skill, on);
      if (on) given.add(skill); else given.delete(skill);
    } catch { failed.push(skills.find((entry) => entry.id === skill)?.name ?? skill); }
  }
  return { bot: { ...saved, skillIds: [...given] }, failed };
}
