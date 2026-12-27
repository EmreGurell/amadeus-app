import { Fragment, useId, useMemo, useState } from "react";
import { Search, Zap } from "@/components/icons";
import { Input } from "@/components/ui/input";
import { AgentNotice } from "@/components/app/customize/agent-dialog-ui";
import { mcpIcon } from "@/components/app/customize/mcp-icon";
import { matchesCustomizeSearch } from "@/components/app/customize/customize-list";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import type { DashboardSkill } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

function AgentSkillRow({ skill, selected, onToggle }: { skill: DashboardSkill; selected: boolean; onToggle: () => void }) {
  return <button aria-checked={selected} aria-label={t("{skillName} seçili", { skillName: skill.name })} className="grid min-h-14 w-full grid-cols-[16px_24px_minmax(0,1fr)] items-center gap-3 rounded-lg px-2 py-2 text-left outline-none hover:bg-[var(--settings-selected)] focus-visible:ring-2 focus-visible:ring-ring" onClick={onToggle} role="checkbox" type="button">
    <span aria-hidden="true" className={`flex size-4 items-center justify-center rounded-[4px] border ${selected ? "border-[var(--customize-accent)] bg-[var(--customize-accent)] text-[var(--customize-primary-ink)]" : "border-[var(--customize-unselected)] bg-transparent"}`}>{selected && <span className="text-[12px] font-bold leading-none">✓</span>}</span>
    {skill.type === "mcp"
      ? <span aria-hidden="true" className="flex size-6 items-center justify-center rounded-md bg-white text-[color:var(--primary-foreground)]">{mcpIcon(skill, 14)}</span>
      : <Zap aria-hidden="true" className="mx-auto size-[18px] text-muted-foreground" strokeWidth={1.6} />}
    <span className="min-w-0">
      <span className="block truncate text-[13px] font-medium text-foreground">{skill.name}{!skill.active && <span className="ml-1 text-[12px] font-normal text-warning">{t("pasif · yalnızca kaldırılabilir")}</span>}</span>
      <span className="block truncate text-[13px] text-muted-foreground">{skill.description}</span>
    </span>
  </button>;
}

export function AgentSkillsStep({ form, skills, status, onChange, onRetry }: {
  form: AgentForm;
  skills: DashboardSkill[];
  status: "loading" | "ready" | "error";
  onChange: (form: AgentForm) => void;
  onRetry: () => void;
}) {
  const groupLabelId = useId();
  const [query, setQuery] = useState("");
  const visible = useMemo(() => skills.filter((skill) => skill.active || form.skillIds.includes(skill.id))
    .filter((skill) => matchesCustomizeSearch(query, skill.name, skill.description, ...skill.tags))
    .sort((a, b) => Number(b.type === "mcp") - Number(a.type === "mcp")), [form.skillIds, query, skills]);
  if (status === "loading") return <AgentNotice>{t("Bağlantılar ve beceriler yükleniyor…")}</AgentNotice>;
  if (status === "error") return <AgentNotice warning>{t("Bağlantılar ve beceriler alınamadı.")}{" "}<button className="underline" onClick={onRetry} type="button">{t("Tekrar dene")}</button></AgentNotice>;
  const toggle = (id: string) => onChange({ ...form, skillIds: form.skillIds.includes(id)
    ? form.skillIds.filter((skillId) => skillId !== id) : [...form.skillIds, id] });
  return <section className="grid gap-3">
    <div className="relative">
      <Search aria-hidden="true" className="absolute top-1/2 left-3 size-4 -translate-y-1/2 text-[var(--customize-hint)]" />
      <Input className="h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] pl-9 text-[13px] text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0" onChange={(event) => setQuery(event.target.value)} onKeyDown={(event) => { if (event.key === "Enter") event.preventDefault(); }} placeholder={t("Bağlantı ya da beceri ara…")} value={query} />
    </div>
    <p className="text-[13px] text-muted-foreground">{t("{skillIdsLength} seçili", { skillIdsLength: form.skillIds.length })}</p>
    <span className="sr-only" id={groupLabelId}>{t("Bağlantı ve beceri atamaları")}</span>
    <div aria-labelledby={groupLabelId} role="group">
      {visible.length === 0 ? <p className="py-4 text-[13px] text-muted-foreground">{query ? t("Eşleşme yok") : t("Aktif bağlantı ya da beceri yok.")}</p>
        : visible.map((skill, index) => <Fragment key={skill.id}>
          {skill.type !== visible[index - 1]?.type && (skill.type === "mcp" || visible[index - 1]?.type === "mcp")
            && <h3 className="pt-3 pb-1 text-[12px] font-medium text-[var(--customize-hint)]">{skill.type === "mcp" ? t("Bağlı uygulamalar") : t("Beceriler")}</h3>}
          <AgentSkillRow onToggle={() => toggle(skill.id)} selected={form.skillIds.includes(skill.id)} skill={skill} />
        </Fragment>)}
    </div>
  </section>;
}
