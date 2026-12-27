import { createPortal } from "react-dom";
import { AppWindow, X } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { useChatComputer, type ChatComputerControls } from "@/hooks/use-chat-computer";
import type { ChatSubagent } from "@/hooks/use-subagents";
import type { Agent } from "@/lib/api";
import { agentFor } from "@/lib/brand-agent";
import { computerStepText } from "@/lib/chat-computer";
import { t } from "@amadeus/chat-core/i18n";

// What the bot does in an app of this Mac (H9.1h), under the last answer that used one: which app, the step it is at, and the
// person's ways to look at the app, stop the bot there and give it back.
export function ComputerCard({ computer, turnActive, agent }: { computer: ChatComputerControls; turnActive: boolean; agent?: Agent }) {
  const { live, error, pending, act } = computer;
  if (!live) return null;
  const stopping = pending === "take";
  const step = computerStepText(stopping ? { ...live, control: true, busy: true } : live);
  return <div data-computer-card="" className="ml-9 flex min-w-0 flex-col items-start gap-1 text-[12px]">
    <div className="flex w-[440px] max-w-full min-w-0 flex-wrap items-center gap-x-2.5 gap-y-2 rounded-xl border border-panel-border bg-surface-raised px-3 py-2.5 shadow-sm">
      {agent ? <AgentAvatar agent={agent} size={18} /> : <AppWindow aria-hidden="true" size={16} className="shrink-0 text-muted-foreground" />}
      <div className="min-w-0 flex-1 basis-40">
        <p className="truncate font-medium text-foreground" title={live.window || undefined}>{agent && `${agent.name} · `}{live.app}
          {live.window && <span className="font-normal text-muted-foreground">{" · "}{live.window}</span>}</p>
        <p role="status" className="truncate text-muted-foreground" title={step}>{step}</p>
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        <button type="button" aria-label={t("Uygulamayı göster")} title={t("Uygulamayı öne getir")} disabled={pending !== null} onClick={() => { void act("show"); }} className={BUTTON}>{t("Göster")}</button>
        {live.control ? <button type="button" disabled={pending !== null} onClick={() => { void act("release"); }} className={MAIN}>{t("Bota geri ver")}</button>
          : <button type="button" disabled={pending !== null} onClick={() => { void act("take"); }} className={turnActive ? MAIN : BUTTON}>{t("Durdur")}</button>}
        {!live.control && !turnActive && <button type="button" aria-label={t("Bu sohbetin uygulama iznini geri al")} title={t("Bu sohbetin uygulama iznini geri al")}
          disabled={pending !== null} onClick={() => { void act("end"); }}
          className="inline-flex size-6 items-center justify-center rounded-full text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:opacity-50">
          <X aria-hidden="true" size={13} /></button>}
      </div>
      {live.control && !turnActive && <p className="basis-full text-muted-foreground">{agent ? t("Geri verdikten sonra devam etmesi için yardımcı bota yaz.") : t("Geri verdikten sonra devam etmesi için bir mesaj yaz.")}</p>}
    </div>
    {error && <span role="alert" className="max-w-full truncate text-error">{error}</span>}
  </div>;
}

// The sub-agents that use an app (H9.1j), each with a card of its own at the end of the chat, beside their browser pages.
export function SubagentComputers({ subagents, agents, sessionId, shown, cards }: { subagents: readonly ChatSubagent[]; agents: Agent[]; sessionId: number | null;
  shown: boolean; cards: HTMLElement | null }) {
  if (!cards || sessionId === null) return null;
  return createPortal(subagents.filter((one) => one.computer).map((one) =>
    <SubagentComputer key={one.session_id} subagent={one} agent={agentFor(agents, one.agent_id)} sessionId={sessionId} shown={shown} />), cards);
}

function SubagentComputer({ subagent, agent, sessionId, shown }: { subagent: ChatSubagent; agent: Agent; sessionId: number; shown: boolean }) {
  const working = subagent.state === "working";
  const computer = useChatComputer({ sessionId, gatewaySessionId: subagent.session_id, calls: 1, turnActive: working, shown });
  return <ComputerCard computer={computer} turnActive={working} agent={agent} />;
}

const SHAPE = "inline-flex h-7 shrink-0 items-center rounded-lg px-2.5 font-medium transition-colors focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:opacity-50";
const BUTTON = `${SHAPE} border border-panel-border text-foreground hover:bg-muted`;
const MAIN = `${SHAPE} bg-primary text-primary-foreground hover:opacity-90`;
