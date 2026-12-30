import { useState } from "react";
import { LoaderCircle } from "@/components/icons";
import { useAgentsAdmin } from "@/hooks/use-agents-admin";
import { t } from "@amadeus/chat-core/i18n";

export type Assigned = { agent: string; failed: string[]; botless?: boolean };

// No agent id holds a colon at its start.
const BOTLESS = ":botless";

// What was installed or connected does nothing until a bot has it, so the bot is picked right after.
// `add` returns the names that could not be added; so does `addBotless`, given when chats with no bot may have it too.
export function AssignToBot({ add, addBotless, onAssigned }: { add: (agentId: string) => Promise<string[]>; addBotless?: () => Promise<string[]>; onAssigned: (done: Assigned) => void }) {
  const { agents, status } = useAgentsAdmin();
  const [agentId, setAgentId] = useState("");
  const [busy, setBusy] = useState(false);
  if (status !== "ready" || !Array.isArray(agents) || (agents.length === 0 && !addBotless)) return null;
  const agent = agentId === BOTLESS ? undefined : agents.find((one) => one.id === agentId) ?? agents[0];
  const assign = async () => {
    setBusy(true);
    try {
      if (agent) onAssigned({ agent: agent.name, failed: await add(agent.id) });
      else if (addBotless) onAssigned({ agent: "", failed: await addBotless(), botless: true });
    } finally { setBusy(false); }
  };
  return <div className="mt-4 flex flex-wrap items-center gap-2" data-assign-installed="">
    <label className="text-[13px] text-foreground" htmlFor="plugin-assign-bot">{addBotless ? t("Kim kullansın?") : t("Hangi bot kullansın?")}</label>
    <select className="h-8 min-w-[160px] rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-2.5 text-[13px]" disabled={busy} id="plugin-assign-bot" onChange={(event) => setAgentId(event.target.value)} value={agent?.id ?? BOTLESS}>
      {addBotless && <option value={BOTLESS}>{t("Botsuz sohbetler")}</option>}
      {agents.map((one) => <option key={one.id} value={one.id}>{one.name}</option>)}
    </select>
    <button className="inline-flex h-8 min-w-[80px] items-center justify-center gap-1.5 rounded-lg bg-white px-4 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90 disabled:opacity-50" disabled={busy} onClick={() => void assign()} type="button">{busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{t("Ekle")}</button>
  </div>;
}
