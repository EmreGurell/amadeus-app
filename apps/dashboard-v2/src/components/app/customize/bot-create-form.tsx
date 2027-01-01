import { useEffect, useMemo, useState, type FormEvent } from "react";
import { LoaderCircle } from "@/components/icons";
import { AgentField, AgentNotice, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import { APP_TITLEBAR_CONTENT_INSET } from "@/components/app/app-titlebar-layout";
import { agentFormFrom } from "@/components/app/customize/agent-dialog-types";
import { apiErrorText, validationIssue } from "@/components/app/customize/agent-dialog-helpers";
import { saveAgentWithSkills } from "@/components/app/customize/agent-save-flow";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { mcpIcon } from "@/components/app/customize/mcp-icon";
import type { AgentEditorRoute, AgentLeave, BotDraft } from "@/components/app/customize/types";
import { useAgentModelCatalog } from "@/components/app/customize/use-agent-model-catalog";
import { useModelPickerCatalog } from "@/components/app/model-picker";
import { Textarea } from "@/components/ui/textarea";
import { useAgentsAdmin, type AdminAgent } from "@/hooks/use-agents-admin";
import { useSkills } from "@/hooks/use-skills";
import { announceAgentsChanged } from "@/lib/agent-events";
import { ASK_TEXT, appName, appNote } from "@/lib/bot-behavior";
import { botPortrait } from "@/lib/bot-portraits";
import { BLANK_BOT_PERSONA, botTemplateById, matchTemplateConnectors, modelToPrefill, personaWithMailRules, slugifyBotId, uniqueBotId, type BotTemplateId } from "@/lib/bot-templates";
import { isNativeOnlyBrand } from "@/lib/provider-brands";
import { t } from "@amadeus/chat-core/i18n";

const BUTTON_BASE = "inline-flex h-9 items-center justify-center gap-1.5 rounded-lg px-5 text-[13px] font-semibold transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50";

// The short way to a new bot: a name, what it should do, which apps it may reach. The rest stays as the template has it
// (it asks before acting); "Ayrıntılı ayarlar" hands what was typed to the full editor.
export function BotCreateForm({ templateId, draft: carried, sidebarCollapsed = false, onDirtyChange, onLeave, onOpenAgent }: {
  templateId?: BotTemplateId;
  // What was typed before "Ayrıntılı ayarlar", handed back when the user returns from it.
  draft?: BotDraft;
  sidebarCollapsed?: boolean;
  onDirtyChange: (dirty: boolean) => void;
  onLeave: (leave?: AgentLeave) => void;
  onOpenAgent: (editor: AgentEditorRoute) => void;
}) {
  const template = botTemplateById(templateId);
  const { env, available } = useBotEnvironment();
  const { agents, status: agentsStatus, refresh } = useAgentsAdmin(env);
  const { skills, status: skillsStatus, refresh: refreshSkills } = useSkills(env);
  const catalog = useModelPickerCatalog(env);
  const brand = template?.brand ?? "claude";
  const account = catalog.accounts.find((item) => item.brand === brand && item.active)?.id ?? "";
  const modelCatalog = useAgentModelCatalog(true, brand, account, true, isNativeOnlyBrand(brand, catalog.providers), env);
  const [name, setName] = useState(carried?.name ?? template?.name ?? "");
  const [task, setTask] = useState(carried?.task ?? template?.task ?? "");
  // Until the user touches the list, it is what the template asks for.
  const [picked, setPicked] = useState<string[] | null>(carried?.skillIds ?? null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [created, setCreated] = useState<AdminAgent>();
  const [assigned, setAssigned] = useState<string[]>([]);

  const apps = useMemo(() => skills.filter((skill) => skill.type === "mcp" && skill.active), [skills]);
  const match = useMemo(
    () => template && skillsStatus === "ready" ? matchTemplateConnectors(template, skills) : null,
    [skills, skillsStatus, template],
  );
  const skillIds = picked ?? match?.skillIds ?? [];
  // Coming back from the detailed editor, what was typed still counts as unsaved.
  useEffect(() => { if (carried) onDirtyChange(true); }, []); // eslint-disable-line react-hooks/exhaustive-deps
  const takenIds = agents.map((row) => row.id);
  const modelLoading = template !== undefined && (!catalog.loaded || (account !== "" && (modelCatalog.state === "idle" || modelCatalog.state === "loading")));
  const model = template && modelCatalog.state === "ready" && brand === template.brand
    ? modelToPrefill(template, "", false, modelCatalog.models) ?? "" : "";
  // A template's model the loaded catalogue lacks falls back to the default, and the form says so.
  const modelFallback = template !== undefined && !created && !modelLoading && model === "";
  const blockedHint = skillsStatus === "loading" ? t("Uygulamalar yükleniyor, bitince oluşturabilirsin.")
    : skillsStatus === "error" ? t("Uygulamalar alınamadı. Tekrar deneyip öyle oluştur.")
      : modelLoading ? t("Model listesi yükleniyor, bitince oluşturabilirsin.") : null;

  function draft(): BotDraft {
    const id = created?.id ?? (template ? uniqueBotId(template.agentId, takenIds) : uniqueBotId(slugifyBotId(name), takenIds));
    return {
      id, name: name.trim(), task: task.trim(), skillIds,
      persona: personaWithMailRules(template?.persona ?? BLANK_BOT_PERSONA, skillIds, skills),
    };
  }

  function toggle(id: string) {
    setPicked(skillIds.includes(id) ? skillIds.filter((item) => item !== id) : [...skillIds, id]);
    onDirtyChange(true);
  }

  async function handleSave(event: FormEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    if (busy || blockedHint) return;
    // Nothing is sent when the server is gone; what was typed stays.
    if (!available) { setError(t("Bu sunucu kayıtlı değil ya da girişi kapalı. Başka bir ortam seç ya da Sunucular sayfasından giriş yap.")); return; }
    const values = draft();
    if (!values.name) { setError(t("Bir ad yaz.")); return; }
    if (!values.task) { setError(t("Botun ne yapacağını yaz.")); return; }
    if (!values.id) { setError(t("Ad için en az bir harf ya da rakam kullan.")); return; }
    const form = { ...agentFormFrom(created), ...values, brand, model: created?.model ?? model, approvalMode: "ask" as const };
    const issue = validationIssue(form, created === undefined, catalog.loaded, catalog.providers, catalog.accounts);
    if (issue) { setError(issue.message); return; }
    setBusy(true);
    setError(null);
    try {
      // After a partial failure the bot exists: save onto it and assign only what is still missing.
      const saved = await saveAgentWithSkills({ target: created, form, originalSkillIds: assigned, env });
      setCreated(saved.agent);
      if (saved.stopped) return;
      setAssigned(saved.skillIds);
      await refresh();
      announceAgentsChanged();
      if (saved.failures.length > 0) {
        setError(t("Bot oluşturuldu ama bazı uygulamalar bağlanamadı: {failures}. Tekrar dene'ye basarak yeniden deneyebilirsin.", { failures: saved.failures.join(" · ") }));
        return;
      }
      onDirtyChange(false);
      onLeave({ saved: true, id: saved.agent.id });
    } catch (cause) {
      setError(apiErrorText(cause));
    } finally {
      setBusy(false);
    }
  }

  function openDetailed() {
    if (created) {
      onDirtyChange(false);
      onOpenAgent({ mode: "edit", id: created.id, from: "profile" });
    } else onOpenAgent({ mode: "create", ...(template ? { template: template.id } : {}), detailed: draft() });
  }

  function leave(toList: boolean) {
    if (busy) return;
    onDirtyChange(false);
    onLeave(created ? { saved: true, id: created.id } : toList ? { toList: true } : undefined);
  }

  if (agentsStatus === "loading" && agents.length === 0) {
    return <main className="flex min-h-0 flex-1 items-center justify-center text-[13px] text-muted-foreground">{t("Yükleniyor…")}</main>;
  }
  if (agentsStatus === "error" && agents.length === 0) {
    return <main className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 text-[13px] text-muted-foreground"><p>{t("Bot listesi alınamadı.")}</p><button className="rounded-lg border border-[var(--customize-border)] px-4 py-2 text-foreground" onClick={() => { void refresh(); }} type="button">{t("Tekrar dene")}</button></main>;
  }

  return <main className="min-h-0 flex-1 overflow-y-auto px-6 pt-1 pb-10 xl:px-[39px]" data-bot-create="">
    <header className="flex h-8 min-h-8 items-center justify-between gap-4" style={sidebarCollapsed ? { paddingLeft: APP_TITLEBAR_CONTENT_INSET } : undefined}>
      <nav aria-label={t("Konum")} className="flex min-w-0 items-center gap-2 text-[13px]">
        <button className="shrink-0 text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:underline" onClick={() => leave(true)} type="button">{t("Botlar")}</button>
        <span className="text-[var(--customize-hint)]">/</span>
        <span className="truncate font-semibold text-foreground">{name.trim() || t("Yeni bot")}</span>
      </nav>
    </header>
    <form className="mx-auto mt-6 grid w-full max-w-2xl gap-6" noValidate onSubmit={(event) => void handleSave(event)}>
      <fieldset className="m-0 grid min-w-0 gap-6 border-0 p-0" disabled={busy}>
        <div className="flex items-center gap-5">
          <img alt="" className="size-24 shrink-0 rounded-xl object-cover" draggable={false} src={botPortrait(template?.agentId ?? "new-agent")} />
          <div className="min-w-0">
            <h1 className="text-[18px] leading-6 font-semibold text-foreground">{template ? template.name : t("Boş bot")}</h1>
            <p className="mt-1 text-[13px] leading-5 text-muted-foreground">{template ? template.summary : t("Ne yapacağını kendin yazarsın.")}</p>
          </div>
        </div>
        <AgentField label={t("Adı")}>
          <input autoComplete="off" className={`w-full ${agentControlClassName()}`} maxLength={80} onChange={(event) => { setName(event.target.value); setError(null); onDirtyChange(true); }} value={name} />
        </AgentField>
        <AgentField label={t("Ne yapsın?")}>
          <Textarea className="min-h-40 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2 text-[13px] leading-5 text-foreground focus-visible:ring-0" onChange={(event) => { setTask(event.target.value); setError(null); onDirtyChange(true); }} rows={template ? 9 : 5} value={task} />
        </AgentField>
        <AgentField label={t("Hangi uygulamalara ulaşsın?")} mode="group">
          {skillsStatus === "loading" ? <AgentNotice>{t("Uygulamalar yükleniyor…")}</AgentNotice>
            : skillsStatus === "error" ? <AgentNotice warning>{t("Uygulamalar alınamadı.")}{" "}<button className="underline" onClick={() => { void refreshSkills(); }} type="button">{t("Tekrar dene")}</button></AgentNotice>
              : apps.length === 0 ? <AgentNotice>{t("Henüz bağlı bir uygulama yok. Özelleştir sayfasındaki Mağaza'dan ekleyebilirsin.")}</AgentNotice>
                : <ul className="grid gap-1.5">
                  {apps.map((skill) => <li key={skill.id}>
                    <label className="flex cursor-pointer items-center gap-3 rounded-lg border border-[var(--customize-divider)] px-3 py-2 hover:bg-[var(--settings-selected)] focus-within:ring-2 focus-within:ring-ring">
                      <input checked={skillIds.includes(skill.id)} className="size-4 shrink-0 accent-[var(--customize-accent)]" onChange={() => toggle(skill.id)} type="checkbox" />
                      <span aria-hidden="true" className="flex size-6 shrink-0 items-center justify-center rounded-md bg-white text-[color:var(--primary-foreground)]">{mcpIcon(skill, 14)}</span>
                      <span className="min-w-0">
                        <span className="block text-[13px] font-medium text-foreground">{appName(skill)}</span>
                        <span className="block text-[13px] leading-4 text-muted-foreground">{appNote(skill)}</span>
                      </span>
                    </label>
                  </li>)}
                </ul>}
          {match && match.missing.length > 0 && <div className="mt-2" data-template-missing=""><AgentNotice>{t("Bu bot şunlarla daha iyi çalışır: {missing}. Özelleştir sayfasındaki Mağaza'dan ekleyebilirsin.", { missing: match.missing.join(", ") })}</AgentNotice></div>}
        </AgentField>
        <p className="text-[13px] leading-5 text-muted-foreground">{ASK_TEXT}</p>
        {modelFallback && <p className="text-[13px] leading-5 text-muted-foreground" data-model-fallback="">{t("Şablonun önerdiği model bulunamadı, varsayılan model kullanılacak.")}</p>}
        {blockedHint && <p className="text-[13px] leading-5 text-muted-foreground" data-create-blocked="">{blockedHint}</p>}
        {error && <p className="rounded-lg border border-warning/30 bg-warning/10 px-3 py-2.5 text-[13px] leading-5 text-warning" role="alert">{error}</p>}
        <div className="flex flex-wrap gap-2">
          <button className={`${BUTTON_BASE} bg-[var(--customize-primary)] text-[var(--customize-primary-ink)] hover:opacity-90`} disabled={blockedHint !== null} type="submit">{busy && <LoaderCircle aria-hidden="true" className="size-3.5 animate-spin" />}{created ? t("Tekrar dene") : t("Botu oluştur")}</button>
          <button className={`${BUTTON_BASE} border border-[var(--customize-border)] text-foreground hover:bg-[var(--settings-selected)]`} disabled={skillsStatus !== "ready"} onClick={openDetailed} type="button">{t("Ayrıntılı ayarlar")}</button>
          <button className={`${BUTTON_BASE} text-muted-foreground hover:text-foreground`} onClick={() => leave(false)} type="button">{t("Vazgeç")}</button>
        </div>
      </fieldset>
    </form>
  </main>;
}
