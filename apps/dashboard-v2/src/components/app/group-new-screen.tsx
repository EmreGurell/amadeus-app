import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { ChevronDown, Plus, Search, X } from "@/components/icons";
import { COMPOSER_CLASSES, ContextBar } from "@/components/app/chat-screen";
import { DictationFooter } from "@/components/app/dictation-footer";
import { ArrowUpIcon } from "@/components/app/icons";
import { ROOM_BRANDS, RoomParticipantAvatar, roomParticipantMention, roomParticipantName } from "@/components/app/group-brand";
import { createGroupWithFirstMessage, newGroupRoomID, type GroupNewOutcome } from "@/components/app/group-new-flow";
import { PromptInput, PromptInputBody, PromptInputTextarea, PromptInputTools } from "@/components/ai-elements/prompt-input";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { useGatewayAgents } from "@/hooks/use-gateway-agents";
import { hasActiveRoomBrandAccount, useGroupBrandAccounts } from "@/hooks/use-group-brand-accounts";
import { useGitStatus } from "@/hooks/use-git-status";
import { useDictationComposerGuard } from "@/hooks/use-dictation-composer-guard";
import { useFolders } from "@/lib/add-folder";
import { apiJson, type Agent, type GroupRoom, type Project } from "@/lib/api";
import { canDispatchDictation } from "@/lib/dictation-state.mjs";
import { t } from "@amadeus/chat-core/i18n";

interface Props {
  projects: Project[];
  onCreated: (outcome: GroupNewOutcome) => void;
}

function requestError(error: unknown): string {
  return error instanceof Error ? error.message : t("Grup sohbeti başlatılamadı");
}

function enabledAgent(agent: Agent | undefined): agent is Agent {
  return Boolean(agent && !agent.disabled);
}

function preferredManager(agents: Agent[]): string {
  return agents.find((agent) => agent.id === "amadeus" && !agent.disabled)?.id
    ?? agents.find((agent) => !agent.disabled)?.id ?? "";
}

function AgentCover({ participantIDs, agents }: { participantIDs: string[]; agents: Agent[] }) {
  return <div className="mb-7 flex flex-col items-center text-center">
    <div aria-label={t("Seçili botlar")} className="mb-4 flex items-center pl-2">
      {participantIDs.slice(0, 5).map((participantID, index) => <span className={index ? "-ml-2.5" : ""} key={participantID}>
        <RoomParticipantAvatar agent={agents.find((agent) => agent.id === participantID)} participantID={participantID} size={36} />
      </span>)}
    </div>
    <h1 className="text-[20px] font-semibold tracking-tight text-foreground">{t("Yeni grup")}</h1>
    <p className="mt-1 max-w-[480px] text-[13px] leading-5 text-text-dim">
      {t("Yönetici botu ve katılımcıları seç, ilk mesajı aşağıya yaz. Grup ilk gönderimde oluşur.")}
    </p>
  </div>;
}

