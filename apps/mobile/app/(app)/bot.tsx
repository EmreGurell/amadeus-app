import { Redirect, useLocalSearchParams, useRouter } from 'expo-router';
import { useEffect, useRef, useState } from 'react';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { brandTitle } from '../../src/application/chat-target.ts';
import { saveBot } from '../../src/application/save-bot.ts';
import { APPROVAL_MODES, approvalModeLabel, widensApproval } from '../../src/domain/approval-mode.ts';
import { BLANK_BOT_PERSONA, type BotDetail, type BotForm, type BotSkill } from '../../src/domain/bot.ts';
import type { ApprovalMode, MobileConnectionConfig } from '../../src/domain/entities.ts';
import { avatarFor } from '../../src/presentation/agent-avatar-model.ts';
import { AgentAvatar } from '../../src/presentation/components/AgentAvatar.tsx';
import { BottomSheet } from '../../src/presentation/components/BottomSheet.tsx';
import { Button } from '../../src/presentation/components/Button.tsx';
import { Field } from '../../src/presentation/components/Field.tsx';
import { KeyboardAware } from '../../src/presentation/components/KeyboardAware.tsx';
import { LoadFailed } from '../../src/presentation/components/LoadState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { Section } from '../../src/presentation/components/Section.tsx';
import { SheetGroup, SheetRow } from '../../src/presentation/components/SheetRow.tsx';
import { TargetSheet } from '../../src/presentation/components/TargetSheet.tsx';
import { confirmDelete } from '../../src/presentation/confirm-delete.ts';
import { confirmOwner } from '../../src/presentation/confirm-owner.ts';
import { container } from '../../src/presentation/container.ts';
import { font } from '../../src/presentation/font.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useModelCatalogs } from '../../src/presentation/hooks/use-model-catalogs.ts';
import { colors, spacing, typography } from '../../src/presentation/theme.ts';

const NEW: BotForm = { name: '', task: '', persona: BLANK_BOT_PERSONA, brand: 'claude', model: null, approvalMode: 'ask' };
// The time iOS needs to put one window away before the next may come.
const SWAP_MS = 400;

interface Loaded { bot: BotDetail | null; skills: BotSkill[]; taken: string[] }

/** A bot's own page: a new one (no id), or the settings of one there is. */
export default function Bot() {
  const { id } = useLocalSearchParams<{ id?: string }>();
  const { config } = useConnectionConfig();
  const [loaded, setLoaded] = useState<Loaded | null>(null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!config) return undefined;
    let live = true;
    setLoaded(null); setFailed(false);
    Promise.all([id ? container.bots.get(config, id) : null, container.bots.skills(config), container.agents.list(config)])
      .then(([bot, skills, agents]) => { if (live) setLoaded({ bot, skills, taken: agents.map((agent) => agent.id) }); }, () => { if (live) setFailed(true); });
    return () => { live = false; };
  }, [config?.baseUrl, config?.deviceToken, id, attempt]);
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  if (!loaded) return <Screen><ScreenHeader title={id ? 'Bot' : 'Yeni bot'} back="/ajanlar" />{failed && <LoadFailed title="Bot yüklenemedi" onRetry={() => setAttempt(attempt + 1)} />}</Screen>;
  return <Editor key={`${config.baseUrl}:${id ?? ''}:${attempt}`} config={config} {...loaded} />;
}

