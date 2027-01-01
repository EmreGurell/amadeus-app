import { useRouter } from 'expo-router';
import { useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { findActiveUsageLimit, SERVER_RESUME_PROMPT, type TranscriptItem } from '@amadeus/chat-core';
import { appChatIdFor, placeOfConfig } from '../../domain/places.ts';
import type { Agent, ChatSessionRecord, MobileConnectionConfig, PickedFile, PromptSkill } from '../../domain/entities.ts';
import { avatarFor } from '../agent-avatar-model.ts';
import { toChatRows } from '../chat-view-model.ts';
import { font } from '../font.ts';
import { useDrawer } from '../drawer-context.ts';
import { useAgents } from '../hooks/use-agents.ts';
import { useAppActive, useScreenFocused, useServerOwnsResume } from '../hooks/use-server-resume-card.ts';
import { UsageLimitSection } from './UsageLimitSection.tsx';
import { useChatConversation } from '../hooks/use-chat-conversation.ts';
import { ensureNotificationPermission } from '../notifications.ts';
import { usePromptSkills } from '../hooks/use-prompt-skills.ts';
import { useAttachmentDrafts } from '../hooks/use-attachment-drafts.ts';
import { useModelCatalogs } from '../hooks/use-model-catalogs.ts';
import { useNativeBrands } from '../hooks/use-native-brands.ts';
import { useStoredAgentCheck } from '../hooks/use-stored-agent-check.ts';
import { useSubagentNotices } from '../hooks/use-subagent-notices.ts';
import { agentEffortOptions, nativeAgentEfforts } from '../../application/native-agent-effort.ts';
import type { StoredAgentCheck } from '../../application/chat-request.ts';
import { container } from '../container.ts';
import { pickDocuments, pickPhotos } from '../pick-files.ts';
import { useStoredChat } from '../hooks/use-stored-chat.ts';
import { createAttachmentDrafts, type AttachmentDrafts } from '../../application/attachment-drafts.ts';
import { MAX_ATTACHMENTS_PER_MESSAGE } from '../../application/attachment-rules.ts';
import { attachmentTargetFor } from '../../application/attachment-target.ts';
import { availableChatSkills, chatSkillAgentMissingNotice, chatSkillCheck, chatSkillRemovalNotice, prepareChatPrompt, splitChosenSkills, type SkillTarget } from '../../application/chat-skills.ts';
import { loadPlanMode, newDraftScope, planModeAvailable, readPlanMode, sessionScope, subscribePlanMode, unlinkPlanMode, writePlanMode } from '../../application/chat-plan-mode.ts';
import { effortsFor, effortTitle, pickAgent, targetLabel, type ChatTarget } from '../../application/chat-target.ts';
import { matchesSlashQuery, pickableSkills, slashMenuQuery } from '../slash-menu-model.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { AttachmentChips } from './AttachmentChips.tsx';
import { BottomSheet } from './BottomSheet.tsx';
import { Composer } from './Composer.tsx';
import { EmptyState } from './EmptyState.tsx';
import { HomeGreeting } from './HomeGreeting.tsx';
import { IconButton } from './IconButton.tsx';
import { KeyboardAware } from './KeyboardAware.tsx';
import { MessageList, type ScrollTarget } from './MessageList.tsx';
import { PendingApprovalStrip } from './PendingApprovalStrip.tsx';
import { Screen } from './Screen.tsx';
import { ScreenHeader } from './ScreenHeader.tsx';
import { SheetRow } from './SheetRow.tsx';
import { SlashPanel, type SlashGroup } from './SlashPanel.tsx';
import { SubagentNoticeStrip } from './SubagentNoticeStrip.tsx';
import { TargetSheet } from './TargetSheet.tsx';
import { Icon } from './Icon.tsx';

interface ConversationProps {
  config: MobileConnectionConfig;
  record: ChatSessionRecord | null;
  workdir?: string | null;
  history: TranscriptItem[];
  // A new chat's agent or brand choice; null for a stored chat, which resumes its own.
  target: ChatTarget | null;
  title: string;
  subtitle?: string;
  headerRight?: ReactNode;
  // New chats only: what can be picked before the first message, and what to do with the choice.
  agents?: Agent[];
  // False while the agent list is still loading: a stored chat's target (and so its skills) is not known yet.
  agentsReady?: boolean;
  // True when the agent list failed to load: a stored chat's missing agent then means "unknown", not "deleted".
  agentsFailed?: boolean;
  // A stored agent chat's effort is checked against this (useStoredAgentCheck); it is baked into the session.
  agentCheck?: StoredAgentCheck;
  onPickTarget?: (target: ChatTarget) => void;
  catalogs?: ModelCatalogs;
  composer: ComposerState;
  chatProject?: { id: number; repoPath: string | null };
  // A new chat's plan-mode scope (a stored chat uses its own id); it outlives a target change like the draft text.
  draftScope?: string;
}

type ModelCatalogs = ReturnType<typeof useModelCatalogs>;

// What the person has typed or picked for the next message. It lives outside Conversation because changing a
// new chat's target rebuilds the Conversation (the target is baked into its session) and must not lose it.
interface ComposerState {
  draft: string;
  setDraft: (text: string) => void;
  chosen: PromptSkill[];
  setChosen: (skills: PromptSkill[]) => void;
  // Files for the next message; they survive a target change like the draft does.
  drafts: AttachmentDrafts;
}
function useComposerState(config: MobileConnectionConfig): ComposerState {
  const [draft, setDraft] = useState('');
  const [chosen, setChosen] = useState<PromptSkill[]>([]);
  const configRef = useRef(config);
  configRef.current = config;
  const [drafts] = useState(() => createAttachmentDrafts({ repository: container.attachments, getConfig: () => configRef.current }));
  // Leaving the chat screen for good: files uploaded for a message that was never sent go back to the gateway.
  useEffect(() => () => drafts.dispose(), [drafts]);
  return { draft, setDraft, chosen, setChosen, drafts };
}

// Approval mode is fixed for a phone: devices may only run in the gateway's default, which asks for every permission.
const APPROVAL_MODE_TEXT = { label: 'Onay modu', detail: 'Her seferinde sor · telefondan değiştirilemez' };

// Header, messages, status lines and composer for one live conversation.
function Conversation({ config, record, workdir = null, history, target, title, subtitle, headerRight, agents = [], agentsReady = true, agentsFailed = false, agentCheck, onPickTarget, catalogs, composer, chatProject, draftScope = 'draft:0' }: ConversationProps) {
  const { draft, setDraft: onDraftChange, chosen, setChosen, drafts } = composer;
  const { items: files, uploading, failed } = useAttachmentDrafts(drafts);
  const [attachOpen, setAttachOpen] = useState(false);
  // Ollama chats need history replay and a locally minted session id (the desktop does both); not on the phone yet.
  const brand = record?.brand ?? (target?.kind === 'agent' ? target.agent.brand : target?.brand) ?? '';
  const planScope = record ? sessionScope(appChatIdFor(config, record.id)) : draftScope;
  // A native brand's plan mode needs an agent (H3.6g): a stored chat's own, or a new chat's pick.
  const agentChat = record ? Boolean(record.agentId) : target?.kind === 'agent';
  // A remounted new-chat conversation (target changed) must not keep writing into the previous one's saved chat.
  useEffect(() => () => unlinkPlanMode(draftScope), [draftScope]);
  // Re-renders when the server's provider catalog replaces the built-in native brand list (plan mode, effort below).
  useNativeBrands(config);
  const { session, state, persister } = useChatConversation({ config, record, workdir, history, target, chatProject, planScope, brand, agentChat, agentCheck });
  // A usage limit at the end of the chat: its card above the composer (VPS-3). A limit already in the loaded history is
  // not "live" (its reset time was not seen now); the time a limit was first seen places a wall-clock reset text.
  const appActive = useAppActive();
  // The app went to the background with the chat still on screen: a server's turn the chat was only watching is let
  // go (ChatSession.detachWatched: no cancel, nothing stored); the card's read when the app comes back brings it in
  // again, once. The chat's own turn is left as it was.
  useEffect(() => { if (!appActive) session.detachWatched(); }, [appActive, session]);
  const resumeOwner = useServerOwnsResume(config, appActive);
  const screenFocused = useScreenFocused();
  const { isOpen: drawerOpen } = useDrawer();
  const [historyIds] = useState(() => new Set(history.map((item) => item.id)));
  const seenAt = useRef(new Map<string, Date>());
  const limit = useMemo(() => (state.streaming ? null : findActiveUsageLimit(state.transcript.items)),
    [state.streaming, state.transcript.items]);
  if (limit && !seenAt.current.has(limit.id)) seenAt.current.set(limit.id, new Date());
  const planMode = useSyncExternalStore(subscribePlanMode, () => readPlanMode(planScope));
  // A saved chat's stored choice loads asynchronously; it counts as off until then.
  useEffect(() => { void loadPlanMode(planScope); }, [planScope]);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [effortOpen, setEffortOpen] = useState(false);
  const [scrollTo, setScrollTo] = useState<ScrollTarget | null>(null);
  const { skills, ensureLoaded } = usePromptSkills(config);
  const rows = useMemo(() => toChatRows(state.transcript.items, state.streaming), [state.transcript.items, state.streaming]);
  const ollama = brand === 'ollama';
  const canSend = (record !== null || target !== null) && !ollama;
  // The skills this chat's target can use: a new chat's agent or brand, or a stored chat's own (desktop resolveSessionTarget).
  const skillTarget = useMemo<SkillTarget | null>(() => {
    if (target) return target;
    if (!record) return null;
    if (!record.agentId) return { kind: 'brand', brand: record.brand };
    const agent = agents.find((candidate) => candidate.id === record.agentId);
    return agent ? { kind: 'agent', agent } : null;
  }, [target, record, agents]);
  const skillCheck = chatSkillCheck({ agentsReady, agentsFailed, agentId: record?.agentId, target: skillTarget });
  // An 'agent-missing' chat has no eligible skills (no target), so checking drops every chosen one.
  const skillsReady = skillCheck !== 'pending';
  const removalNotice = skillCheck === 'agent-missing' ? chatSkillAgentMissingNotice : chatSkillRemovalNotice;
  const eligibleSkills = useMemo(() => availableChatSkills(skills, skillTarget), [skills, skillTarget]);
  const [skillNotice, setSkillNotice] = useState<string | null>(null);
  // A skill chosen before the target changed (or before the agent list arrived) may not be usable now.
  useEffect(() => {
    if (!skillsReady) return;
    const { kept, removed } = splitChosenSkills(eligibleSkills, chosen);
    if (removed.length === 0) return;
    setChosen(kept);
    setSkillNotice(removalNotice(removed.map((skill) => skill.name)));
  }, [skillsReady, eligibleSkills, chosen, setChosen, removalNotice]);
  const submit = () => {
    void ensureNotificationPermission();
    // Like desktop preparePrompt: the text leads with `/name` tokens for exactly the skill ids that go out.
    const prepared = prepareChatPrompt(eligibleSkills, chosen.map((skill) => skill.id), draft,
      { catalogLoaded: skillsReady, knownSkills: [...chosen, ...skills] });
    session.send(prepared.text, prepared.skillIds, drafts.take());
    const dropped = chosen.filter((skill) => prepared.missingIds.includes(skill.id));
    setChosen([]); setSkillNotice(dropped.length > 0 ? removalNotice(dropped.map((skill) => skill.name)) : null); onDraftChange('');
  };
  const attachTarget = attachmentTargetFor(record, target, agents);
  // Files uploaded for another target may not suit this one (the picker keeps them across a target change).
  const attachTargetKey = JSON.stringify(attachTarget);
  useEffect(() => { void drafts.revalidate(attachTarget); }, [attachTargetKey, drafts]);
  const addFiles = (pick: () => Promise<PickedFile[]>) => {
    setAttachOpen(false);
    pick().then((picked) => { if (picked.length > 0) void drafts.add(picked, attachTarget); }, () => {});
  };
  const pending = useMemo(() => rows.filter((row) => (row.kind === 'approval' || row.kind === 'plan' || row.kind === 'question' || row.kind === 'plugin_install')
    && row.card.decision === null), [rows]);
  // The target is fixed once the chat has a message; before that a new chat can still change it.
  const canPick = onPickTarget !== undefined && rows.length === 0 && !state.streaming;
  const brandTarget = target?.kind === 'brand' ? target : null;
  // A native agent's levels come from its model's entry in its account's list (desktop nativeAgentEfforts); none until
  // that list is in, and never for a Claude / Codex agent.
  const agentTarget = target?.kind === 'agent' ? target : null;
  const efforts = brandTarget && catalogs ? effortsFor(brandTarget, catalogs.catalogs[brandTarget.brand] ?? null)
    : agentTarget && catalogs ? agentEffortOptions(agentTarget.agent, catalogs.accounts, catalogs.agentCatalogs) : [];
  const currentEffort = brandTarget?.effort ?? agentTarget?.effort;
  // "/" menu: commands the phone can run on this chat, then the skills to attach to the next message.
  const query = canSend ? slashMenuQuery(draft) : null;
  useEffect(() => { if (query !== null) ensureLoaded(); }, [query !== null, ensureLoaded]);
  const slashGroups = useMemo<SlashGroup[]>(() => {
    if (query === null) return [];
    const groups: SlashGroup[] = [];
    const commands: SlashGroup['options'] = [];
    if (canPick && matchesSlashQuery(['Model', 'Bu sohbetin modelini seç'], query)) {
      commands.push({ id: 'model', label: 'Model', detail: 'Bu sohbetin modelini seç', onPress: () => { onDraftChange(''); setPickerOpen(true); } });
    }
    if (canPick && efforts.length > 0 && matchesSlashQuery(['Akıl yürütme', 'Düşünme düzeyi'], query)) {
      commands.push({ id: 'effort', label: 'Akıl yürütme', detail: currentEffort ? effortTitle(currentEffort) : 'Varsayılan',
        onPress: () => { onDraftChange(''); setEffortOpen(true); } });
    }
    if (matchesSlashQuery([APPROVAL_MODE_TEXT.label, APPROVAL_MODE_TEXT.detail], query)) {
      commands.push({ id: 'approval-mode', label: APPROVAL_MODE_TEXT.label, detail: APPROVAL_MODE_TEXT.detail });
    }
    if (commands.length > 0) groups.push({ title: 'Komutlar', options: commands });
    const options = pickableSkills(eligibleSkills, query, chosen.map((skill) => skill.id)).map((skill) => ({
      id: skill.id, label: skill.name, detail: skill.description,
      onPress: () => { setSkillNotice(null); setChosen([...chosen, skill]); onDraftChange(''); },
    }));
    if (options.length > 0) groups.push({ title: 'Beceriler', options });
    return groups;
  }, [query, canPick, efforts.length, currentEffort, eligibleSkills, chosen, onDraftChange]);
  // Desktop chat-messages.tsx:100: the chat column has px-4 (16), not the 20 other screens use.
  return <Screen padding={spacing.lg}>
    <KeyboardAware>
      <ScreenHeader title={title} subtitle={subtitle ?? (canPick ? 'Model seç' : undefined)} right={headerRight}
        onSubtitlePress={canPick ? () => setPickerOpen(true) : undefined} />
      {rows.length === 0 ? record ? <View style={styles.fill} />
        : <HomeGreeting moving={appActive && screenFocused && !drawerOpen} avatar={agentTarget ? avatarFor({ agents, config, agentId: agentTarget.agent.id }) : null} /> : <MessageList rows={rows} scrollTo={scrollTo} onDecide={(id, decision, answer) => session.decide(id, decision, answer)}
        onAnswer={(id, body) => session.answer(id, body)} />}
      {limit && <UsageLimitSection key={limit.id} config={config} limit={limit} brand={brand || undefined}
        live={!historyIds.has(limit.id)} observedAt={seenAt.current.get(limit.id)!} owns={resumeOwner.owns} active={appActive && screenFocused}
        canSend={canSend && !state.streaming} session={session} persister={persister}
        onRetry={(kind) => {
          // A resume the person sends is a new turn: on the server it cancels the waiting automatic resume.
          if (kind === 'continue') session.send(SERVER_RESUME_PROMPT, [], [], { input: { auto_resume: 'continue' } });
          else if (limit.user?.text) session.send(limit.user.text, [], [], { input: { auto_resume: 'resend' } });
        }} />}
      <PendingApprovalStrip count={pending.length} onView={() => setScrollTo({ key: pending[0]!.key, nonce: Date.now() })} />
      {state.cliSessionId && <SubagentNotices config={config} agents={agents} cliSessionId={state.cliSessionId} chatId={record ? appChatIdFor(config, record.id) : null} />}
      {state.persistError && <Text style={styles.error}>Kaydedilemedi: {state.persistError}</Text>}
      {state.queue.length > 0 && <Text style={styles.note}>{state.queue.length} mesaj sırada</Text>}
      <SlashPanel groups={slashGroups} />
      {skillNotice && <Text style={styles.note}>{skillNotice}</Text>}
      {chosen.length > 0 && <View style={styles.chips}>
        {chosen.map((skill) => <TouchableOpacity key={skill.id} accessibilityRole="button" accessibilityLabel={`${skill.name} becerisini kaldır`}
          style={styles.chip} onPress={() => setChosen(chosen.filter((entry) => entry.id !== skill.id))}>
          <Text numberOfLines={1} style={styles.chipLabel}>{skill.name}</Text>
          <Icon name="X" size={12} color={colors.mutedForeground} strokeWidth={2} />
        </TouchableOpacity>)}
      </View>}
      <AttachmentChips items={files} onRemove={(key) => drafts.remove(key)} />
      <Composer value={draft} onChangeText={onDraftChange} onSubmit={submit} onStop={() => session.stop()}
        onAttach={canSend ? () => setAttachOpen(true) : undefined}
        planMode={planMode} onPlanMode={canSend && planModeAvailable(brand, agentChat) ? (on) => writePlanMode(planScope, on) : undefined} sendBlocked={uploading || failed}
        streaming={state.streaming} disabled={!canSend} placeholder={ollama ? 'Ollama sohbeti burada yazılamaz' : canSend ? 'Mesaj yaz' : 'Model seçilmedi'} />
    </KeyboardAware>
    <BottomSheet visible={attachOpen} title="Dosya ekle" onClose={() => setAttachOpen(false)}>
      <SheetRow label="Fotoğraf" detail="Galeriden seç" chevron onPress={() => addFiles(() => pickPhotos(MAX_ATTACHMENTS_PER_MESSAGE))} />
      <SheetRow label="Dosya" detail="PDF, metin ve diğer dosyalar" chevron onPress={() => addFiles(pickDocuments)} />
    </BottomSheet>
    {onPickTarget && catalogs && <TargetSheet visible={pickerOpen} onClose={() => setPickerOpen(false)} agents={agents} current={target}
      accounts={catalogs.accounts} accountsFailed={catalogs.accountsFailed} catalogs={catalogs.catalogs} status={catalogs.status} ensure={catalogs.ensure}
      ensureAccounts={catalogs.ensureAccounts} onSelect={onPickTarget}
      agentEfforts={(agent) => nativeAgentEfforts(agent, catalogs.accounts, catalogs.agentCatalogs)} />}
    <BottomSheet visible={effortOpen} title="Akıl yürütme" onClose={() => setEffortOpen(false)}>
      <SheetRow label="Varsayılan" selected={!currentEffort}
        onPress={() => {
          setEffortOpen(false);
          if (brandTarget) { const { effort: _dropped, ...rest } = brandTarget; onPickTarget?.(rest); }
          else if (agentTarget) onPickTarget?.({ kind: 'agent', agent: agentTarget.agent });
        }} />
      {efforts.map((effort) => <SheetRow key={effort} label={effortTitle(effort)} selected={currentEffort === effort}
        onPress={() => {
          setEffortOpen(false);
          if (brandTarget) onPickTarget?.({ ...brandTarget, effort });
          else if (agentTarget) onPickTarget?.({ ...agentTarget, effort });
        }} />)}
    </BottomSheet>
  </Screen>;
}

// What the chat's sub-agents handed to the person (H7.3e-1): a mark here, the thing itself in the sub-agent's screen.
function SubagentNotices({ config, agents, cliSessionId, chatId }: { config: MobileConnectionConfig; agents: Agent[]; cliSessionId: string; chatId: number | null }) {
  const router = useRouter();
  const waiting = useSubagentNotices(config, cliSessionId, chatId);
  return <SubagentNoticeStrip waiting={waiting} nameOf={(agentId) => avatarFor({ agents, config, agentId }).name}
    onOpen={({ sessionId, agentId }) => router.push({ pathname: '/alt-ajan', params: { sessionId, agentId, cli: cliSessionId, yer: placeOfConfig(config) } })} />;
}

function Loading({ title }: { title: string }) {
  return <Screen><ScreenHeader title={title} /><View style={styles.fill} /></Screen>;
}

// Start screen. The first agent is the default target; the "Model" sheet switches to another agent or a brand.
// Started from a project (`project`), the chat belongs to it and the title says so.
export function NewChatView({ config, title = 'Amadeus', headerRight, project }: { config: MobileConnectionConfig; title?: string; headerRight?: ReactNode; project?: { id: number; name: string; repoPath: string | null } }) {
  const { agents, status, retry } = useAgents(config);
  const [picked, setPicked] = useState<ChatTarget | null>(null);
  const catalogs = useModelCatalogs(config);
  const composer = useComposerState(config);
  const [draftScope] = useState(newDraftScope);
  // A brand choice needs its model list for the label and the effort levels; hooks stay above the early returns.
  const pickedBrand = picked?.kind === 'brand' ? picked.brand : null;
  const ensureCatalog = catalogs.ensure;
  useEffect(() => { if (pickedBrand) ensureCatalog(pickedBrand); }, [pickedBrand, ensureCatalog]);
  // A native agent (picked, or the default) needs its own model list for its effort levels; a Claude / Codex agent reads
  // nothing here, as before.
  const nativeList = useNativeBrands(config);
  const targetAgent = picked ? (picked.kind === 'agent' ? picked.agent : null) : agents.find((candidate) => candidate.brand !== 'ollama') ?? null;
  const ensureAgentCatalog = catalogs.ensureAgent;
  useEffect(() => { if (targetAgent && nativeList.includes(targetAgent.brand)) ensureAgentCatalog(targetAgent); }, [targetAgent, nativeList, ensureAgentCatalog]);
  // A picked agent follows the agent list as it is now (an edited agent, or another server's with the same id): its
  // effort stays only for the same brand, account and model and a level its list still offers (pickAgent).
  const reconciled = useMemo<ChatTarget | null>(() => {
    if (picked?.kind !== 'agent' || !picked.effort) return picked;
    const agent = agents.find((candidate) => candidate.id === picked.agent.id) ?? picked.agent;
    const next = pickAgent(agent, picked, nativeAgentEfforts(agent, catalogs.accounts, catalogs.agentCatalogs));
    return next.agent === picked.agent && next.effort === picked.effort ? picked : next;
  }, [picked, agents, catalogs.accounts, catalogs.agentCatalogs]);
  if (status === 'loading') return <Loading title={title} />;
  if (status === 'error') {
    return <Screen>
      <ScreenHeader title={title} />
      <View style={styles.center}>
        <EmptyState icon="CloudOff" title="Ajanlar yüklenemedi" />
        <IconButton icon={icons.refresh} label="Tekrar dene" onPress={retry} />
      </View>
    </Screen>;
  }
  // Ollama agents cannot be chatted with from the phone yet (see Conversation), so they are neither default nor offered.
  const defaultAgent = agents.find((candidate) => candidate.brand !== 'ollama');
  const target: ChatTarget | null = reconciled ?? (defaultAgent ? { kind: 'agent', agent: defaultAgent } : null);
  const brandCatalog = pickedBrand ? catalogs.catalogs[pickedBrand] ?? null : null;
  // A changed target is a new conversation object (it is baked into the session), so the draft lives out here.
  return <Conversation key={targetKey(target)} config={config} record={null} history={[]} target={target}
    title={project?.name ?? title} subtitle={target ? targetLabel(target, brandCatalog) : undefined} headerRight={headerRight}
    agents={agents} onPickTarget={setPicked} catalogs={catalogs} composer={composer} draftScope={draftScope} chatProject={project ? { id: project.id, repoPath: project.repoPath } : undefined} />;
}

function targetKey(target: ChatTarget | null): string {
  if (!target) return 'none';
  return target.kind === 'agent' ? `agent:${target.agent.id}:${target.effort ?? ''}` : `brand:${target.brand}:${target.model ?? ''}:${target.effort ?? ''}`;
}

// `routeTitle` is the name the opening row already showed; a notification's link has none, the chat's record then names it.
export function StoredChatView({ config, sessionId, title: routeTitle, placeName }: { config: MobileConnectionConfig; sessionId: number; title?: string; placeName?: string }) {
  const router = useRouter();
  const stored = useStoredChat(config, sessionId);
  const title = routeTitle || stored.record?.title?.trim() || 'Sohbet';
  const { agents, status: agentsStatus } = useAgents(config);
  const composer = useComposerState(config);
  // The session is built once from the stored chat; one that resends an agent's effort first waits (one bound in total)
  // for the agent as it is now: its brand kind and its model's levels decide the effort, not the stored row.
  const agentCheck = useStoredAgentCheck(config, stored.status === 'ready' ? stored.record : null, agents, agentsStatus);
  if (stored.status === 'loading' || (stored.status === 'ready' && !agentCheck)) return <Loading title={title} />;
  if (stored.status !== 'ready' || !stored.record) {
    return <Screen>
      <ScreenHeader title={title} />
      <View style={styles.center}>
        <EmptyState icon="CloudOff" title={stored.status === 'missing' ? 'Sohbet bulunamadı' : 'Yüklenemedi'} />
        <IconButton icon={icons.refresh} label="Tekrar dene" onPress={stored.retry} />
      </View>
    </Screen>;
  }
  const record = stored.record;
  const agent = agents.find((candidate) => candidate.id === record.agentId) ?? null;
  const subtitle = agent?.name ?? targetLabel({ kind: 'brand', brand: record.brand, ...(record.model ? { model: record.model } : {}),
    ...(record.effort ? { effort: record.effort } : {}) }, null);
  return <Conversation key={sessionId} config={config} record={record} workdir={stored.workdir} history={stored.items} target={null}
    agents={agents} agentsReady={agentsStatus !== 'loading'} agentsFailed={agentsStatus === 'error'} agentCheck={agentCheck ?? undefined} title={title} subtitle={placeName ? `${subtitle} · ${placeName}` : subtitle} composer={composer}
    // Sub-agents belong to the CLI session; a chat that has not run yet has none to show.
    headerRight={record.cliSessionId ? <IconButton icon="Users" strokeWidth={1.6} label="Yardımcı botlar" variant="plain" size={36}
      onPress={() => router.push({ pathname: '/alt-ajanlar', params: { cli: record.cliSessionId ?? '', title, yer: placeOfConfig(config) } })} /> : undefined} />;
}

const styles = StyleSheet.create({
  fill: { flex: 1, gap: spacing.lg },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  chips: { flexDirection: 'row', flexWrap: 'wrap', gap: spacing.sm },
  chip: { flexDirection: 'row', alignItems: 'center', gap: spacing.xs, maxWidth: '100%', backgroundColor: colors.secondary, borderRadius: 14, paddingHorizontal: spacing.md, paddingVertical: spacing.xs },
  chipLabel: { flexShrink: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, textAlign: 'center' },
});
