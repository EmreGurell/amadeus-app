import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { LoaderCircle } from "@/components/icons";
import { invoke } from "@tauri-apps/api/core";
import { AgentAvatarStep } from "@/components/app/customize/agent-avatar-step";
import { CREATE_STEPS, CreateStepFooter, CreateStepHeading, CreateStepper, CreateSummary, createStepIndex, type AgentEditorTab } from "@/components/app/customize/agent-create-steps";
import { AgentIdentityStep } from "@/components/app/customize/agent-identity-step";
import { AgentPermissionsList } from "@/components/app/customize/agent-permissions-list";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { LOCAL_ENV } from "@/lib/connection-client";
import { AgentApprovalMode } from "@/components/app/customize/agent-approval-mode";
import { AgentNotice } from "@/components/app/customize/agent-dialog-ui";
import { AgentPolicyStep } from "@/components/app/customize/agent-policy-step";
import { AgentRuntimeStep } from "@/components/app/customize/agent-runtime-step";
import { AgentSkillsStep } from "@/components/app/customize/agent-skills-step";
import { AgentWorkspaceStep } from "@/components/app/customize/agent-workspace-step";
import { AgentEditorPreview } from "@/components/app/customize/agent-editor-preview";
import { APP_TITLEBAR_CONTENT_INSET } from "@/components/app/app-titlebar-layout";
import { useConfirm } from "@/components/app/confirm-dialog";
import { agentFormFrom, type AgentForm } from "@/components/app/customize/agent-dialog-types";
import { apiErrorText, validationIssue } from "@/components/app/customize/agent-dialog-helpers";
import { saveAgentWithSkills } from "@/components/app/customize/agent-save-flow";
import { invalidateAgentAvatar } from "@/components/app/agent-avatar";
import { isNativeOnlyBrand } from "@/lib/provider-brands";
import { useAgentModelCatalog } from "@/components/app/customize/use-agent-model-catalog";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { useAgentsAdmin } from "@/hooks/use-agents-admin";
import { useSkills } from "@/hooks/use-skills";
import { deleteAgentAvatar, putAgentAvatar, type AvatarLibraryEntry, type DashboardSkill, type ModelCatalogEntry, type StoredAvatar } from "@/lib/api";
import { useModelPickerCatalog } from "@/components/app/model-picker";
import type { AgentEditorRoute, AgentLeave } from "@/components/app/customize/types";
import { announceAgentsChanged } from "@/lib/agent-events";
import { agentFor } from "@/lib/brand-agent";
import { botTemplateById, matchTemplateConnectors, modelToPrefill, slugifyBotId, uniqueBotId } from "@/lib/bot-templates";
import { t } from "@amadeus/chat-core/i18n";

const EDITOR_TABS: { id: AgentEditorTab; label: string }[] = [
  { id: "identity", label: t("Kimlik") },
  { id: "work", label: t("Çalışma") },
  { id: "permissions", label: t("İzinler") },
  { id: "skills", label: t("Bağlantılar ve beceriler") },
  { id: "avatar", label: t("Avatar") },
];

