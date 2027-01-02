import { useRouter } from 'expo-router';
import { APPROVAL_MODES, approvalModeLabel, widensApproval } from '../../domain/approval-mode.ts';
import { useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { Keyboard, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { SafeAreaView, useSafeAreaInsets } from 'react-native-safe-area-context';
import { findActiveUsageLimit, SERVER_RESUME_PROMPT, type TranscriptItem } from '@amadeus/chat-core';
import { appChatIdFor, placeOfConfig } from '../../domain/places.ts';
import type { Agent, ApprovalMode, ChatSessionRecord, MobileConnectionConfig, PickedFile, PromptSkill } from '../../domain/entities.ts';
import { avatarFor, chatRowAvatar } from '../agent-avatar-model.ts';
import { toChatRows } from '../chat-view-model.ts';
import { font } from '../font.ts';
import { useKeyboardOpen } from '../hooks/use-keyboard-open.ts';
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
import { container, unread } from '../container.ts';
import { confirmOwner } from '../confirm-owner.ts';
import { ChatSheet } from './ChatSheet.tsx';
import { chatHref } from './sidebar/SidebarSections.tsx';
import { pickDocuments, pickPhotos } from '../pick-files.ts';
import { useStoredChat } from '../hooks/use-stored-chat.ts';
import { createAttachmentDrafts, type AttachmentDrafts } from '../../application/attachment-drafts.ts';
import { MAX_ATTACHMENTS_PER_MESSAGE } from '../../application/attachment-rules.ts';
import { attachmentTargetFor } from '../../application/attachment-target.ts';
import { availableChatSkills, chatSkillAgentMissingNotice, chatSkillCheck, chatSkillRemovalNotice, prepareChatPrompt, splitChosenSkills, type SkillTarget } from '../../application/chat-skills.ts';
import { loadPlanMode, newDraftScope, planModeAvailable, readPlanMode, sessionScope, subscribePlanMode, unlinkPlanMode, writePlanMode } from '../../application/chat-plan-mode.ts';
import { effortsFor, effortTitle, pickAgent, targetWords, type ChatTarget } from '../../application/chat-target.ts';
import { matchesSlashQuery, pickableSkills, slashMenuQuery } from '../slash-menu-model.ts';
import { icons } from '../navigation.ts';
import type { UserRow } from '../step-summary.ts';
import { colors, spacing, typography } from '../theme.ts';
import { AttachmentChips } from './AttachmentChips.tsx';
import { BottomSheet } from './BottomSheet.tsx';
import { Composer } from './Composer.tsx';
import { ContextGauge } from './ContextGauge.tsx';
import { HomeGreeting } from './HomeGreeting.tsx';
import { KeyboardAware } from './KeyboardAware.tsx';
import { MessageList, type ScrollTarget } from './MessageList.tsx';
import { PendingApprovalStrip } from './PendingApprovalStrip.tsx';
import { Screen } from './Screen.tsx';
import { LoadFailed } from './LoadState.tsx';
import { PlusMenu } from './PlusMenu.tsx';
import { TopButtons } from './ScreenHeader.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';
import { TabBar } from './TabBar.tsx';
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
  // Who answers, for a stored chat (a new one says its target).
  answers?: { name: string; effort?: string };
  // Under the greeting: the project or the computer a new chat belongs to.
  place?: string;
  onNewChat: () => void;
  // Reads the stored chat again (its project changed).
  onReload?: () => void;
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
  // The approval mode chosen on this screen; null: the chat's or the bot's own.
  mode: ApprovalMode | null;
  setMode: (mode: ApprovalMode | null) => void;
  // Files for the next message; they survive a target change like the draft does.
  drafts: AttachmentDrafts;
}
function useComposerState(config: MobileConnectionConfig): ComposerState {
  const [draft, setDraft] = useState('');
  const [chosen, setChosen] = useState<PromptSkill[]>([]);
  const [mode, setMode] = useState<ApprovalMode | null>(null);
  const configRef = useRef(config);
  configRef.current = config;
  const [drafts] = useState(() => createAttachmentDrafts({ repository: container.attachments, getConfig: () => configRef.current }));
  // Leaving the chat screen for good: files uploaded for a message that was never sent go back to the gateway.
  useEffect(() => () => drafts.dispose(), [drafts]);
  return { draft, setDraft, chosen, setChosen, mode, setMode, drafts };
}

// Header, messages, status lines and composer for one live conversation.
function Conversation({ config, record, workdir = null, history, target, title, answers, place, onNewChat, onReload, agents = [], agentsReady = true, agentsFailed = false, agentCheck, onPickTarget, catalogs, composer, chatProject, draftScope = 'draft:0' }: ConversationProps) {
  const { draft, setDraft: onDraftChange, chosen, setChosen, drafts } = composer;
  const { items: files, uploading, failed } = useAttachmentDrafts(drafts);
  const [plusOpen, setPlusOpen] = useState(false);
  const [skillsOpen, setSkillsOpen] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const [dockHeight, setDockHeight] = useState(0);
  const router = useRouter();
  const insets = useSafeAreaInsets();
  const keyboardOpen = useKeyboardOpen();
  // Ollama chats need history replay and a locally minted session id (the desktop does both); not on the phone yet.
  const brand = record?.brand ?? (target?.kind === 'agent' ? target.agent.brand : target?.brand) ?? '';
  const planScope = record ? sessionScope(appChatIdFor(config, record.id)) : draftScope;
  // A native brand's plan mode needs an agent (H3.6g): a stored chat's own, or a new chat's pick.
  const agentChat = record ? Boolean(record.agentId) : target?.kind === 'agent';
  // A remounted new-chat conversation (target changed) must not keep writing into the previous one's saved chat.
  useEffect(() => () => unlinkPlanMode(draftScope), [draftScope]);
  // Re-renders when the server's provider catalog replaces the built-in native brand list (plan mode, effort below).
  useNativeBrands(config);
  // Most specific first, as on the desktop (chat-approval-default.ts).
  const botMode = (target?.kind === 'agent' ? target.agent : agents.find((agent) => agent.id === record?.agentId))?.approvalMode;
  const approvalMode = composer.mode ?? record?.approvalMode ?? botMode ?? 'ask';
  const modeNow = useRef(approvalMode);
  modeNow.current = approvalMode;
  const { session, state, persister } = useChatConversation({ approvalMode: () => modeNow.current, config, record, workdir, history, target, chatProject, planScope, brand, agentChat, agentCheck });
  // A usage limit at the end of the chat: its card above the composer (VPS-3). A limit already in the loaded history is
  // not "live" (its reset time was not seen now); the time a limit was first seen places a wall-clock reset text.
  const appActive = useAppActive();
  // The app went to the background with the chat still on screen: a server's turn the chat was only watching is let
  // go (ChatSession.detachWatched: no cancel, nothing stored); the card's read when the app comes back brings it in
  // again, once. The chat's own turn is left as it was.
  useEffect(() => { if (!appActive) session.detachWatched(); }, [appActive, session]);
  const resumeOwner = useServerOwnsResume(config, appActive);
  const screenFocused = useScreenFocused();
  const [historyIds] = useState(() => new Set(history.map((item) => item.id)));
  const seenAt = useRef(new Map<string, Date>());
  const limit = useMemo(() => (state.streaming ? null : findActiveUsageLimit(state.transcript.items)),
    [state.streaming, state.transcript.items]);
  if (limit && !seenAt.current.has(limit.id)) seenAt.current.set(limit.id, new Date());
  const planMode = useSyncExternalStore(subscribePlanMode, () => readPlanMode(planScope));
  // A saved chat's stored choice loads asynchronously; it counts as off until then.
  useEffect(() => { void loadPlanMode(planScope); }, [planScope]);
  const [modeOpen, setModeOpen] = useState(false);
  const [modeError, setModeError] = useState<string | null>(null);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [effortOpen, setEffortOpen] = useState(false);
  const [scrollTo, setScrollTo] = useState<ScrollTarget | null>(null);
  const { skills, ensureLoaded } = usePromptSkills(config);
  const allRows = useMemo(() => toChatRows(state.transcript.items, state.streaming), [state.transcript.items, state.streaming]);
  // How full the model's memory is stands in the chat's menu, not between the messages.
  const rows = useMemo(() => allRows.filter((row) => row.kind !== 'context'), [allRows]);
  const usage = allRows.find((row) => row.kind === 'context')?.usage;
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
  // Whether anything new here was seen: while the chat is in front, and once more as it goes.
  const savedId = persister.sessionId;
  useEffect(() => {
    if (savedId === null || !appActive || !screenFocused) return;
    const mark = () => unread.markSeen(appChatIdFor(config, savedId), record ?? undefined);
    mark();
    return mark;
  }, [savedId, appActive, screenFocused, state.streaming]);
  // More freedom asks who is holding the phone; the choice is kept with the chat and reaches a turn already going.
  const pickMode = async (next: ApprovalMode) => {
    setModeOpen(false);
    const before = modeNow.current;
    if (next === before) return;
    if (widensApproval(before, next)) {
      await new Promise((resolve) => setTimeout(resolve, SHEET_SWAP_MS));
      if (!await confirmOwner(`Onay modunu "${approvalModeLabel(next)}" yap`)) return;
    }
    setModeError(null);
    composer.setMode(next);
    try {
      if (persister.sessionId !== null) await container.chatLibrary.updateSession(config, persister.sessionId, { approvalMode: next });
    } catch {
      composer.setMode(before);
      setModeError('Onay modu değiştirilemedi. Karşı taraftaki Amadeus eski olabilir.');
      return;
    }
    const running = session.getState();
    if (!running.streaming || !running.cliSessionId) return;
    await container.chatTransport.setApprovalMode?.(config, running.cliSessionId, next)
      .catch(() => setModeError('Çalışan iş eski onay moduyla sürebilir. Yeni mod sonraki mesajda geçerli.'));
  };
  const submit = () => {
    void ensureNotificationPermission();
    // Like desktop preparePrompt: the text leads with `/name` tokens for exactly the skill ids that go out.
    const prepared = prepareChatPrompt(eligibleSkills, chosen.map((skill) => skill.id), draft,
      { catalogLoaded: skillsReady, knownSkills: [...chosen, ...skills] });
    session.send(prepared.text, prepared.skillIds, drafts.take());
    const dropped = chosen.filter((skill) => prepared.missingIds.includes(skill.id));
    setChosen([]); setSkillNotice(dropped.length > 0 ? removalNotice(dropped.map((skill) => skill.name)) : null); onDraftChange('');
  };
  // The same words and files once more; `/name` at the start brings its skill back (desktop resendMessage).
  const askAgain = async (question: UserRow) => {
    const known = question.text.startsWith('/') ? await container.skills.promptSkills(config).catch(() => skills) : skills;
    if (session.getState().streaming) return;
    const prepared = prepareChatPrompt(availableChatSkills(known, skillTarget), [], question.text, { catalogLoaded: skillsReady, knownSkills: known });
    session.send(prepared.text, prepared.skillIds, question.attachments ?? []);
  };
  const attachTarget = attachmentTargetFor(record, target, agents);
  // Files uploaded for another target may not suit this one (the picker keeps them across a target change).
  const attachTargetKey = JSON.stringify(attachTarget);
  useEffect(() => { void drafts.revalidate(attachTarget); }, [attachTargetKey, drafts]);
  const addFiles = (pick: () => Promise<PickedFile[]>) => {
    pick().then((picked) => { if (picked.length > 0) void drafts.add(picked, attachTarget); }, () => {});
  };
  const pending = useMemo(() => rows.filter((row) => (row.kind === 'approval' || row.kind === 'plan' || row.kind === 'question' || row.kind === 'plugin_install')
    && row.card.decision === null), [rows]);
  // The target is fixed once the chat has a message; before that a new chat can still change it.
  const cli = state.cliSessionId ?? record?.cliSessionId ?? null;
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
  const pickable = useMemo(() => pickableSkills(eligibleSkills, '', chosen.map((skill) => skill.id)), [eligibleSkills, chosen]);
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
    if (matchesSlashQuery(['Onay modu', ...APPROVAL_MODES.map((mode) => mode.label)], query)) {
      commands.push({ id: 'approval-mode', label: 'Onay modu', detail: approvalModeLabel(approvalMode), onPress: () => { onDraftChange(''); setModeOpen(true); } });
    }
    if (commands.length > 0) groups.push({ title: 'Komutlar', options: commands });
    const options = pickableSkills(eligibleSkills, query, chosen.map((skill) => skill.id)).map((skill) => ({
      id: skill.id, label: skill.name, detail: skill.description,
      onPress: () => { setSkillNotice(null); setChosen([...chosen, skill]); onDraftChange(''); },
    }));
    if (options.length > 0) groups.push({ title: 'Beceriler', options });
    return groups;
  }, [query, canPick, efforts.length, currentEffort, approvalMode, eligibleSkills, chosen, onDraftChange]);
  const words = target ? targetWords(target, brandTarget && catalogs ? catalogs.catalogs[brandTarget.brand] ?? null : null) : answers;
  const pickEffort = (effort?: string) => {
    setEffortOpen(false);
    if (brandTarget) { const { effort: _dropped, ...rest } = brandTarget; onPickTarget?.(effort ? { ...rest, effort } : rest); }
    else if (agentTarget) onPickTarget?.({ kind: 'agent', agent: agentTarget.agent, ...(effort ? { effort } : {}) });
  };
  const botId = record ? record.agentId : target?.kind === 'agent' ? target.agent.id : null;
  const face = chatRowAvatar(botId, (agentId) => avatarFor({ agents: target?.kind === 'agent' ? [target.agent] : agents, config, agentId }));
  const fresh = rows.length === 0;
  const top = insets.top + 54;
  return <SafeAreaView style={styles.root} edges={['bottom']}>
    <KeyboardAware>
      {!fresh ? <MessageList rows={rows} busy={state.streaming} top={top} scrollTo={scrollTo} onDecide={(id, decision, answer) => session.decide(id, decision, answer)}
        onAnswer={(id, body) => session.answer(id, body)} onRetry={canSend ? (question) => void askAgain(question) : undefined} />
        : record ? <View style={styles.fill} />
          : <HomeGreeting typing={keyboardOpen} note={place} />}
      <View style={styles.dock} onLayout={(event) => setDockHeight(event.nativeEvent.layout.height)}>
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
        {state.watching && <Text style={styles.note}>Başka bir yerde başlatıldı, soru iş bitince görünür</Text>}
        {state.queue.length > 0 && <Text style={styles.note}>{state.queue.length} mesaj sırada</Text>}
        <SlashPanel groups={slashGroups} />
        {modeError && <Text accessibilityRole="alert" style={styles.error}>{modeError}</Text>}
        {skillNotice && <Text style={styles.note}>{skillNotice}</Text>}
        {chosen.length > 0 && <View style={styles.chips}>
          {chosen.map((skill) => <TouchableOpacity key={skill.id} accessibilityRole="button" accessibilityLabel={`${skill.name} becerisini kaldır`}
            style={styles.chip} onPress={() => setChosen(chosen.filter((entry) => entry.id !== skill.id))}>
            <Text numberOfLines={1} style={styles.chipLabel}>{skill.name}</Text>
            <Icon name="X" size={16} color={colors.mutedForeground} />
          </TouchableOpacity>)}
        </View>}
        <AttachmentChips items={files} onRemove={(key) => drafts.remove(key)} />
        <Composer value={draft} onChangeText={onDraftChange} onSubmit={submit} onStop={() => session.stop()}
          onPlus={canSend ? () => { Keyboard.dismiss(); setPlusOpen(true); } : undefined} plusOpen={plusOpen}
          model={words ? { ...words, ...(brand ? { brand } : {}), avatar: face, ...(canPick ? { onPress: () => { Keyboard.dismiss(); setPickerOpen(true); } } : {}) } : canPick ? { name: 'Model seç', onPress: () => setPickerOpen(true) } : undefined}
          planMode={planMode && canSend && planModeAvailable(brand, agentChat)} onPlanOff={() => writePlanMode(planScope, false)} sendBlocked={uploading || failed}
          streaming={state.streaming} disabled={!canSend} placeholder={ollama ? 'Ollama sohbeti burada yazılamaz' : !canSend ? 'Model seçilmedi' : fresh ? 'Mesaj yaz' : 'Yanıtla'} />
      </View>
      {!keyboardOpen && <TabBar />}
    </KeyboardAware>
    <View pointerEvents="none" style={[styles.statusStrip, { height: insets.top }]} />
    <View pointerEvents="box-none" style={[styles.top, { top: insets.top + spacing.xs }]}>
      <TopButtons actions={fresh && !record ? [{ icon: icons.search, label: 'Ara', onPress: () => router.push('/sohbetler?ara=1' as never) }]
        : [{ icon: 'SquarePen', label: 'Yeni sohbet', onPress: onNewChat }, { icon: icons.more, label: 'Diğer', onPress: () => { Keyboard.dismiss(); setMenuOpen(true); } }]} />
    </View>
    {plusOpen && <PlusMenu bottom={insets.bottom + TAB_HEIGHT + dockHeight + spacing.sm} onClose={() => setPlusOpen(false)}
      onPhoto={() => addFiles(() => pickPhotos(MAX_ATTACHMENTS_PER_MESSAGE))} onFile={() => addFiles(pickDocuments)}
      onSkills={() => { ensureLoaded(); setSkillsOpen(true); }} approval={{ label: approvalModeLabel(approvalMode), onPress: () => setModeOpen(true) }}
      plan={planModeAvailable(brand, agentChat) ? { on: planMode, onChange: (on) => writePlanMode(planScope, on) } : undefined} />}
    <BottomSheet visible={skillsOpen} title="Beceriler" onClose={() => setSkillsOpen(false)}>
      {pickable.length === 0 ? <Text style={styles.note}>Bu sohbette kullanılabilecek beceri yok</Text>
        : <SheetGroup>{pickable.map((skill) => <SheetRow key={skill.id} label={skill.name} detail={skill.description}
          onPress={() => { setSkillNotice(null); setChosen([...chosen, skill]); setSkillsOpen(false); }} />)}</SheetGroup>}
    </BottomSheet>
    <BottomSheet visible={modeOpen} title="Onay modu" onClose={() => setModeOpen(false)}>
      <SheetGroup>
        {APPROVAL_MODES.map((mode) => <SheetRow key={mode.id} label={mode.label} detail={mode.detail} detailLines={4} selected={mode.id === approvalMode} onPress={() => void pickMode(mode.id)} />)}
      </SheetGroup>
    </BottomSheet>
    <ChatSheet visible={menuOpen} onClose={() => setMenuOpen(false)} config={config} title={title} busy={state.streaming}
      chat={savedId === null ? null : { id: savedId, chatProjectId: record ? record.chatProjectId : chatProject?.id ?? null, archivedAt: record?.archivedAt }}
      onMoved={() => (onReload ? onReload() : savedId !== null && router.replace(chatHref({ id: appChatIdFor(config, savedId), title }) as never))} 
      onRenamed={(name) => (record ? router.setParams({ title: name }) : savedId !== null && router.replace(chatHref({ id: appChatIdFor(config, savedId), title: name }) as never))} onGone={onNewChat}>
      <SheetGroup>
        {cli && <SheetRow icon="RobotHead" label="Yardımcı botlar" chevron onPress={() => {
          setMenuOpen(false);
          router.push({ pathname: '/alt-ajanlar', params: { cli, title, yer: placeOfConfig(config) } });
        }} />}
        {words && <SheetRow icon="Chat" label={words.name} detail={[words.effort, place].filter(Boolean).join(' · ') || undefined} />}
        {usage && <SheetRow icon="Brain" label="Sohbet belleği" trailing={<ContextGauge usage={usage} />} />}
      </SheetGroup>
    </ChatSheet>
    {onPickTarget && catalogs && <TargetSheet visible={pickerOpen} onClose={() => setPickerOpen(false)} agents={agents} current={target}
      avatarOf={(agentId) => avatarFor({ agents, config, agentId })} accounts={catalogs.accounts} accountsFailed={catalogs.accountsFailed} catalogs={catalogs.catalogs} status={catalogs.status} ensure={catalogs.ensure}
      ensureAccounts={catalogs.ensureAccounts} onSelect={onPickTarget}
      effort={efforts.length > 0 ? { value: currentEffort ? effortTitle(currentEffort) : 'Varsayılan', onOpen: () => { setPickerOpen(false); setTimeout(() => setEffortOpen(true), SHEET_SWAP_MS); } } : undefined}
      agentEfforts={(agent) => nativeAgentEfforts(agent, catalogs.accounts, catalogs.agentCatalogs)} />}
    <BottomSheet visible={effortOpen} title="Akıl yürütme" onClose={() => setEffortOpen(false)}>
      <SheetGroup>
        <SheetRow label="Varsayılan" selected={!currentEffort} onPress={() => pickEffort()} />
        {efforts.map((effort) => <SheetRow key={effort} label={effortTitle(effort)} selected={currentEffort === effort} onPress={() => pickEffort(effort)} />)}
      </SheetGroup>
    </BottomSheet>
  </SafeAreaView>;
}

