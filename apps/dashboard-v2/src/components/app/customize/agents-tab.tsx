import { useState } from "react";
import { Plus } from "@/components/icons";
import { BotCard, connectedApps } from "@/components/app/customize/bot-card";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { BotTemplateDialog } from "@/components/app/customize/bot-template-dialog";
import { CustomizeListError, CustomizeListMessage, CustomizeSection, matchesCustomizeSearch } from "@/components/app/customize/customize-list";
import type { AgentEditorRoute } from "@/components/app/customize/types";
import { useAgentsAdmin, type AdminAgent } from "@/hooks/use-agents-admin";
import { useSkills } from "@/hooks/use-skills";
import { botGroupFor, botGroupOrder, botRoleFor, botTitleFor, type BotGroup } from "@/lib/bot-roles";
import { t } from "@amadeus/chat-core/i18n";

const GROUPS: { id: BotGroup; title: string; hint: string }[] = [
  { id: "mine", title: t("Senin botların"), hint: t("Kendi kurduğun botlar.") },
  { id: "daily", title: t("Günlük işler"), hint: t("Araştırma, yazı ve günlük işlerinde yardım eder.") },
  { id: "software", title: t("Yazılım ekibi"), hint: t("Kod yazan, denetleyen ve yayına alan ekip.") },
];

const GRID = "grid grid-cols-1 gap-3 min-[760px]:grid-cols-2 min-[1120px]:grid-cols-3";

export function AgentsTab({ query, onOpenAgent, onTalk }: {
  query: string;
  onOpenAgent: (editor: AgentEditorRoute) => void;
  onTalk: (agentId: string, text?: string) => void;
}) {
  const { env, available } = useBotEnvironment();
  const { agents, status, setDisabled, remove, refresh } = useAgentsAdmin(env);
  const { skills } = useSkills(env);
  const [chooserOpen, setChooserOpen] = useState(false);
  const searching = query.trim() !== "";
  const filtered = agents.filter((agent) => matchesCustomizeSearch(
    query, agent.name, agent.persona, agent.id, botRoleFor(agent).role, botTitleFor(agent).title,
  ));

  if (!available) return <CustomizeListMessage>{t("Bu sunucu kayıtlı değil ya da girişi kapalı. Başka bir ortam seç ya da Sunucular sayfasından giriş yap.")}</CustomizeListMessage>;
  if (status === "loading") return <CustomizeListMessage>{t("Yükleniyor…")}</CustomizeListMessage>;
  if (status === "error") return <CustomizeListError onRetry={() => void refresh()}>{t("Botlar yüklenemedi.")}</CustomizeListError>;

  const inGroup = (group: BotGroup): AdminAgent[] => {
    const rows = filtered.filter((agent) => botGroupFor(agent) === group);
    return group === "mine" ? rows : [...rows].sort((a, b) => botGroupOrder(a) - botGroupOrder(b));
  };
  const visible = GROUPS.map((group) => ({ ...group, rows: inGroup(group.id) }))
    .filter((group) => group.rows.length > 0 || (group.id === "mine" && !searching));

  return (
    <>
      <CustomizeSection action={<button className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] bg-[var(--settings-selected)] px-4 text-[12px] font-medium text-foreground transition-colors hover:bg-[var(--customize-selected)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" onClick={() => setChooserOpen(true)} type="button"><Plus aria-hidden="true" className="size-3.5" />{t("Bot ekle")}</button>} count={agents.length} title={t("Tüm botlar")}>
        {filtered.length === 0 && searching ? <CustomizeListMessage>{t("Sonuç yok")}</CustomizeListMessage>
          : <div className="grid gap-8">
            {visible.map((group) => (
              <section aria-labelledby={`bots-group-${group.id}`} data-bot-group={group.id} key={group.id}>
                {/* A heading over the only group repeats the page's own title; it stays for screen readers. */}
                <h3 className={visible.length > 1 ? "text-[14px] leading-5 font-medium text-foreground" : "sr-only"} id={`bots-group-${group.id}`}>{group.title}</h3>
                {visible.length > 1 && <p className="mb-3 text-[13px] leading-5 text-muted-foreground">{group.hint}</p>}
                <div className={GRID}>
                  {group.rows.length === 0 && <button
                    className="flex min-h-[118px] flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--customize-border)] p-4 text-center text-muted-foreground transition-colors hover:bg-[var(--settings-selected)] hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    onClick={() => setChooserOpen(true)}
                    type="button"
                  >
                    <Plus aria-hidden="true" className="size-5" />
                    <span className="text-[13px] font-medium">{t("İlk botunu ekle")}</span>
                    <span className="text-[12px]">{t("Hazır bir rolle başla ya da boş bir bot oluştur.")}</span>
                  </button>}
                  {group.rows.map((agent) => (
                    <BotCard
                      agent={agent}
                      apps={connectedApps(agent, skills)}
                      key={agent.id}
                      onOpen={() => onOpenAgent({ mode: "profile", id: agent.id })}
                      onRemove={() => remove(agent)}
                      onSettings={() => onOpenAgent({ mode: "edit", id: agent.id })}
                      onTalk={() => onTalk(agent.id)}
                      onToggle={(enabled) => setDisabled(agent, !enabled)}
                    />
                  ))}
                </div>
              </section>
            ))}
          </div>}
      </CustomizeSection>
      <BotTemplateDialog onChoose={onOpenAgent} onOpenChange={setChooserOpen} open={chooserOpen} />
    </>
  );
}
