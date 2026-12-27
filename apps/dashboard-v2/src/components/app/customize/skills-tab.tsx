import { useState } from "react";
import { Zap } from "@/components/icons";
import { EMPTY_PRIMARY, EMPTY_SECONDARY, EmptyState } from "@/components/app/empty-state";
import { CustomizeListError, CustomizeListMessage, CustomizeSection, matchesCustomizeSearch, ShowMoreRows } from "@/components/app/customize/customize-list";
import { CustomizeCard } from "@/components/app/customize/customize-card";
import { STORE_GRID } from "@/components/app/customize/store-tab";
import { PluginsSection } from "@/components/app/customize/plugins-section";
import { SkillDialog } from "@/components/app/customize/skill-dialog";
import { SkillSuggestions } from "@/components/app/customize/skill-suggestions";
import { usePlugins } from "@/hooks/use-plugins";
import { useSkills } from "@/hooks/use-skills";
import type { DashboardPlugin, DashboardSkill } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

function sourceLabel(skill: DashboardSkill): string {
  if (skill.repo_url) {
    try {
      const url = new URL(skill.repo_url);
      const parts = url.pathname.split("/").filter(Boolean);
      if (parts.length >= 2) return `${parts[0]}/${parts[1].replace(/\.git$/, "")}`;
    } catch {
      return skill.source === "github" ? "GitHub" : t("Kendi yazdığım");
    }
  }
  return skill.source === "github" ? "GitHub" : t("Kendi yazdığım");
}

function warningLabel(skill: DashboardSkill): string | undefined {
  const warnings = [
    skill.cleanup_failed ? t("Temizlik başarısız") : "",
    !skill.gateway_synced ? t("Henüz eşitlenmedi") : "",
  ].filter(Boolean);
  return warnings.length > 0 ? warnings.join(" · ") : undefined;
}

/** The skills and plugins that are here. `limit` shows the first few and a way to see the rest. */
export function SkillsTab({ query, limit, onOpenStore }: { query: string; limit?: number; onOpenStore?: () => void }) {
  const { skills, status, toggleActive, remove, refresh } = useSkills();
  const [expanded, setExpanded] = useState(false);
  const [dialogOpen, setDialogOpen] = useState(false);
  const { plugins, refresh: refreshPlugins, setActive: setPluginActive, remove: removePlugin } = usePlugins();
  const [editingSkill, setEditingSkill] = useState<DashboardSkill | undefined>();
  const promptSkills = skills.filter((skill) => skill.type === "prompt");
  const filtered = promptSkills.filter((skill) => matchesCustomizeSearch(query, skill.name, skill.description));
  const visible = expanded || query.trim() ? filtered : filtered.slice(0, limit);
  const openCreate = () => { setEditingSkill(undefined); setDialogOpen(true); };
  const openEdit = (skill: DashboardSkill) => { setEditingSkill(skill); setDialogOpen(true); };
  const refreshAfterSave = async () => { await refresh(); };
  // A plugin change moves its skills too, so both lists are read again.
  const refreshBoth = async () => { await Promise.all([refresh(), refreshPlugins()]); };
  const changePlugin = async (change: Promise<void>) => { try { await change; } finally { await refreshBoth(); } };
  const pluginNote = (skill: DashboardSkill) => {
    const plugin = plugins.find((row: DashboardPlugin) => row.id === skill.plugin_id);
    return plugin ? t(" · eklenti: {pluginName}", { pluginName: plugin.name }) : "";
  };

  if (status === "loading") return <CustomizeListMessage>{t("Yükleniyor…")}</CustomizeListMessage>;
  if (status === "error") return <CustomizeListError onRetry={() => void refresh()}>{t("Beceriler yüklenemedi.")}</CustomizeListError>;

  return (
    <>
    <SkillSuggestions onSkillSaved={refreshAfterSave} />
    <CustomizeSection count={promptSkills.length} title={t("Beceriler")}>
      {promptSkills.length === 0 ? <EmptyState icon={Zap} title={t("Henüz beceri yok")} action={<>
          <button className={EMPTY_PRIMARY} onClick={openCreate} type="button">{t("Beceri yaz")}</button>
          {onOpenStore && <button className={EMPTY_SECONDARY} onClick={onOpenStore} type="button">{t("Mağazaya bak")}</button>}
        </>}>{t("Beceri, bota bir işin nasıl yapılacağını öğreten kısa bir tariftir. Örneğin “haftalık raporu şu başlıklarla yaz”. Bir kez yazarsın, seçtiğin botlar hep öyle yapar.")}</EmptyState>
        : filtered.length === 0 ? <CustomizeListMessage>{t("Sonuç yok")}</CustomizeListMessage>
          : <>
            <ul className={STORE_GRID}>{visible.map((skill) => (
              <CustomizeCard
                checked={skill.active}
                icon={<Zap aria-hidden="true" size={18} strokeWidth={1.5} />}
                key={skill.id}
                onEdit={() => openEdit(skill)}
                onRemove={() => remove(skill)}
                onToggle={(active) => toggleActive(skill, active)}
                note={`${sourceLabel(skill)}${pluginNote(skill)}`}
                subtitle={skill.description || t("Açıklama yok")}
                title={skill.name}
                toggleLabel={t("{name} etkin", { name: skill.name })}
                warning={warningLabel(skill)}
              />
            ))}</ul>
            <ShowMoreRows expanded={expanded && !query.trim() && limit !== undefined && filtered.length > limit} onToggle={() => setExpanded((value) => !value)} remaining={filtered.length - visible.length} />
      </>}
    </CustomizeSection>
    <PluginsSection onChanged={refreshBoth} onRemove={(plugin) => changePlugin(removePlugin(plugin))} onToggle={(plugin, active) => changePlugin(setPluginActive(plugin, active))} plugins={plugins.filter((plugin) => matchesCustomizeSearch(query, plugin.name))} />
    <SkillDialog onOpenChange={setDialogOpen} onSaved={refreshAfterSave} open={dialogOpen} skill={editingSkill} />
    </>
  );
}
