import { AgentAvatar } from "@/components/app/agent-avatar";
import { useSkills } from "@/hooks/use-skills";
import type { Agent } from "@/lib/api";
import { botTitleFor } from "@/lib/bot-roles";
import { botPromptsFor, hasMailApp } from "@/lib/bot-prompts";
import { t } from "@amadeus/chat-core/i18n";

export const BOT_PROMPT_BUTTON_CLASS = "rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] px-3.5 py-2.5 text-left text-[12px] leading-5 text-foreground transition-colors hover:bg-[var(--settings-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";

// Shown in an empty new chat whose target is a bot; it follows the target as the user picks another one.
export function BotWelcome({ agent, onPrompt }: { agent: Agent; onPrompt: (text: string) => void }) {
  const { skills } = useSkills();
  const { title, subtitle } = botTitleFor({ id: agent.id, name: agent.name, persona: agent.description ?? "" });
  const prompts = botPromptsFor(agent.id, hasMailApp(agent.skill_ids, skills));
  return <div className="mx-auto mb-6 flex w-full max-w-xl flex-col items-center px-6 text-center" data-bot-welcome={agent.id}>
    <AgentAvatar agent={agent} size={96} />
    <h2 className="mt-4 max-w-full text-balance break-words text-[24px] font-medium leading-tight tracking-tight text-foreground/90">{title}</h2>
    {subtitle && <p className="mt-1 max-w-full truncate text-[12px] text-muted-foreground">{subtitle}</p>}
    {prompts.length > 0 && <>
      <p className="mt-6 text-[12px] font-medium text-muted-foreground">{t("Ne isteyebilirsin?")}</p>
      <div className="mt-2 grid w-full gap-2">
        {prompts.map((prompt) => <button className={BOT_PROMPT_BUTTON_CLASS} key={prompt} onClick={() => onPrompt(prompt)} type="button">{prompt}</button>)}
      </div>
    </>}
  </div>;
}