function StepContent({ id, form, create, agent, agents, skills, skillsStatus, providers, accounts, models, catalogState, catalogError, providersReady, avatar, library, avatarLoading, avatarError, avatarStorageAvailable, avatarStorageUnavailableMessage, onChange, onChangeAvatar, onAvatarChange, onRetrySkills, onRetryCatalog, onRetryProviders, onSaveToLibrary, onRemoveFromLibrary }: {
  id: AgentEditorTab;
  form: AgentForm;
  create: boolean;
  agent?: AdminAgent;
  agents: AdminAgent[];
  skills: DashboardSkill[];
  skillsStatus: "loading" | "ready" | "error";
  providers: ReturnType<typeof useModelPickerCatalog>["providers"];
  accounts: ReturnType<typeof useModelPickerCatalog>["accounts"];
  models: ModelCatalogEntry[];
  catalogState: "idle" | "loading" | "ready" | "error";
  catalogError: string | null;
  providersReady: boolean;
  avatar: StoredAvatar | null;
  library: AvatarLibraryEntry[];
  avatarLoading: boolean;
  avatarError: string | null;
  avatarStorageAvailable: boolean;
  avatarStorageUnavailableMessage: string | null;
  onChange: (form: AgentForm) => void;
  onChangeAvatar: () => void;
  onAvatarChange: (avatar: StoredAvatar | null) => void;
  onRetrySkills: () => void;
  onRetryCatalog: () => void;
  onRetryProviders: () => void;
  onSaveToLibrary: (definition: unknown) => Promise<void>;
  onRemoveFromLibrary: (entry: AvatarLibraryEntry) => void;
}) {
  if (id === "identity") return <AgentIdentityStep agent={agent} avatar={avatar} avatarStorageAvailable={avatarStorageAvailable} create={create} form={form} onChange={onChange} onChangeAvatar={onChangeAvatar} />;
  if (id === "work") return <AgentRuntimeStep accounts={accounts} catalogError={catalogError} catalogState={catalogState} form={form} models={models} onChange={onChange} onRetryCatalog={onRetryCatalog} onRetryProviders={onRetryProviders} providers={providers} providersReady={providersReady} />;
  if (id === "permissions") return <div className="grid gap-7">
    <AgentApprovalMode form={form} onChange={onChange} />
    <div className="h-px bg-[var(--customize-divider)]" />
    <AgentWorkspaceStep form={form} onChange={onChange} />
    <div className="h-px bg-[var(--customize-divider)]" />
    <AgentPolicyStep agents={agents} form={form} onChange={onChange} />
    {!create && agent && <>
      <div className="h-px bg-[var(--customize-divider)]" />
      <AgentPermissionsList agentId={agent.id} agentName={agent.name} />
    </>}
  </div>;
  if (id === "avatar") return <AgentAvatarStep agentId={form.id || agent?.id || ""} agentName={form.name} avatar={avatar} error={avatarError} library={library} loading={avatarLoading} onAvatarChange={onAvatarChange} onRemoveFromLibrary={onRemoveFromLibrary} onSaveToLibrary={onSaveToLibrary} storageAvailable={avatarStorageAvailable} storageUnavailableMessage={avatarStorageUnavailableMessage} />;
  return <AgentSkillsStep form={form} onChange={onChange} onRetry={onRetrySkills} skills={skills} status={skillsStatus} />;
}

function editorTabForIssue(step: string): AgentEditorTab {
  if (step === "instructions") return "identity";
  if (step === "runtime" || step === "advanced") return "work";
  if (step === "workspace" || step === "policy") return "permissions";
  if (step === "skills") return "skills";
  return "identity";
}