function ManagerRow({ agents, selectedID, onSelect }: {
  agents: Agent[];
  selectedID: string;
  onSelect: (agent: Agent) => void;
}) {
  const manager = agents.find((agent) => agent.id === selectedID);
  return <div className="grid min-h-10 grid-cols-[96px_1fr] items-center gap-2">
    <span className="text-[13px] text-muted-foreground">{t("Yönetici")}</span>
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button aria-label={t("Yönetici botu seç")} className="inline-flex h-8 w-fit max-w-full items-center gap-2 rounded-full border border-[var(--tone-303238)] bg-[var(--surface-raised)] px-2 text-[13px] text-foreground hover:bg-[var(--tone-25262a)] disabled:opacity-50" disabled={!agents.length} type="button">
          {manager && <RoomParticipantAvatar agent={manager} participantID={manager.id} size={16} />}
          <span className="max-w-[220px] truncate">{manager?.name ?? t("Bot seç")}</span>
          <ChevronDown aria-hidden="true" className="size-3.5 text-text-dim" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-64 border border-[var(--tone-303238)] bg-[var(--surface-raised)] text-foreground">
        {agents.map((agent) => <DropdownMenuItem className="h-9 gap-2 text-[13px]" key={agent.id} onSelect={() => onSelect(agent)}>
          <RoomParticipantAvatar agent={agent} participantID={agent.id} size={21} /><span className="truncate">{agent.name}</span>
          {agent.id === selectedID && <span aria-hidden="true" className="ml-auto text-success">✓</span>}
        </DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
  </div>;
}

function ParticipantRow({ agents, managerID, selectedIDs, onToggle, agentError, agentsLoading, onRetry, brandAccounts, brandAccountsLoading, brandAccountsError, onRetryBrandAccounts }: {
  agents: Agent[];
  managerID: string;
  selectedIDs: string[];
  onToggle: (agentID: string) => void;
  agentError: string | null;
  agentsLoading: boolean;
  onRetry: () => void;
  brandAccounts: ReturnType<typeof useGroupBrandAccounts>["accounts"];
  brandAccountsLoading: boolean;
  brandAccountsError: string | null;
  onRetryBrandAccounts: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const selected = selectedIDs.map((id) => ({ id, agent: agents.find((agent) => agent.id === id), brand: ROOM_BRANDS.find((brand) => brand.id === id) }))
    .filter((participant) => Boolean(participant.agent || participant.brand));
  const candidates = agents.filter((agent) => agent.id !== managerID && !selectedIDs.includes(agent.id)
    && `${agent.name} ${agent.id}`.toLocaleLowerCase("tr-TR").includes(query.toLocaleLowerCase("tr-TR")));
  const brandCandidates = ROOM_BRANDS.filter((brand) => !selectedIDs.includes(brand.id)
    && `${brand.name} ${brand.brand} brand:${brand.brand}`.toLocaleLowerCase("tr-TR").includes(query.toLocaleLowerCase("tr-TR")));

  return <div className="grid min-h-10 grid-cols-[96px_1fr] items-center gap-2">
    <span className="text-[13px] text-muted-foreground">{t("Katılımcılar")}</span>
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      {selected.map((participant) => {
        const name = participant.brand?.name ?? participant.agent?.name ?? participant.id;
        return <span className="inline-flex h-8 items-center gap-1.5 rounded-full border border-[var(--tone-303238)] bg-[var(--surface-raised)] pl-1.5 pr-1 text-[12px] text-foreground" key={participant.id}>
        <RoomParticipantAvatar agent={participant.agent} participantID={participant.id} size={18} /><span>{name}</span>
        <button aria-label={t("{name} katılımcılardan çıkar", { name })} className="ml-0.5 flex size-5 items-center justify-center rounded-full text-text-dim hover:bg-white/10 hover:text-foreground" onClick={() => onToggle(participant.id)} type="button">
          <X aria-hidden="true" size={12} />
        </button>
      </span>;
      })}
      <DropdownMenu open={open} onOpenChange={(next) => { setOpen(next); if (!next) setQuery(""); }}>
        <DropdownMenuTrigger asChild>
          <button aria-expanded={open} className="inline-flex h-8 items-center gap-1 rounded-lg border border-dashed border-[var(--tone-41434a)] px-2.5 text-[12px] text-muted-foreground hover:border-[var(--tone-666a73)] hover:text-foreground" type="button">
            <Plus aria-hidden="true" size={13} />{t("Ekle")}
          </button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-[286px] border border-[var(--tone-303238)] bg-[var(--surface-raised)] p-2 text-foreground shadow-[shadow:var(--shadow-popover-md)]" onCloseAutoFocus={(event) => event.preventDefault()}>
          <label className="flex h-9 items-center gap-2 rounded-lg border border-[var(--tone-303238)] bg-[var(--tone-151618)] px-2.5 text-muted-foreground">
            <Search aria-hidden="true" size={14} />
            <input autoFocus aria-label={t("Bot ya da marka ara")} className="min-w-0 flex-1 bg-transparent text-[13px] text-foreground outline-none placeholder:text-text-dim" onChange={(event) => setQuery(event.target.value)} placeholder={t("Bot ya da marka ara…")} value={query} />
          </label>
          <div className="mt-2 max-h-56 space-y-1 overflow-auto">
            <p className="px-2 pb-1 pt-1 text-[12px] font-medium uppercase tracking-wide text-text-dim">{t("Markalar")}</p>
            {brandCandidates.map((brand) => {
              const active = hasActiveRoomBrandAccount(brand.brand, brandAccounts);
              const unavailable = brandAccountsLoading || Boolean(brandAccountsError) || !active;
              return <DropdownMenuItem disabled={unavailable} className="h-auto min-h-11 gap-2 rounded-lg px-2 py-1.5 focus:bg-[var(--tone-292b30)] disabled:opacity-50" key={brand.id} onSelect={(event) => { event.preventDefault(); if (!unavailable) onToggle(brand.id); }}>
                <RoomParticipantAvatar participantID={brand.id} size={23} />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-[13px] text-foreground">{brand.name}</span>
                  <span className="block truncate text-[12px] text-text-dim">{brandAccountsLoading ? t("Hesap durumu yükleniyor…") : brandAccountsError ? t("Hesap durumu alınamadı") : active ? t("Etkin {brandName} hesabıyla çalışır", { brandName: brand.name }) : t("Bağlı hesap yok")}</span>
                </span>
              </DropdownMenuItem>;
            })}
            {brandAccountsError && <div className="px-2 py-1 text-[12px] text-error">{t("Hesaplar yüklenemedi: {brandAccountsError}", { brandAccountsError })}{" "}<button className="underline" onClick={onRetryBrandAccounts} type="button">{t("Yeniden dene")}</button></div>}
            <p className="px-2 pb-1 pt-2 text-[12px] font-medium uppercase tracking-wide text-text-dim">{t("Botlar")}</p>
            {agentError ? <div className="px-2 py-2 text-[12px] text-error" role="alert">
              <p>{t("Botlar yüklenemedi: {agentError}", { agentError })}</p>
              <button className="mt-1 text-left text-foreground underline" onClick={onRetry} type="button">{t("Yeniden dene")}</button>
            </div> : agentsLoading ? <p className="px-2 py-3 text-center text-[12px] text-text-dim">{t("Botlar yükleniyor…")}</p>
              : candidates.length === 0 ? <p className="px-2 py-3 text-center text-[12px] text-text-dim">{t("Eşleşen bot yok")}</p>
                : candidates.map((agent) => <DropdownMenuItem className="h-auto min-h-10 gap-2 rounded-lg px-2 py-1.5 focus:bg-[var(--tone-292b30)]" key={agent.id} onSelect={(event) => { event.preventDefault(); onToggle(agent.id); }}>
                  <RoomParticipantAvatar agent={agent} participantID={agent.id} size={23} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-[13px] text-foreground">{agent.name}</span>
                    {agent.description && <span className="block truncate text-[12px] text-text-dim">{agent.description}</span>}
                  </span>
                </DropdownMenuItem>)}
          </div>
          <p className="mt-2 border-t border-[var(--tone-303238)] px-1 pt-2 text-[12px] leading-4 text-text-dim">{t("Markalar gruba @claude / @codex olarak katılır.")}</p>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  </div>;
}

interface GroupMentionOption { id: string; name: string; mention: string }

function groupMentionOptions(participantIDs: string[], agents: Agent[]): GroupMentionOption[] {
  return participantIDs.map((id) => {
    const brand = ROOM_BRANDS.find((candidate) => candidate.id === id);
    return {
      id,
      name: roomParticipantName(id, agents),
      mention: brand ? roomParticipantMention(id, agents.some((agent) => agent.id === brand.brand)) : `@${id}`,
    };
  });
}

function MentionSuggestions({ text, agents, participantIDs, onComplete }: { text: string; agents: Agent[]; participantIDs: string[]; onComplete: (mention: string) => void }) {
  const match = text.match(/(^|\s)@((?:brand:)?[A-Za-z0-9._-]*)$/);
  if (!match) return null;
  const query = match[2].toLocaleLowerCase("tr-TR");
  const suggestions = groupMentionOptions(participantIDs, agents)
    .filter((option) => `${option.id} ${option.name} ${option.mention}`.toLocaleLowerCase("tr-TR").includes(query)).slice(0, 6);
  if (!suggestions.length) return null;
  return <div className="absolute bottom-full left-2 z-20 mb-2 w-64 rounded-xl border border-[var(--tone-303238)] bg-[var(--surface-raised)] p-1.5 shadow-xl">
    {suggestions.map((suggestion) => <button className="flex h-9 w-full items-center gap-2 rounded-lg px-2 text-left text-[13px] hover:bg-[var(--tone-292b30)]" key={suggestion.id} onMouseDown={(event) => event.preventDefault()} onClick={() => onComplete(suggestion.mention)} type="button">
      <RoomParticipantAvatar agent={agents.find((agent) => agent.id === suggestion.id)} participantID={suggestion.id} size={21} /><span className="truncate text-foreground">{suggestion.name}</span><span className="ml-auto font-mono text-[12px] text-text-dim">{suggestion.mention}</span>
    </button>)}
  </div>;
}

function FirstMessageComposer({ text, onTextChange, mentionAgents, mentionParticipants, canPrepareGroup, canSend, starting, onSend, error, notice }: {
  text: string;
  onTextChange: (text: string) => void;
  mentionAgents: Agent[];
  mentionParticipants: string[];
  canPrepareGroup: boolean;
  canSend: boolean;
  starting: boolean;
  onSend: (message: string) => void;
  error: string | null;
  notice: string | null;
}) {
  const dictationGuard = useDictationComposerGuard();
  const canPrepareGroupRef = useRef(canPrepareGroup);
  canPrepareGroupRef.current = canPrepareGroup;
  const onSendRef = useRef(onSend);
  onSendRef.current = onSend;
  const completeMention = (mention: string) => {
    const match = text.match(/(^|\s)@((?:brand:)?[A-Za-z0-9._-]*)$/);
    if (!match) return;
    const start = text.length - match[0].length + match[1].length;
    onTextChange(`${text.slice(0, start)}${mention} `);
  };
  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (dictationGuard.preventEnter(event)) return;
    if (!canSend && event.key === "Enter" && !event.shiftKey) event.preventDefault();
    const match = text.match(/(^|\s)@((?:brand:)?[A-Za-z0-9._-]*)$/);
    if (match && event.key === "Enter" && !event.shiftKey) {
      const query = match[2].toLocaleLowerCase("tr-TR");
      const first = groupMentionOptions(mentionParticipants, mentionAgents)
        .find((option) => `${option.id} ${option.name} ${option.mention}`.toLocaleLowerCase("tr-TR").includes(query));
      if (first) { event.preventDefault(); completeMention(first.mention); }
    }
  };
  return <div>
    <div className="relative z-10">
      <MentionSuggestions text={text} agents={mentionAgents} participantIDs={mentionParticipants} onComplete={completeMention} />
      <PromptInput onSubmit={({ text: submitted }) => { if (dictationGuard.canSubmit() && canSend && submitted.trim()) onSend(submitted); }} className={COMPOSER_CLASSES.promptInput}>
        <PromptInputBody><PromptInputTextarea disabled={starting} readOnly={dictationGuard.blocked} value={text} onChange={(event) => onTextChange(event.target.value)} onKeyDown={onKeyDown} placeholder={t("Gruba ilk mesajı yaz… @ ile bir botu etiketle")} className={COMPOSER_CLASSES.textarea} /></PromptInputBody>
        <DictationFooter text={text} onTextChange={onTextChange} disabled={starting} sendDisabled={!canPrepareGroup}
          scopeKey="group-new:first-message" footerClassName={COMPOSER_CLASSES.footer}
          onDictationStateChange={dictationGuard.update}
          onSend={(dictated) => { if (canDispatchDictation(dictated, canPrepareGroupRef.current)) onSendRef.current(dictated); }}>{(microphone) => <PromptInputTools className="ml-auto">
            {microphone}
            {starting ? <button aria-label={t("Grup oluşturuluyor")} className="rounded-lg bg-foreground px-3 py-2 text-xs text-composer-ink opacity-60" disabled type="button">{t("Başlatılıyor…")}</button>
              : <button aria-label={t("Grup oluştur")} className={COMPOSER_CLASSES.button} disabled={!canSend} type="submit"><ArrowUpIcon /></button>}
          </PromptInputTools>}</DictationFooter>
      </PromptInput>
    </div>
    {notice && <p className="mt-2 text-[13px] text-warning" role="status">{notice}</p>}
    {error && <p className="mt-2 text-[13px] text-error" role="alert">{error}</p>}
  </div>;
}

export function GroupNewScreen({ projects: listedProjects, onCreated }: Props) {
  const projects = useFolders(listedProjects);
  const { agents: loadedAgents, loading: agentsLoading, error: agentError, retry } = useGatewayAgents();
  const { accounts: brandAccounts, loading: brandAccountsLoading, error: brandAccountsError, retry: retryBrandAccounts } = useGroupBrandAccounts();
  const [managerID, setManagerID] = useState("");
  const [selectedAgentIDs, setSelectedAgentIDs] = useState<string[]>([]);
  const [workDir, setWorkDir] = useState("");
  const [firstMessage, setFirstMessage] = useState("");
  const [roomID, setRoomID] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [starting, setStarting] = useState(false);
  const projectWasSelected = useRef(false);
  const agents = useMemo(() => loadedAgents.filter((agent) => !agent.disabled), [loadedAgents]);
  const manager = agents.find((agent) => agent.id === managerID);
  const project = projects.find((candidate) => candidate.repo_path === workDir) ?? null;
  const git = useGitStatus(workDir || null, starting);
  const participantsReady = selectedAgentIDs.every((participantID) => participantID !== managerID
    && (agents.some((agent) => agent.id === participantID) || ROOM_BRANDS.some((brand) => brand.id === participantID)));
  const canPrepareGroup = Boolean(manager && participantsReady && project && !starting && !agentsLoading && !agentError);
  const canSend = canPrepareGroup && Boolean(firstMessage.trim());

  useEffect(() => {
    setManagerID((current) => agents.some((agent) => agent.id === current) ? current : preferredManager(agents));
  }, [agents]);

  useEffect(() => {
    if (managerID) setSelectedAgentIDs((current) => current.filter((id) => id !== managerID
      && (agents.some((agent) => agent.id === id) || ROOM_BRANDS.some((brand) => brand.id === id))));
  }, [agents, managerID]);

  useEffect(() => {
    if (projectWasSelected.current) {
      if (workDir && !projects.some((candidate) => candidate.repo_path === workDir)) setWorkDir("");
      return;
    }
    if (!projects.length || projects.some((candidate) => candidate.repo_path === workDir)) return;
    projectWasSelected.current = true;
    setWorkDir(projects[0].repo_path);
  }, [projects, workDir]);

  const toggleAgent = (agentID: string) => setSelectedAgentIDs((current) => current.includes(agentID)
    ? current.filter((id) => id !== agentID) : [...current, agentID]);
  const selectManager = (agent: Agent) => {
    setManagerID(agent.id);
    setSelectedAgentIDs((current) => current.filter((id) => id !== agent.id));
  };
  const createGroup = async (message: string) => {
    if (!message.trim() || !canPrepareGroup || !manager || !project) return;
    setStarting(true);
    setError(null);
    try {
      const requestRoomID = roomID ?? newGroupRoomID();
      setRoomID(requestRoomID);
      const outcome = await createGroupWithFirstMessage({
        roomID: requestRoomID,
        managerID,
        selectedAgentIDs,
        workDir: project.repo_path,
        firstMessage: message,
        agents,
      }, {
        create: (targetAgentID, projectPath, selectedRoomID) => apiJson<GroupRoom>("gateway", "POST", "/v1/rooms", {
          kind: "group", target_agent_id: targetAgentID, work_dir: projectPath, room_id: selectedRoomID,
        }),
        get: (selectedRoomID) => apiJson<GroupRoom>("gateway", "GET", `/v1/rooms/${encodeURIComponent(selectedRoomID)}`),
        invite: async (groupID, agentID) => {
          await apiJson<GroupRoom>("gateway", "POST", `/v1/rooms/${encodeURIComponent(groupID)}/participants`, {
            agent_id: agentID, defer_dispatch: true,
          });
        },
        post: (groupID, first, dispatchTo) => apiJson("gateway", "POST", `/v1/rooms/${encodeURIComponent(groupID)}/messages`, {
          message: first, dispatch_to: dispatchTo,
        }),
      });
      onCreated(outcome);
    } catch (createError) {
      setError(requestError(createError));
    } finally {
      setStarting(false);
    }
  };

  const coverAgents = [manager].filter(enabledAgent);
  const coverParticipantIDs = [...coverAgents.map((agent) => agent.id), ...selectedAgentIDs.filter((id) => agents.some((agent) => agent.id === id) || ROOM_BRANDS.some((brand) => brand.id === id))];
  return <main className="flex min-h-0 flex-1 flex-col">
    <div className="flex min-h-0 flex-1 flex-col">
      <section className="flex min-h-0 flex-1 items-center justify-center overflow-y-auto px-6 py-6">
        <div className="w-full max-w-[620px]">
          <AgentCover participantIDs={coverParticipantIDs} agents={agents} />
          {(agentError || agentsLoading) && <div className="mb-3 ml-[104px] text-[12px]" role={agentError ? "alert" : "status"}>
            {agentError ? <span className="text-error">{t("Botlar yüklenemedi: {agentError}", { agentError })}{" "}<button className="ml-1 text-foreground underline" onClick={retry} type="button">{t("Yeniden dene")}</button></span>
              : <span className="text-text-dim">{t("Botlar yükleniyor…")}</span>}
          </div>}
          <div className="space-y-2">
            <ManagerRow agents={agents} selectedID={managerID} onSelect={selectManager} />
            <ParticipantRow agents={agents} managerID={managerID} selectedIDs={selectedAgentIDs} onToggle={toggleAgent}
              agentError={agentError} agentsLoading={agentsLoading} onRetry={retry} brandAccounts={brandAccounts} brandAccountsLoading={brandAccountsLoading}
              brandAccountsError={brandAccountsError} onRetryBrandAccounts={retryBrandAccounts} />
          </div>
          <p className="mt-4 ml-[104px] max-w-[480px] text-[12px] leading-4 text-text-dim">
            {t("Klasör, aşağıdaki proje seçicisinden gelir. Mesajı @ ile bir katılımcıya yönlendirebilirsin; yoksa yönetici yanıtlar.")}
          </p>
        </div>
      </section>
      <div className="mx-auto w-full max-w-[780px] shrink-0 px-4 pb-6">
        <ContextBar project={project} projects={projects} adhocWorkdir={null} branch={git.status?.branch ?? null} locked={false} missingProject={false}
          onProject={(selection) => { projectWasSelected.current = true; setWorkDir(selection?.repo_path ?? ""); }} />
        <FirstMessageComposer text={firstMessage} onTextChange={setFirstMessage} mentionAgents={agents} mentionParticipants={coverParticipantIDs} canPrepareGroup={canPrepareGroup} canSend={canSend}
          starting={starting} onSend={(message) => { void createGroup(message); }} error={error}
          notice={!project ? t("Göndermeden önce mesaj kutusunun üstünden bir proje klasörü seç.") : null} />
      </div>
    </div>
  </main>;
}
