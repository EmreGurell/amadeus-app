import { useId } from "react";
import { ChevronRight } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { useAgentsAdmin } from "@/hooks/use-agents-admin";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { PLAIN_CHATS } from "@/lib/browser-logins";
import { t } from "@amadeus/chat-core/i18n";

const FACES = 5;
const LINK = "text-[13px] text-muted-foreground hover:text-foreground disabled:opacity-50";

/** Everyone who can be given something here: the chats without a bot first, then the person's own bots. A disabled bot is
 * listed too, and so is a bot in `granted` that no longer exists: what they may do counts again the day they are back. */
export function useBotChoices(granted: readonly string[] = []): Agent[] {
  const { agents } = useAgentsAdmin();
  const known: Agent[] = [...PLAIN_CHATS.map((chat) => ({ ...agentFor<Agent>([], chat.id), name: chat.name })),
    ...agents.map((agent) => ({ ...agent, name: agent.name || agent.id }))];
  return [...known, ...granted.filter((id) => !known.some((bot) => bot.id === id)).map((id) => agentFor<Agent>([], id))];
}

/** Who may, in a few words. */
export function botsText(bots: Agent[], allowed: (id: string) => boolean): string {
  const chosen = bots.filter((bot) => allowed(bot.id));
  if (chosen.length === 0) return t("Hiçbiri");
  if (chosen.length === bots.length) return t("Bütün botlar");
  return chosen.length <= 2 ? chosen.map((bot) => bot.name).join(", ") : t("{total} bottan {count} tanesi", { total: bots.length, count: chosen.length });
}

/** One line that says which bots may; opened, every bot with its own box. Used wherever something is given bot by bot. */
export function BotAccess({ bots, allowed, saving, onChange, onAll, onNone, note }: {
  bots: Agent[]; allowed: (id: string) => boolean; saving: boolean; onChange: (id: string, allowed: boolean) => void;
  onAll?: () => void; onNone?: () => void; note?: string;
}) {
  const titleId = useId();
  const chosen = bots.filter((bot) => allowed(bot.id));
  return <details className="group/bots" data-bot-access="">
    <summary className="flex min-h-[56px] cursor-pointer list-none items-center gap-3 px-4 py-3 outline-none hover:bg-settings-selected/40 focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
      <span className="flex-1 text-[14px] leading-5 text-foreground" id={titleId}>{t("Kullanabilen botlar")}</span>
      {chosen.length > 0 && <span aria-hidden="true" className="flex -space-x-1.5">
        {chosen.slice(0, FACES).map((bot) => <span className="rounded-md ring-2 ring-settings-strip" key={bot.id}><AgentAvatar agent={bot} size={22} /></span>)}
      </span>}
      <span className="min-w-0 truncate text-[13px] text-muted-foreground" data-bot-summary="">{botsText(bots, allowed)}</span>
      <ChevronRight aria-hidden="true" className="shrink-0 text-muted-foreground transition-transform group-open/bots:rotate-90" size={14} />
    </summary>
    <div className="px-2 pb-3">
      <div aria-labelledby={titleId} className="grid grid-cols-[repeat(auto-fill,minmax(200px,1fr))]" role="group">
        {bots.map((bot) => (
          <label className="flex h-9 min-w-0 cursor-pointer items-center gap-2.5 rounded-lg px-2 text-[13px] text-foreground hover:bg-settings-selected" key={bot.id} title={bot.name}>
            <input checked={allowed(bot.id)} disabled={saving} onChange={(event) => onChange(bot.id, event.target.checked)} type="checkbox" />
            <span aria-hidden="true" className="shrink-0"><AgentAvatar agent={bot} size={20} /></span>
            <span className="min-w-0 truncate">{bot.name}</span>
            {bot.disabled && <span className="shrink-0 text-[12px] text-muted-foreground">{t("devre dışı")}</span>}
          </label>
        ))}
      </div>
      {(onAll || onNone) && <div className="mt-2 flex gap-4 px-2">
        {onAll && <button className={LINK} disabled={saving || chosen.length === bots.length} onClick={onAll} type="button">{t("Hepsini seç")}</button>}
        {onNone && <button className={LINK} disabled={saving || chosen.length === 0} onClick={onNone} type="button">{t("Hepsini kaldır")}</button>}
      </div>}
      {note && <p className="mt-2 px-2 text-[12px] leading-[17px] text-muted-foreground">{note}</p>}
    </div>
  </details>;
}

/** Saves one bot after another in a single change; the last answer carries all the rules. */
export async function saveEach<T>(ids: readonly string[], save: (id: string) => Promise<T>): Promise<T> {
  let last!: T;
  for (const id of ids) last = await save(id);
  return last;
}