export function AgentEditorPage({ editor, onNavigateToList, onDirtyChange, sidebarCollapsed = false }: {
  editor: AgentEditorRoute;
  sidebarCollapsed?: boolean;
  onNavigateToList: (leave?: AgentLeave) => void;
  onDirtyChange: (dirty: boolean) => void;
}) {
  const confirm = useConfirm();
  const create = editor.mode === "create";
  const agentId = create ? undefined : editor.id;
  const template = create ? botTemplateById(editor.template) : undefined;
  const carried = create ? editor.detailed : undefined;
  const { env, available } = useBotEnvironment();
  const remote = env !== LOCAL_ENV;
  const editorKey = create ? `create:${env}:${editor.template ?? ""}` : `edit:${env}:${editor.id}`;
  const { agents, status: agentsStatus, refresh } = useAgentsAdmin(env);
  const agent = agentId === undefined ? undefined : agents.find((row) => row.id === agentId);
  // A template's id must not collide with a bot that exists, so it waits for the list.
  const resolved = agentsStatus !== "loading";
  const agentMissing = !create && resolved && !agent;
  // A new bot needs the list too (its id must not be taken); a later failed refresh must not hide a form being filled.
  const listFailed = agentsStatus === "error" && (!create || agents.length === 0);
  const catalog = useModelPickerCatalog(env);
  const skillState = useSkills(env);
  const [form, setForm] = useState<AgentForm>(() => agentFormFrom());
  const [createdAgent, setCreatedAgent] = useState<AdminAgent>();
  const [activeTab, setActiveTab] = useState<AgentEditorTab>("identity");
  // A new bot is made step by step. Once it exists (a save that finished only partly) the rest is an edit: tabs and Kaydet.
  const [guided, setGuided] = useState(create);
  const [reachedStep, setReachedStep] = useState(0);
  const [avatar, setAvatar] = useState<StoredAvatar | null>(null);
  const [avatarDirty, setAvatarDirty] = useState(false);
  const [avatarLoading, setAvatarLoading] = useState(false);
  const [avatarStorageAvailable, setAvatarStorageAvailable] = useState<boolean | null>(null);
  const [avatarStorageUnavailableMessage, setAvatarStorageUnavailableMessage] = useState<string | null>(null);
  const [avatarLibrary, setAvatarLibrary] = useState<AvatarLibraryEntry[]>([]);
  const [avatarLibraryLoading, setAvatarLibraryLoading] = useState(true);
  const [avatarError, setAvatarError] = useState<string | null>(null);
  const [originalSkillIds, setOriginalSkillIds] = useState<string[]>([]);
  const [readyKey, setReadyKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showValidation, setShowValidation] = useState(false);
  const sessionAgentId = useRef<string | null>(null);
  const avatarEditRevision = useRef(0);
  const baselineForm = useRef("");
  const idTouched = useRef(false);
  const modelTouched = useRef(false);
  const templateSkillsApplied = useRef(false);
  const templateModelApplied = useRef(false);
  const canCreate = create && !createdAgent;
  const saveTarget = agent ?? createdAgent;
  const modelAccount = form.accountId || catalog.accounts.find((account) => account.brand === form.brand && account.active)?.id || "";
  const modelAccountActive = !form.accountId || catalog.accounts.some((account) => account.id === form.accountId && account.brand === form.brand && account.active);
  const nativeOnly = isNativeOnlyBrand(form.brand, catalog.providers);
  const modelCatalog = useAgentModelCatalog(true, form.brand, modelAccount, modelAccountActive, nativeOnly, env);

  useEffect(() => {
    // A server keeps its own avatars; this computer's avatar folder is not used for its bots.
    if (remote) {
      setAvatarStorageAvailable(true);
      setAvatarStorageUnavailableMessage(null);
      return;
    }
    let live = true;
    void invoke<boolean>("avatar_storage_available").then((available) => {
      if (!live) return;
      setAvatarStorageAvailable(available);
      setAvatarStorageUnavailableMessage(available ? null : t("Avatar kaydetme Windows'ta henüz yok."));
    }).catch((cause: unknown) => {
      if (!live) return;
      setAvatarStorageAvailable(false);
      setAvatarStorageUnavailableMessage(t("Avatar saklama desteği alınamadı: ") + apiErrorText(cause));
    });
    return () => {
      live = false;
    };
  }, [remote]);

  useEffect(() => {
    if (!resolved || listFailed || agentMissing) return;
    if (sessionAgentId.current === editorKey) return;
    sessionAgentId.current = editorKey;
    setCreatedAgent(undefined);
    const initial = agentFormFrom(agent);
    idTouched.current = false;
    modelTouched.current = false;
    templateSkillsApplied.current = false;
    templateModelApplied.current = false;
    if (template) {
      Object.assign(initial, {
        name: template.name, id: uniqueBotId(template.agentId, agents.map((row) => row.id)),
        persona: template.persona, task: template.task, brand: template.brand, approvalMode: template.approvalMode,
      });
    }
    const pristine = JSON.stringify(initial);
    // What the short form already collected travels along; it is unsaved, so the editor starts dirty.
    if (carried) {
      Object.assign(initial, { ...carried, skillIds: [...carried.skillIds] });
      templateSkillsApplied.current = true;
      idTouched.current = template !== undefined;
    }
    setForm(initial);
    setAvatar(null);
    setAvatarDirty(false);
    setAvatarError(null);
    baselineForm.current = pristine;
    setOriginalSkillIds([...(agent?.skill_ids ?? [])]);
    setActiveTab("identity");
    setGuided(create);
    setReachedStep(0);
    setError(null);
    setShowValidation(false);
    setReadyKey(editorKey);
    onDirtyChange(carried !== undefined);
  }, [agent, agentMissing, agents, carried, editorKey, listFailed, onDirtyChange, resolved, template]);

  const templateMatch = useMemo(
    () => template && skillState.status === "ready" ? matchTemplateConnectors(template, skillState.skills) : null,
    [skillState.skills, skillState.status, template],
  );

  // The template's connectors and model arrive once the lists load; the saved baseline moves with them, so an
  // untouched template is not "unsaved".
  useEffect(() => {
    if (!templateMatch || readyKey !== editorKey || templateSkillsApplied.current) return;
    templateSkillsApplied.current = true;
    if (templateMatch.skillIds.length === 0) return;
    baselineForm.current = JSON.stringify({ ...JSON.parse(baselineForm.current) as AgentForm, skillIds: templateMatch.skillIds });
    setForm((current) => ({ ...current, skillIds: [...new Set([...current.skillIds, ...templateMatch.skillIds])] }));
  }, [editorKey, readyKey, templateMatch]);

  useEffect(() => {
    if (!template || readyKey !== editorKey || templateModelApplied.current || modelCatalog.state !== "ready") return;
    templateModelApplied.current = true;
    const model = form.brand === template.brand ? modelToPrefill(template, form.model, modelTouched.current, modelCatalog.models) : null;
    if (!model) return;
    baselineForm.current = JSON.stringify({ ...JSON.parse(baselineForm.current) as AgentForm, model });
    setForm((current) => ({ ...current, model }));
  }, [editorKey, form.brand, form.model, modelCatalog.models, modelCatalog.state, readyKey, template]);

  useEffect(() => {
    if (!resolved || agentMissing) return;
    let live = true;
    setAvatarLoading(Boolean(agentId));
    setAvatar(null);
    setAvatarError(null);
    // A server's avatar is not read back here (its answer is an image, not JSON); the editor starts without one.
    if (!agentId || remote) setAvatarLoading(false);
    else {
      const requestRevision = avatarEditRevision.current;
      void invoke<StoredAvatar | null>("agent_avatar", { agentId }).then((stored) => {
        if (!live || requestRevision !== avatarEditRevision.current) return;
        setAvatar(stored);
      }).catch((cause: unknown) => {
        if (live) setAvatarError(apiErrorText(cause));
      }).finally(() => {
        if (live) setAvatarLoading(false);
      });
    }
    setAvatarLibrary([]);
    setAvatarLibraryLoading(true);
    void invoke<AvatarLibraryEntry[]>("avatar_library_list").then((items) => {
      if (live) setAvatarLibrary(items);
    }).catch((cause: unknown) => {
      if (live) setAvatarError(apiErrorText(cause));
    }).finally(() => {
      if (live) setAvatarLibraryLoading(false);
    });
    return () => {
      live = false;
    };
  }, [agentId, agentMissing, editorKey, remote, resolved]);

  function changeForm(next: AgentForm): void {
    if (next.model !== form.model) modelTouched.current = true;
    if (canCreate) {
      // The id follows the name until it is edited by hand; emptying the field gives it back.
      if (next.id !== form.id) idTouched.current = next.id.trim() !== "";
      else if (!idTouched.current && next.name !== form.name) {
        next = { ...next, id: uniqueBotId(slugifyBotId(next.name), agents.map((row) => row.id)) };
      }
    }
    setForm(next);
    setError(null);
    setShowValidation(false);
    onDirtyChange(JSON.stringify(next) !== baselineForm.current || avatarDirty);
  }

  function changeAvatar(next: StoredAvatar | null): void {
    avatarEditRevision.current += 1;
    setAvatar(next);
    setAvatarDirty(true);
    setAvatarError(null);
    onDirtyChange(true);
  }

  async function saveToLibrary(definition: unknown): Promise<void> {
    try {
      await invoke("avatar_library_save", { definition });
      setAvatarLibrary(await invoke<AvatarLibraryEntry[]>("avatar_library_list"));
      setAvatarError(null);
    } catch (cause) {
      setAvatarError(apiErrorText(cause));
    }
  }

  async function removeFromLibrary(entry: AvatarLibraryEntry): Promise<void> {
    if (!await confirm({ title: t("{entryName} silinsin mi?", { entryName: entry.name }), description: t("Karakter listeden kalkar. Onu kullanan botların görünümü değişmez."), confirmLabel: t("Sil"), destructive: true })) return;
    try {
      await invoke("avatar_library_remove", { id: entry.id });
      const items = await invoke<AvatarLibraryEntry[]>("avatar_library_list");
      setAvatarLibrary(items);
      // The list also shows what the bots wear.
      setAvatarError(items.some((item) => item.id === entry.id) ? t("Bu karakteri bir bot kullanıyor; o yüzden listede kalıyor.") : null);
    } catch (cause) {
      setAvatarError(apiErrorText(cause));
    }
  }

  function showIssue(issue: { message: string; step: string }): void {
    setError(issue.message);
    setShowValidation(true);
    setActiveTab(editorTabForIssue(issue.step));
    requestAnimationFrame(() => {
      const field = document.querySelector<HTMLElement>("[data-agent-editor] :is(input, textarea, select):invalid");
      const folded = field?.closest("details");
      if (folded) folded.open = true;
      field?.focus();
    });
  }

  // Going back is always free; going on stops at the first step that still misses something.
  function goToStep(target: AgentEditorTab): void {
    const issue = validationIssue(form, canCreate, catalog.loaded, catalog.providers, catalog.accounts);
    if (issue && createStepIndex(editorTabForIssue(issue.step)) < createStepIndex(target)) {
      showIssue(issue);
      return;
    }
    setError(null);
    setShowValidation(false);
    setActiveTab(target);
    setReachedStep((reached) => Math.max(reached, createStepIndex(target)));
  }

  async function handleSave(event: FormEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault();
    if (busy) return;
    if (guided && activeTab !== "summary") {
      goToStep(CREATE_STEPS[createStepIndex(activeTab) + 1].id);
      return;
    }
    const issue = validationIssue(form, canCreate, catalog.loaded, catalog.providers, catalog.accounts);
    if (issue) {
      showIssue(issue);
      return;
    }
    // Nothing is sent when the server is gone; the edits stay on the page.
    if (!available) {
      setError(t("Bu sunucu kayıtlı değil ya da girişi kapalı. Başka bir ortam seç ya da Sunucular sayfasından giriş yap."));
      return;
    }
    let exists = !canCreate;
    setBusy(true);
    setError(null);
    setAvatarError(null);
    setShowValidation(false);
    try {
      let avatarUploadError: string | null = null;
      const saved = await saveAgentWithSkills({
        target: saveTarget, form, originalSkillIds, env,
        beforeSkills: async (savedAgent) => {
          exists = true;
          if (canCreate) setCreatedAgent(savedAgent);
          const agentKey = savedAgent.id;
          if (avatarDirty) {
            // The avatar files are this computer's; a server's bot has only the server's copy.
            if (!remote) {
              try {
                if (avatar === null) {
                  await invoke("agent_avatar_remove", { agentId: agentKey });
                } else if (avatar.kind === "character") {
                  await invoke("agent_avatar_save_definition", { agentId: agentKey, definition: avatar.definition });
                } else {
                  const image = avatar.dataUrl.match(/^data:(image\/(?:png|jpeg|webp));base64,([\s\S]+)$/);
                  if (!image) throw new Error(t("Avatar görseli geçerli bir PNG, JPG veya WebP değil"));
                  await invoke("agent_avatar_save_image", { agentId: agentKey, mime: image[1], base64: image[2] });
                }
                invalidateAgentAvatar(agentKey);
              } catch (cause) {
                const message = apiErrorText(cause);
                setAvatarError(message);
                setError(t("Bot kaydedildi; avatar kaydedilemedi: ") + message);
                setActiveTab("avatar");
                return false;
              }
            }
            // The backend copy is what mobile shows. The avatar stays dirty on failure
            // so saving again retries; the next launch's backfill also covers a
            // first-time upload. A failure here must not skip the skill sync and
            // refresh below; it is reported once the rest of the save is done.
            try {
              if (avatar === null) {
                await deleteAgentAvatar(agentKey, env);
              } else {
                // Loaded on demand: the renderer pulls react-dom/server and the avatar packages.
                const { renderAvatarUpload } = await import("@/lib/avatar-render");
                await putAgentAvatar(agentKey, await renderAvatarUpload(avatar), env);
              }
              setAvatarDirty(false);
            } catch (cause) {
              avatarUploadError = apiErrorText(cause);
            }
          }
          return true;
        },
      });
      if (saved.stopped) return;
      const savedAgent = saved.agent;
      const assignments = { next: saved.skillIds, failures: saved.failures };
      setOriginalSkillIds(assignments.next);
      await refresh();
      announceAgentsChanged();
      if (avatarUploadError !== null) {
        baselineForm.current = JSON.stringify({ ...form, id: savedAgent.id, skillIds: assignments.next });
        // The avatar is still dirty, so the editor stays dirty until a retry succeeds.
        onDirtyChange(true);
        const skillNote = assignments.failures.length > 0 ? t(" · beceri atamaları tamamlanmadı: {failures}", { failures: assignments.failures.join(" · ") }) : "";
        setAvatarError(avatarUploadError);
        setError((remote ? t("Avatar sunucuya yüklenemedi: ") : t("Avatar bu bilgisayara kaydedildi, sunucuya yüklenemedi: ")) + avatarUploadError + skillNote);
        setActiveTab("avatar");
        return;
      }
      if (assignments.failures.length > 0) {
        baselineForm.current = JSON.stringify({ ...form, id: savedAgent.id, skillIds: assignments.next });
        onDirtyChange(JSON.stringify({ ...form, id: savedAgent.id }) !== baselineForm.current);
        setError(t("Bot kaydedildi; beceri atamaları tamamlanmadı: {failures}", { failures: assignments.failures.join(" · ") }));
        setActiveTab("skills");
        return;
      }
      baselineForm.current = JSON.stringify({ ...form, id: savedAgent.id });
      onDirtyChange(false);
      onNavigateToList({ saved: true, id: savedAgent.id });
    } catch (cause) {
      setError(apiErrorText(cause));
    } finally {
      setBusy(false);
      if (exists) {
        setGuided(false);
        setActiveTab((tab) => tab === "summary" ? "identity" : tab);
      }
    }
  }

  async function leaveEditor(toList: boolean): Promise<void> {
    if (busy) return;
    // Route transitions are owned by App; keep confirmation beside the form state it protects.
    const current = JSON.stringify(form);
    const unsaved = current !== baselineForm.current || avatarDirty || (createdAgent !== undefined && form.skillIds.some((id) => !originalSkillIds.includes(id)));
    if (unsaved && !await confirm({
      title: t("Değişiklikler kaybolacak"),
      description: t("Kaydedilmemiş değişiklikler kaybolacak. Devam edilsin mi?"),
      confirmLabel: t("Devam et"),
    })) return;
    onDirtyChange(false);
    onNavigateToList(toList ? { toList: true } : undefined);
  }

  if (!resolved) return <main className="flex min-h-0 flex-1 items-center justify-center text-[13px] text-muted-foreground">{t("Bot yükleniyor…")}</main>;
  if (listFailed) return <main className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 text-[13px] text-muted-foreground"><p>{t("Bot listesi alınamadı.")}</p><button className="rounded-lg border border-[var(--customize-border)] px-4 py-2 text-foreground" onClick={() => { void refresh(); }} type="button">{t("Tekrar dene")}</button></main>;
  if (agentMissing) return <main className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 text-[13px] text-muted-foreground"><p>{t("Bot bulunamadı.")}</p><button className="rounded-lg border border-[var(--customize-border)] px-4 py-2 text-foreground" onClick={() => onNavigateToList({ toList: true })} type="button">{t("Botlar listesine dön")}</button></main>;

  const providerLabel = catalog.providers.find((provider) => provider.id === form.brand)?.label ?? (form.brand || "Claude");
  const account = catalog.accounts.find((item) => item.id === modelAccount && item.brand === form.brand);
  const modelLabel = form.brand === "ollama"
    ? account?.model ?? t("Hesap otomatik seçiliyor")
    : form.model ? modelCatalog.models.find((model) => model.id === form.model)?.label ?? form.model
      : nativeOnly ? account?.model ?? t("Model seçilmedi")
        : modelCatalog.models.find((model) => model.id === "default")?.label ?? t("Varsayılan model");
  const delegationNames = form.delegationAllowedAgents.filter((id) => id !== form.id.trim())
    .map((id) => agentFor(agents, id).name);
  const visibleAgent = agent ?? createdAgent;

  return <main className="flex min-h-0 flex-1 flex-col" data-agent-editor="" data-validation={showValidation ? "on" : "off"}>
    <div className="min-h-0 flex-1 overflow-y-auto px-6 pt-1 pb-10 xl:px-[39px]" data-editor-scroll="">
    <header className="flex h-8 min-h-8 items-center justify-between gap-4"
      style={sidebarCollapsed ? { paddingLeft: APP_TITLEBAR_CONTENT_INSET } : undefined}>
      <div aria-label={t("Konum")} className="flex min-w-0 items-center gap-2 text-[13px]">
        <button className="shrink-0 text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:underline" onClick={() => void leaveEditor(true)} type="button">{t("Botlar")}</button>
        <span className="text-[var(--customize-hint)]">/</span>
        <span className="truncate font-semibold text-foreground">{form.name || (create && !createdAgent ? t("Yeni Bot") : agent?.name ?? t("Bot"))}</span>
      </div>
      <div className="flex shrink-0 items-center gap-2">
        <button className="h-8 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-white/5 disabled:opacity-50" disabled={busy} onClick={() => void leaveEditor(false)} type="button">{t("Vazgeç")}</button>
        {!guided && <button className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-4 text-[13px] font-semibold text-[var(--customize-primary-ink)] hover:opacity-90 disabled:opacity-50" disabled={busy} form="agent-editor-form" type="submit">{busy && <LoaderCircle className="size-3.5 animate-spin" />}{t("Kaydet")}</button>}
      </div>
    </header>
    {!guided && <nav aria-label={t("Bot bölümleri")} className="mt-5 flex flex-wrap gap-1.5" role="tablist">
      {EDITOR_TABS.map((tab) => <button aria-selected={activeTab === tab.id} className={`h-8 rounded-lg px-4 text-[13px] transition-colors ${activeTab === tab.id ? "bg-[var(--settings-selected)] font-semibold text-foreground" : "font-medium text-muted-foreground hover:text-foreground"}`} disabled={busy} key={tab.id} onClick={() => setActiveTab(tab.id)} role="tab" type="button">{tab.label}</button>)}
    </nav>}
    {/* The Avatar tab has its own large preview, so it takes the whole width. */}
    <div className={guided ? "mx-auto w-full max-w-[760px] pt-6" : `mt-6 grid items-start gap-10 ${activeTab === "avatar" ? "max-w-[1040px]" : "xl:grid-cols-[minmax(0,660px)_400px] xl:justify-between"}`}>
      {guided && <>
        <CreateStepper active={activeTab} disabled={busy} onSelect={goToStep} reached={reachedStep} />
        <CreateStepHeading active={activeTab} />
      </>}
      <form className="min-w-0" id="agent-editor-form" noValidate onSubmit={(event) => void handleSave(event)}>
        <fieldset className="m-0 min-w-0 border-0 p-0" disabled={busy}>
          {templateMatch && templateMatch.missing.length > 0 && activeTab === "skills" && (
            <div className="mb-5" data-template-missing=""><AgentNotice>{t("Bu bot şunlarla daha iyi çalışır: {missing}. Özelleştir sayfasındaki Mağaza'dan ekleyebilirsin.", { missing: templateMatch.missing.join(", ") })}</AgentNotice></div>
          )}
          {activeTab === "summary" ? <CreateSummary avatar={avatar} delegationNames={delegationNames} form={form} modelText={`${providerLabel} · ${modelLabel}`} onSelect={goToStep}
            skillNames={form.skillIds.map((id) => skillState.skills.find((skill) => skill.id === id)?.name ?? id)} />
          : <StepContent accounts={catalog.accounts} agent={visibleAgent} agents={agents} avatar={avatar} avatarError={avatarError} avatarLoading={avatarLoading || avatarLibraryLoading} avatarStorageAvailable={avatarStorageAvailable === true} avatarStorageUnavailableMessage={avatarStorageUnavailableMessage} catalogError={modelCatalog.error} catalogState={modelCatalog.state} create={canCreate} form={form} id={activeTab} library={avatarLibrary} models={modelCatalog.models} onAvatarChange={changeAvatar} onChange={changeForm} onChangeAvatar={() => setActiveTab("avatar")} onRemoveFromLibrary={(entry) => { void removeFromLibrary(entry); }} onRetryCatalog={modelCatalog.retry} onRetryProviders={() => { void catalog.refresh(); }} onRetrySkills={() => { void skillState.refresh(); }} onSaveToLibrary={saveToLibrary} providers={catalog.providers} providersReady={catalog.loaded} skills={skillState.skills} skillsStatus={skillState.status} />}
          {error && <p className="mt-4 rounded-lg border border-warning/30 bg-warning/10 px-3 py-2.5 text-[13px] leading-5 text-warning" role="alert">{error}</p>}
        </fieldset>
      </form>
      {!guided && activeTab !== "avatar" && <AgentEditorPreview agent={visibleAgent} avatar={avatar} brandLabel={providerLabel} delegationNames={delegationNames} form={form} modelLabel={modelLabel} selectedSkillCount={form.skillIds.length} />}
    </div>
    </div>
    {/* Outside the scrolled part: the window background is translucent, so nothing may pass beneath it. */}
    {guided && <CreateStepFooter active={activeTab} busy={busy} onBack={() => goToStep(CREATE_STEPS[createStepIndex(activeTab) - 1].id)} />}
  </main>;
}
