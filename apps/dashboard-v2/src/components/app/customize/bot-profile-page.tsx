import { useState } from "react";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { APP_TITLEBAR_CONTENT_INSET } from "@/components/app/app-titlebar-layout";
import { BOT_PROMPT_BUTTON_CLASS } from "@/components/app/bot-welcome";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { connectedApps } from "@/components/app/customize/bot-card";
import { mcpIcon } from "@/components/app/customize/mcp-icon";
import { useAgentsAdmin } from "@/hooks/use-agents-admin";
import { useSkills } from "@/hooks/use-skills";
import { appName, appNote, botBehavior } from "@/lib/bot-behavior";
import { botPromptsFor, hasMailApp } from "@/lib/bot-prompts";
import { botRoleFor, botTitleFor } from "@/lib/bot-roles";
import { t } from "@amadeus/chat-core/i18n";

const BUTTON_BASE = "inline-flex h-9 items-center justify-center rounded-lg px-5 text-[13px] font-semibold transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50";

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return <section aria-label={title} className="mt-8">
    <h2 className="mb-3 text-[13px] font-semibold text-foreground">{title}</h2>
    {children}
  </section>;
}

function Centered({ children }: { children: React.ReactNode }) {
  return <main className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 text-[13px] text-muted-foreground">{children}</main>;
}

