import { useEffect, useState, useSyncExternalStore, type ReactNode } from 'react';
import { Alert, StyleSheet, Text, View } from 'react-native';
import { chatActivity } from '../../application/chat-activity.ts';
import { appChatIdFor } from '../../domain/places.ts';
import type { ChatProjectSummary, ChatSessionChange, MobileConnectionConfig } from '../../domain/entities.ts';
import { NotAllowedError } from '../../domain/errors.ts';
import { confirmDelete } from '../confirm-delete.ts';
import { container } from '../container.ts';
import { font } from '../font.ts';
import { useSidebarActions } from '../sidebar-context.ts';
import { colors, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { Field } from './Field.tsx';
import { PopMenu, type PopMenuItem } from './PopMenu.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';

type Step = 'menu' | 'move' | 'rename';
// The time iOS needs to put one window away before the next may come.
const SWAP_MS = 400;
const pause = () => new Promise((resolve) => setTimeout(resolve, SWAP_MS));

/** What can be done with a chat: its name, its project, the archive, deleting it. `children` stand above that; `chat`
 *  is null until it is stored (its id is the place's own). With `at` (where the finger held the chat's row) the choices
 *  come up there, as in Claude's app; without it in a sheet from below. */
export function ChatSheet({ visible, onClose, config, title, chat, at, start = 'menu', onPick, busy = false, onMoved, onRenamed, onGone, children }: {
  visible: boolean; onClose: () => void; config: MobileConnectionConfig; title: string;
  chat: { id: number; chatProjectId: number | null; archivedAt?: string | null } | null;
  at?: number;
  // 'rename' goes straight to the name.
  start?: 'menu' | 'rename';
  // Starts choosing several chats, this one first.
  onPick?: () => void;
  busy?: boolean;
  // It is in another project now, or back from the archive.
  onMoved?: () => void;
  onRenamed?: (title: string) => void;
  // It was deleted or put away.
  onGone: () => void;
  children?: ReactNode;
}) {
  const { refresh } = useSidebarActions();
  const [step, setStep] = useState<Step>(start);
  const [name, setName] = useState('');
  // The menu beside the finger goes away before the next window comes.
  const [swapping, setSwapping] = useState(false);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [projects, setProjects] = useState<ChatProjectSummary[] | null>(null);
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const running = busy || (chat !== null && activity.has(appChatIdFor(config, chat.id)));
  useEffect(() => { if (visible) { setStep(start); setName(title); setError(null); setWorking(false); setProjects(null); setSwapping(false); } }, [visible]);

  const run = async (work: () => Promise<void>, done?: () => void) => {
    setWorking(true);
    setError(null);
    try {
      await work();
      onClose();
      refresh();
      done?.();
    } catch (failure) {
      // An Amadeus from before chats could be renamed finds nothing to change in the request.
      const status = (failure as { status?: unknown } | null)?.status;
      const old = status === 403 || (status === 400 && step === 'rename');
      setError(old ? new NotAllowedError().message : failure instanceof Error && failure.message ? failure.message : 'Yapılamadı');
    } finally {
      setWorking(false);
    }
  };
  const change = (next: ChatSessionChange, done?: () => void) => void run(() => container.chatLibrary.updateSession(config, chat!.id, next), done);
  const go = async (next: Step) => {
    if (at !== undefined) { setSwapping(true); await pause(); setSwapping(false); }
    setStep(next);
  };
  const rename = () => { setError(null); setName(title); void go('rename'); };
  const remove = async () => {
    onClose();
    await pause();
    if (!await confirmDelete('Sohbet silinsin mi?', `“${title}” kalıcı olarak silinir.`)) return;
    try { await container.chatLibrary.removeSession(config, chat!.id); }
    catch { Alert.alert('Sohbet silinemedi', 'Bağlantıyı kontrol edip yeniden dene.'); return; }
    refresh();
    onGone();
  };
  const saveName = () => { const next = name.trim(); if (next) change({ title: next }, () => onRenamed?.(next)); };
  const openMove = () => {
    void go('move');
    setError(null);
    container.chatLibrary.projects(config).then(setProjects, () => setError('Projeler yüklenemedi'));
  };
  const off = running || working;
  const items: PopMenuItem[] = !chat ? [] : [
    ...(onPick ? [{ icon: 'CircleCheck' as const, label: 'Seç', onPress: () => { onClose(); onPick(); } }] : []),
    { icon: 'Pencil', label: 'Yeniden adlandır', disabled: working, onPress: rename },
    { icon: 'Folder', label: 'Projeye taşı', disabled: off, onPress: openMove },
    ...(chat.chatProjectId !== null ? [{ icon: 'FolderMinus' as const, label: 'Projeden çıkar', disabled: off, onPress: () => change({ chatProjectId: null }, onMoved) }] : []),
    chat.archivedAt ? { icon: 'ArchiveRestore', label: 'Arşivden çıkar', disabled: off, onPress: () => change({ archived: false }, onMoved) }
      : { icon: 'Archive', label: 'Arşivle', disabled: off, onPress: () => change({ archived: true }, onGone) },
    { icon: 'Trash2', label: 'Sil', danger: true, disabled: off, onPress: () => void remove() },
  ];
  const waiting = chat && running ? 'Yanıt bitince taşıyabilir, arşivleyebilir ya da silebilirsin' : undefined;
  if (at !== undefined && step === 'menu') return <PopMenu visible={visible && !swapping} y={at} title={title} note={error ?? waiting} items={items} onClose={onClose} />;
  return <BottomSheet visible={visible} title={step === 'move' ? 'Projeye taşı' : step === 'rename' ? 'Yeniden adlandır' : title} onClose={onClose}>
    <View style={styles.parts}>
      {step === 'menu' && children}
      {step === 'menu' && items.length > 0 && <SheetGroup>{items.map((item) => <SheetRow key={item.label} {...item} chevron={item.label === 'Projeye taşı'} />)}</SheetGroup>}
      {step === 'menu' && waiting && <Text style={styles.note}>{waiting}</Text>}
      {step === 'move' && projects && (projects.length === 0 ? <Text style={styles.note}>Henüz proje yok</Text>
        : <SheetGroup>{projects.map((project) => <SheetRow key={project.id} icon="Folder" label={project.name} selected={project.id === chat?.chatProjectId} disabled={off}
          onPress={() => (project.id === chat?.chatProjectId ? onClose() : change({ chatProjectId: project.id }, onMoved))} />)}</SheetGroup>)}
      {step === 'rename' && <>
        <Field label="Ad" value={name} onChangeText={setName} maxLength={60} autoFocus selectTextOnFocus returnKeyType="done" onSubmitEditing={saveName} />
        <Button label="Kaydet" disabled={working || !name.trim()} onPress={saveName} />
      </>}
      {error && <Text accessibilityRole="alert" style={styles.error}>{error}</Text>}
    </View>
  </BottomSheet>;
}

const styles = StyleSheet.create({
  parts: { gap: spacing.md },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, textAlign: 'center' },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
});
