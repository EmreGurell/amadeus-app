import { useEffect, useRef, useState } from 'react';
import { Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import { brandTitle, firstActiveAccount, pickAgent, SELECTABLE_BRANDS, withModel, type BrandChatTarget, type ChatTarget } from '../../application/chat-target.ts';
import type { Agent, BrandAccount, ModelCatalog } from '../../domain/entities.ts';
import { font, sans } from '../font.ts';
import type { CatalogStatus } from '../hooks/use-model-catalogs.ts';
import { AGENTS_TAB, filterPickerRows, initialPickerTab, PICKER_BRANDS } from '../model-picker.ts';
import { colors, spacing, typography } from '../theme.ts';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { BottomSheet } from './BottomSheet.tsx';
import { ProviderLogo } from './ProviderLogo.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';
import { Icon } from './Icon.tsx';

// Desktop ModelPickerPanel adapted to horizontal tabs; only the list scrolls vertically.
export function TargetSheet({ visible, onClose, agents, accounts, accountsFailed, catalogs, status, ensure, ensureAccounts, current, onSelect, agentEfforts, effort, avatarOf, brandsOnly = false }: {
  // A bot's face in the list.
  avatarOf?: (agentId: string) => AgentAvatarModel;
  // A bot's own model: other bots are no choice.
  brandsOnly?: boolean;
  visible: boolean;
  onClose: () => void;
  agents: Agent[];
  accounts: BrandAccount[] | null;
  accountsFailed: boolean;
  catalogs: Record<string, ModelCatalog>;
  status: Record<string, CatalogStatus>;
  ensure: (brand: string) => void;
  ensureAccounts: () => void;
  current: ChatTarget | null;
  onSelect: (target: ChatTarget) => void;
  // How hard the chosen model thinks; its own sheet follows this one.
  effort?: { value: string; onOpen: () => void };
  // An agent's effort levels as loaded now (null: not loaded); re-picking the same agent keeps its effort only if the
  // level is still offered. Absent: no list, so no effort is kept.
  agentEfforts?: (agent: Agent) => readonly string[] | null;
}) {
  const usableBrands = SELECTABLE_BRANDS.filter((brand) => accounts?.some((account) => account.brand === brand && account.active));
  const firstTab = () => { const first = initialPickerTab(current, usableBrands); return brandsOnly && first === AGENTS_TAB ? usableBrands[0] ?? SELECTABLE_BRANDS[0] : first; };
  const [tab, setTab] = useState(firstTab);
  const [query, setQuery] = useState('');
  const listRef = useRef<ScrollView>(null);
  const tabsRef = useRef<ScrollView>(null);
  const opening = useRef(false);
  const pendingInitialTab = useRef(false);
  useEffect(() => {
    if (visible && !opening.current) {
      setTab(firstTab());
      setQuery('');
      pendingInitialTab.current = accounts === null;
      ensureAccounts();
    }
    if (visible && pendingInitialTab.current && accounts !== null) {
      setTab(firstTab());
      pendingInitialTab.current = false;
    }
    opening.current = visible;
  }, [visible, current, accounts, ensureAccounts]);
  useEffect(() => {
    if (visible && tab !== AGENTS_TAB && usableBrands.includes(tab as typeof SELECTABLE_BRANDS[number])
      && !catalogs[tab] && (!status[tab] || status[tab] === 'idle')) ensure(tab);
  }, [visible, tab, accounts, catalogs, status, ensure]);
  const choose = (target: ChatTarget) => { onClose(); onSelect(target); };
  const brand = tab === AGENTS_TAB ? null : tab;
  const catalog = brand ? catalogs[brand] ?? null : null;
  const catalogFailed = brand && (status[brand] === 'error' || status[brand] === 'session-invalid');
  const base: BrandChatTarget | null = brand ? current?.kind === 'brand' && current.brand === brand ? current : { kind: 'brand', brand } : null;
  const account = brand && accounts ? firstActiveAccount(accounts, brand) : undefined;
  const rows = filterPickerRows<{ key: string; label: string; search: string[]; detail?: string; face?: AgentAvatarModel; selected: boolean; pick: () => void }>(brand && base ? [
    { key: '__default', label: 'Varsayılan', search: [], selected: base === current && !base.model,
      pick: () => choose(withModel(base, undefined, undefined, catalog)) },
    ...(catalog?.models ?? []).filter((model) => model.id !== 'default').map((model) => ({
      key: model.id, label: model.label, search: [model.id], selected: base === current && base.model === model.id,
      pick: () => choose(withModel(base, model.id, account?.id ?? catalog?.accountId, catalog)),
    })),
  ] : agents.filter((agent) => agent.brand !== 'ollama').map((agent) => ({
    key: agent.id, label: agent.name, search: [agent.brand], selected: current?.kind === 'agent' && current.agent.id === agent.id,
    detail: agent.task, face: avatarOf?.(agent.id), pick: () => choose(pickAgent(agent, current, agentEfforts?.(agent) ?? null)),
  })), query);
  const header = <View style={styles.header}>
    <ScrollView ref={tabsRef} horizontal accessibilityRole="tablist" accessibilityLabel="Kaynak"
      style={styles.tabs} contentContainerStyle={styles.tabContent} keyboardShouldPersistTaps="handled" showsHorizontalScrollIndicator={false}>
      {(brandsOnly ? PICKER_BRANDS : [...PICKER_BRANDS, AGENTS_TAB]).map((id) => {
        const selected = tab === id;
        const disabled = id !== AGENTS_TAB && !usableBrands.includes(id as typeof SELECTABLE_BRANDS[number]);
        return <Pressable key={`${id}:${selected}`} accessibilityRole="tab" accessibilityState={{ selected, disabled }} disabled={disabled}
          onLayout={(event) => { if (selected) tabsRef.current?.scrollTo({ x: event.nativeEvent.layout.x, animated: false }); }}
          onPress={() => { pendingInitialTab.current = false; setTab(id); listRef.current?.scrollTo({ y: 0, animated: false }); }}
          style={[styles.tab, selected && styles.selectedTab, disabled && styles.disabledTab]}>
          {id === AGENTS_TAB ? <Icon name="RobotHead" size={18} color={selected ? colors.foreground : colors.mutedForeground} strokeWidth={2} /> : <ProviderLogo brand={id} />}
          <Text style={[styles.tabLabel, selected && styles.selectedLabel]}>{id === AGENTS_TAB ? 'Ajanlar' : brandTitle(id)}</Text>
        </Pressable>;
      })}
    </ScrollView>
    <View style={styles.search}>
      <Icon name="Search" size={20} color={colors.textDim} strokeWidth={2} />
      <TextInput selectionColor={colors.foreground} accessibilityLabel={brandsOnly ? 'Model ara' : 'Ajan veya model ara'} placeholder={brandsOnly ? 'Model ara' : 'Ajan veya model ara…'} placeholderTextColor={colors.textDim}
        value={query} onChangeText={setQuery} autoCorrect={false} autoCapitalize="none" style={styles.input} />
    </View>
  </View>;
  return <BottomSheet fixedHeight visible={visible} title="Model" onClose={onClose} header={header} scrollRef={listRef}>
    {accounts === null && !accountsFailed && <Text style={styles.note}>Yükleniyor</Text>}
    {accountsFailed && <Text style={styles.note}>Hesaplar yüklenemedi</Text>}
    {accountsFailed && <SheetRow label="Tekrar dene" onPress={ensureAccounts} />}
    {accounts !== null && usableBrands.length === 0 && <Text style={styles.note}>Etkin hesap yok</Text>}
    {catalogFailed && <Text style={styles.note}>{status[brand] === 'session-invalid' ? 'Seçilen ortamda hesap oturumu geçersiz.' : 'Modeller yüklenemedi'}</Text>}
    {catalogFailed && <SheetRow label="Tekrar dene" onPress={() => ensure(brand)} />}
    {brand && !catalogFailed && !catalog && <Text style={styles.note}>Modeller yükleniyor…</Text>}
    <SheetGroup>{rows.map((row) => <View key={`${tab}:${row.key}`} onLayout={(event) => {
      if (row.selected) listRef.current?.scrollTo({ y: event.nativeEvent.layout.y, animated: false });
    }}><SheetRow leading={row.face && <AgentAvatar avatar={row.face} size={36} shape="circle" />} label={row.label} detail={row.detail} selected={row.selected} onPress={row.pick} /></View>)}</SheetGroup>
    {effort && query === '' && <View style={styles.effort}><SheetGroup><SheetRow label="Akıl yürütme" value={effort.value} chevron onPress={effort.onOpen} /></SheetGroup></View>}
    {rows.length === 0 && (!brand || catalog) && <Text accessibilityRole="text" accessibilityLiveRegion="polite" style={styles.empty}>Sonuç yok</Text>}
  </BottomSheet>;
}

const styles = StyleSheet.create({
  header: { flexShrink: 0, gap: 12, paddingBottom: 12 },
  tabs: { flexGrow: 0, flexShrink: 0 },
  tabContent: { gap: 8 },
  tab: { minHeight: 40, flexDirection: 'row', alignItems: 'center', gap: spacing.sm, paddingHorizontal: 14, borderRadius: 20, backgroundColor: colors.surface },
  selectedTab: { backgroundColor: colors.pickerSelected },
  disabledTab: { opacity: 0.45 },
  tabLabel: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  selectedLabel: { color: colors.foreground, ...sans(typography.fontWeight.medium) },
  search: { minHeight: 46, flexDirection: 'row', alignItems: 'center', gap: 10, borderRadius: 23, backgroundColor: colors.surface, paddingHorizontal: 16 },
  input: { flex: 1, minWidth: 0, minHeight: 46, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingVertical: 0 },
  effort: { marginTop: 12 },
  empty: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, textAlign: 'center', paddingVertical: spacing['2xl'] },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingVertical: spacing.md },
});