export function BotProfilePage({ id, sidebarCollapsed = false, onList, onSettings, onTalk }: {
  id: string;
  sidebarCollapsed?: boolean;
  onList: () => void;
  onSettings: (id: string) => void;
  onTalk: (agentId: string, text?: string) => void;
}) {
  const { env, available } = useBotEnvironment();
  const { agents, status, setDisabled, refresh } = useAgentsAdmin(env);
  const { skills } = useSkills(env);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const agent = agents.find((row) => row.id === id);

  if (!available) {
    return <Centered>
      <p>{t("Bu sunucu kayıtlı değil ya da girişi kapalı.")}</p>
      <button className="rounded-lg border border-[var(--customize-border)] px-4 py-2 text-foreground" onClick={onList} type="button">{t("Botlar listesine dön")}</button>
    </Centered>;
  }
  if (status === "loading" && !agent) return <Centered>{t("Bot yükleniyor…")}</Centered>;
  if (!agent) {
    return <Centered>
      <p>{status === "error" ? t("Bot listesi alınamadı.") : t("Bot bulunamadı.")}</p>
      <button className="rounded-lg border border-[var(--customize-border)] px-4 py-2 text-foreground" onClick={status === "error" ? () => { void refresh(); } : onList} type="button">
        {status === "error" ? t("Tekrar dene") : t("Botlar listesine dön")}
      </button>
    </Centered>;
  }

  const { title, subtitle } = botTitleFor(agent);
  const { summary } = botRoleFor(agent);
  const apps = connectedApps(agent, skills);
  const prompts = botPromptsFor(agent.id, hasMailApp(agent.skill_ids, skills));
  const behavior = botBehavior(agent, agents);

  async function turnOn() {
    setPending(true);
    setError(null);
    try {
      await setDisabled(agent!, false);
    } catch (cause) {
      setError(cause instanceof Error && cause.message ? cause.message : t("İşlem başarısız oldu."));
    } finally {
      setPending(false);
    }
  }

  return <main className="min-h-0 flex-1 overflow-y-auto px-6 pt-1 pb-10 xl:px-[39px]" data-bot-profile={agent.id}>
    <header className="flex h-8 min-h-8 items-center" style={sidebarCollapsed ? { paddingLeft: APP_TITLEBAR_CONTENT_INSET } : undefined}>
      <nav aria-label={t("Konum")} className="flex min-w-0 items-center gap-2 text-[13px]">
        <button className="shrink-0 text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:underline" onClick={onList} type="button">{t("Botlar")}</button>
        <span className="text-[var(--customize-hint)]">/</span>
        <span className="truncate font-semibold text-foreground">{title}</span>
      </nav>
    </header>
    <div className="mx-auto mt-6 w-full max-w-3xl">
      <div className="flex flex-col items-start gap-6 sm:flex-row sm:items-center">
        <div className={agent.disabled ? "opacity-50" : undefined}><AgentAvatar agent={agent} animated size={160} /></div>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <h1 className="text-[24px] leading-8 font-semibold text-foreground">{title}</h1>
            {agent.disabled && <span className="rounded-full border border-[var(--customize-border)] px-2 py-0.5 text-[12px] text-muted-foreground">{t("Kapalı")}</span>}
          </div>
          {subtitle && <p className="mt-0.5 text-[13px] text-muted-foreground">{subtitle}</p>}
          <p className="mt-3 text-[13px] leading-5 text-muted-foreground">{summary}</p>
          <div className="mt-5 flex flex-wrap gap-2">
            {agent.disabled
              ? <button className={`${BUTTON_BASE} bg-[var(--customize-primary)] text-[var(--customize-primary-ink)] hover:opacity-90`} disabled={pending} onClick={() => void turnOn()} type="button">{t("Aç")}</button>
              : <button className={`${BUTTON_BASE} bg-[var(--customize-primary)] text-[var(--customize-primary-ink)] hover:opacity-90`} onClick={() => onTalk(agent.id)} type="button">{t("Konuş")}</button>}
            <button className={`${BUTTON_BASE} border border-[var(--customize-border)] text-foreground hover:bg-[var(--settings-selected)]`} onClick={() => onSettings(agent.id)} type="button">{t("Ayarlar")}</button>
          </div>
          {error && <p className="mt-2 text-[12px] text-warning" role="status">{error}</p>}
        </div>
      </div>

      {prompts.length > 0 && !agent.disabled && <Section title={t("Ne isteyebilirsin?")}>
        <div className="grid gap-2 sm:grid-cols-2">
          {prompts.map((prompt) => <button className={BOT_PROMPT_BUTTON_CLASS} key={prompt} onClick={() => onTalk(agent.id, prompt)} type="button">{prompt}</button>)}
        </div>
      </Section>}

      <Section title={t("Ulaşabildiği uygulamalar")}>
        {apps.length === 0
          ? <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-dashed border-[var(--customize-border)] px-4 py-3">
            <p className="text-[13px] leading-5 text-muted-foreground">{t("Henüz hiçbir uygulamaya ulaşamıyor. Botun ayarlarındaki “Bağlantılar ve beceriler” sekmesinden uygulama seçebilirsin.")}</p>
            <button className={`${BUTTON_BASE} border border-[var(--customize-border)] text-foreground hover:bg-[var(--settings-selected)]`} onClick={() => onSettings(agent.id)} type="button">{t("Uygulama seç")}</button>
          </div>
          : <ul className="grid gap-2">
            {apps.map((skill) => <li className="flex items-center gap-3 rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] px-3.5 py-2.5" key={skill.id}>
              <span aria-hidden="true" className="flex size-7 shrink-0 items-center justify-center rounded-md bg-white text-[color:var(--primary-foreground)]">{mcpIcon(skill, 16)}</span>
              <span className="min-w-0">
                <span className="block text-[13px] font-medium text-foreground">{appName(skill)}</span>
                <span className="block text-[13px] leading-4 text-muted-foreground">{skill.active ? appNote(skill) : t("Bu uygulama kapalı.")}</span>
              </span>
            </li>)}
          </ul>}
      </Section>

      <Section title={t("Nasıl davranır")}>
        <ul className="grid gap-2">
          {behavior.map((line) => <li className={line.warning
            ? "rounded-xl border border-warning/30 bg-warning/10 px-3.5 py-2.5 text-[13px] leading-5 text-warning"
            : "text-[13px] leading-5 text-muted-foreground"} key={line.text} role={line.warning ? "alert" : undefined}>{line.text}</li>)}
        </ul>
      </Section>
    </div>
  </main>;
}