function Editor({ config, bot, skills, taken }: Loaded & { config: MobileConnectionConfig }) {
  const router = useRouter();
  const catalogs = useModelCatalogs(config);
  const [form, setForm] = useState<BotForm>(bot ?? NEW);
  const [skillIds, setSkillIds] = useState<string[]>(bot?.skillIds ?? []);
  // The bot as stored: after a save that only half worked, the next one goes on from there.
  const stored = useRef(bot);
  const [modelOpen, setModelOpen] = useState(false);
  const [modeOpen, setModeOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const edit = (next: Partial<BotForm>) => { setForm((now) => ({ ...now, ...next })); setError(''); };
  const leave = () => (router.canGoBack() ? router.back() : router.replace('/ajanlar' as never));
  const attempt = async (work: () => Promise<boolean>) => {
    setBusy(true); setError('');
    try { if (await work()) leave(); }
    catch (failure) { setError(failure instanceof Error && failure.message ? failure.message : 'Kaydedilemedi'); }
    finally { setBusy(false); }
  };
  const save = () => attempt(async () => {
    const saved = await saveBot({ bots: container.bots, config, before: stored.current, form, skillIds, skills, taken });
    stored.current = saved.bot;
    if (saved.failed.length === 0) return true;
    setError(`Bot kaydedildi ama şunlar değiştirilemedi: ${saved.failed.join(', ')}. Yeniden kaydetmeyi dene.`);
    return false;
  });
  const remove = async () => {
    if (!await confirmDelete('Bot silinsin mi?', `“${stored.current!.name}” kalıcı olarak silinir. Onunla yaptığın sohbetler kalır.`)) return;
    await attempt(async () => { await container.bots.remove(config, stored.current!.id); return true; });
  };
  const pickMode = async (next: ApprovalMode) => {
    setModeOpen(false);
    if (widensApproval(form.approvalMode, next)) {
      await new Promise((resolve) => setTimeout(resolve, SWAP_MS));
      if (!await confirmOwner(`Onay modunu "${approvalModeLabel(next)}" yap`)) return;
    }
    edit({ approvalMode: next });
  };
  const offered = (kind: BotSkill['kind']) => skills.filter((skill) => skill.kind === kind && (skill.active || skillIds.includes(skill.id)));
  const list = (title: string, kind: BotSkill['kind']) => { const all = offered(kind); return all.length > 0 && <Section title={title}>
    <SheetGroup>{all.map((skill) => { const on = skillIds.includes(skill.id); return <SheetRow key={skill.id} label={skill.name} detail={skill.description || undefined}
selected={on} disabled={busy}
      onPress={() => { setSkillIds(on ? skillIds.filter((entry) => entry !== skill.id) : [...skillIds, skill.id]); setError(''); }} />; })}</SheetGroup>
  </Section>; };
  const model = form.model ? catalogs.catalogs[form.brand]?.models.find((entry) => entry.id === form.model)?.label ?? form.model : 'Varsayılan';
  return <Screen>
    <KeyboardAware>
      <ScrollView style={styles.fill} contentContainerStyle={styles.content} keyboardShouldPersistTaps="handled" keyboardDismissMode="interactive">
        <ScreenHeader title={stored.current?.name ?? 'Yeni bot'} back="/ajanlar" />
        {bot && <View style={styles.face}><AgentAvatar avatar={avatarFor({ agents: [{ ...bot }], config, agentId: bot.id })} size={88} shape="circle" /></View>}
        <Field label="Adı" value={form.name} onChangeText={(name) => edit({ name })} maxLength={80} />
        <Field label="Ne yapsın?" value={form.task} onChangeText={(task) => edit({ task })} multiline scrollEnabled={false} textAlignVertical="top" style={styles.tall} />
        <Field label="Nasıl davransın?" value={form.persona} onChangeText={(persona) => edit({ persona })} multiline scrollEnabled={false} textAlignVertical="top" style={styles.tall} />
        <SheetGroup>
          <SheetRow label="Model" detail={brandTitle(form.brand)} value={model} chevron onPress={() => setModelOpen(true)} />
          <SheetRow label="Onay modu" value={approvalModeLabel(form.approvalMode)} chevron onPress={() => setModeOpen(true)} />
        </SheetGroup>
        {list('Ulaştığı uygulamalar', 'app')}
        {list('Beceriler', 'skill')}
        {stored.current && <Button label="Botu sil" variant="destructive" disabled={busy} onPress={() => void remove()} style={styles.remove} />}
      </ScrollView>
      <View style={styles.foot}>
        {error !== '' && <Text accessibilityRole="alert" style={styles.error}>{error}</Text>}
        <Button label={busy ? 'Kaydediliyor' : stored.current ? 'Kaydet' : 'Botu oluştur'} disabled={busy || !form.name.trim() || !form.task.trim() || !form.persona.trim()} onPress={() => void save()} style={styles.save} />
      </View>
    </KeyboardAware>
    <TargetSheet brandsOnly visible={modelOpen} onClose={() => setModelOpen(false)} agents={[]} current={{ kind: 'brand', brand: form.brand, ...(form.model ? { model: form.model } : {}) }}
      accounts={catalogs.accounts} accountsFailed={catalogs.accountsFailed} catalogs={catalogs.catalogs} status={catalogs.status} ensure={catalogs.ensure} ensureAccounts={catalogs.ensureAccounts}
      onSelect={(target) => { if (target.kind === 'brand') edit({ brand: target.brand, model: target.model ?? null }); }} />
    <BottomSheet visible={modeOpen} title="Onay modu" onClose={() => setModeOpen(false)}>
      <SheetGroup>{APPROVAL_MODES.map((mode) => <SheetRow key={mode.id} label={mode.label} detail={mode.detail} detailLines={4} selected={mode.id === form.approvalMode} onPress={() => void pickMode(mode.id)} />)}</SheetGroup>
    </BottomSheet>
  </Screen>;
}

const styles = StyleSheet.create({
  // As wide as the window: the floating button stands a little outside the text.
  fill: { flex: 1, marginHorizontal: -22 },
  content: { gap: spacing.lg, paddingHorizontal: 22, paddingBottom: spacing.xl },
  face: { alignItems: 'center' },
  tall: { minHeight: 96 },
  foot: { gap: spacing.sm, paddingVertical: spacing.sm },
  save: { minHeight: 50, borderRadius: 25 },
  remove: { marginTop: spacing.md },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
});