// The bottom menu's height (TabBar), and the time iOS needs to put one sheet away before the next may come.
const TAB_HEIGHT = 54;
const SHEET_SWAP_MS = 400;

// What the chat's sub-agents handed to the person (H7.3e-1): a mark here, the thing itself in the sub-agent's screen.
function SubagentNotices({ config, agents, cliSessionId, chatId }: { config: MobileConnectionConfig; agents: Agent[]; cliSessionId: string; chatId: number | null }) {
  const router = useRouter();
  const waiting = useSubagentNotices(config, cliSessionId, chatId);
  return <SubagentNoticeStrip waiting={waiting} nameOf={(agentId) => avatarFor({ agents, config, agentId }).name}
    onOpen={({ sessionId, agentId }) => router.push({ pathname: '/alt-ajan', params: { sessionId, agentId, cli: cliSessionId, yer: placeOfConfig(config) } })} />;
}

// A chat on its way, or one that did not come: the buttons are there already.
function Waiting({ children }: { children?: ReactNode }) {
  return <Screen tabs><View style={styles.waitingTop}><TopButtons /></View><View style={styles.center}>{children}</View></Screen>;
}

// Start screen. The first agent is the default target; the "Model" sheet switches to another agent or a brand.
// Started from a project (`project`), the chat belongs to it and the title says so.
export function NewChatView({ config, place, project, agentId, onNewChat }: { config: MobileConnectionConfig; place?: string; project?: { id: number; name: string; repoPath: string | null }; agentId?: string; onNewChat: () => void }) {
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
  // The bot the chat was opened for, else the first one. Ollama bots cannot be chatted with from the phone yet.
  const firstAgent = agents.find((candidate) => candidate.id === agentId && candidate.brand !== 'ollama') ?? agents.find((candidate) => candidate.brand !== 'ollama') ?? null;
  const targetAgent = picked ? (picked.kind === 'agent' ? picked.agent : null) : firstAgent;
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
  if (status === 'loading') return <Waiting />;
  if (status === 'error') return <Waiting><LoadFailed title={placeOfConfig(config) === 'mac' ? 'Bilgisayarına ulaşılamıyor' : 'Ajanlar yüklenemedi'} onRetry={retry} /></Waiting>;
  const target: ChatTarget | null = reconciled ?? (firstAgent ? { kind: 'agent', agent: firstAgent } : null);
  // A changed target is a new conversation object (it is baked into the session), so the draft lives out here.
  return <Conversation key={targetKey(target)} config={config} record={null} history={[]} target={target}
    title={project?.name ?? 'Yeni sohbet'} place={project?.name ?? place} onNewChat={onNewChat}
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
  if (stored.status === 'loading' || (stored.status === 'ready' && !agentCheck)) return <Waiting />;
  if (stored.status !== 'ready' || !stored.record) {
    return <Waiting><LoadFailed title={stored.status === 'missing' ? 'Sohbet bulunamadı' : 'Yüklenemedi'} onRetry={stored.retry} /></Waiting>;
  }
  const record = stored.record;
  const agent = agents.find((candidate) => candidate.id === record.agentId) ?? null;
  const answers = agent ? { name: agent.name } : targetWords({ kind: 'brand', brand: record.brand, ...(record.model ? { model: record.model } : {}),
    ...(record.effort ? { effort: record.effort } : {}) }, null);
  return <Conversation key={sessionId} config={config} record={record} workdir={stored.workdir} history={stored.items} target={null}
    agents={agents} agentsReady={agentsStatus !== 'loading'} agentsFailed={agentsStatus === 'error'} agentCheck={agentCheck ?? undefined} title={title} answers={answers} place={placeName} composer={composer} onReload={stored.retry}
    onNewChat={() => router.dismissTo(`/?fresh=${Date.now()}` as never)} />;
}

const styles = StyleSheet.create({
  root: { flex: 1, backgroundColor: colors.background },
  statusStrip: { position: 'absolute', top: 0, left: 0, right: 0, backgroundColor: colors.background },
  top: { position: 'absolute', left: 22, right: 22 },
  waitingTop: { paddingTop: spacing.xs },
  dock: { paddingHorizontal: spacing.md, gap: 10 },
  fill: { flex: 1 },
  center: { flex: 1, alignItems: 'center', justifyContent: 'center' },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingHorizontal: 10 },
  chips: { flexDirection: 'row', flexWrap: 'wrap', gap: spacing.sm },
  chip: { minHeight: 36, flexDirection: 'row', alignItems: 'center', gap: 6, maxWidth: '100%', backgroundColor: colors.surface, borderRadius: 18, paddingHorizontal: 14 },
  chipLabel: { flexShrink: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, textAlign: 'center' },
});
