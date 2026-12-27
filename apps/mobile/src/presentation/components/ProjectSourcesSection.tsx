import { useEffect, useState } from 'react';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import type { MobileConnectionConfig, ProjectSource, ProjectSourceDetail } from '../../domain/entities.ts';
import { container } from '../container.ts';
import { font, sans } from '../font.ts';
import { useProjectSources } from '../hooks/use-project-sources.ts';
import { canRefreshSource, normalizeUrl, sourceDetail } from '../project-source-model.ts';
import { colors, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { Field } from './Field.tsx';
import { SheetRow } from './SheetRow.tsx';

type AddMode = 'choose' | 'text' | 'url';

const message = (failure: unknown, fallback: string) => (failure instanceof Error && failure.message ? failure.message : fallback);

// The project's sources: text and links can be added from the phone; files and Vault entries are listed and removable.
export function ProjectSourcesSection({ config, projectId }: { config: MobileConnectionConfig; projectId: number }) {
  const { sources, status, reload } = useProjectSources(config, projectId);
  const [adding, setAdding] = useState<AddMode | null>(null);
  const [open, setOpen] = useState<ProjectSource | null>(null);
  return <View style={styles.section}>
    <Text style={styles.heading}>Kaynaklar</Text>
    {status === 'error' && <Text style={styles.muted}>Kaynaklar yüklenemedi.</Text>}
    {status === 'ready' && sources.length === 0 && <Text style={styles.muted}>Henüz kaynak yok</Text>}
    {sources.map((source) => <SheetRow key={source.id} label={source.title} detail={sourceDetail(source)} chevron onPress={() => setOpen(source)} />)}
    <Button label="Kaynak ekle" variant="outline" onPress={() => setAdding('choose')} />
    <AddSourceSheet config={config} projectId={projectId} mode={adding} onMode={setAdding} onAdded={() => { setAdding(null); reload(); }} />
    <SourceSheet config={config} projectId={projectId} source={open} onClose={() => setOpen(null)} onChanged={reload} />
  </View>;
}

function AddSourceSheet({ config, projectId, mode, onMode, onAdded }: {
  config: MobileConnectionConfig; projectId: number; mode: AddMode | null; onMode: (mode: AddMode | null) => void; onAdded: () => void;
}) {
  const [title, setTitle] = useState('');
  const [text, setText] = useState('');
  const [url, setUrl] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const close = () => { onMode(null); setTitle(''); setText(''); setUrl(''); setError(''); };
  const canSubmit = !busy && (mode === 'text' ? title.trim() !== '' && text.trim() !== '' : url.trim() !== '');
  const submit = async () => {
    setBusy(true);
    setError('');
    try {
      if (mode === 'text') await container.projectSources.addText(config, projectId, { title: title.trim(), text });
      else await container.projectSources.addUrl(config, projectId, normalizeUrl(url));
      setTitle(''); setText(''); setUrl('');
      onAdded();
    } catch (failure) { setError(message(failure, 'Eklenemedi.')); }
    finally { setBusy(false); }
  };
  return <BottomSheet visible={mode !== null} title={mode === 'text' ? 'Metin ekle' : mode === 'url' ? 'Bağlantı ekle' : 'Kaynak ekle'} onClose={close}>
    {mode === 'choose' && <>
      <SheetRow label="Metin" detail="Yazdığın ya da yapıştırdığın metin" chevron onPress={() => onMode('text')} />
      <SheetRow label="Bağlantı" detail="Bir web sayfası okunur" chevron onPress={() => onMode('url')} />
    </>}
    {mode === 'text' && <View style={styles.form}>
      <Field label="Başlık" value={title} onChangeText={setTitle} maxLength={120} />
      <Field label="Metin" value={text} onChangeText={setText} multiline style={styles.textBox} textAlignVertical="top" />
    </View>}
    {mode === 'url' && <View style={styles.form}>
      <Field label="Adres" value={url} onChangeText={setUrl} autoCapitalize="none" autoCorrect={false} keyboardType="url" />
    </View>}
    {mode !== 'choose' && mode !== null && <View style={styles.form}>
      {error !== '' && <Text style={styles.error}>{error}</Text>}
      <Button label={busy ? 'Ekleniyor' : 'Ekle'} disabled={!canSubmit} onPress={() => void submit()} />
    </View>}
  </BottomSheet>;
}

// One source: its extracted content, and refresh (links) and delete.
function SourceSheet({ config, projectId, source, onClose, onChanged }: {
  config: MobileConnectionConfig; projectId: number; source: ProjectSource | null; onClose: () => void; onChanged: () => void;
}) {
  const [detail, setDetail] = useState<ProjectSourceDetail | null>(null);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  // Content is read when a source is opened; the list itself only carries a summary.
  const sourceId = source?.id;
  useEffect(() => {
    if (sourceId === undefined) return undefined;
    let live = true;
    setDetail(null);
    setFailed(false);
    setError('');
    container.projectSources.get(config, projectId, sourceId).then((row) => { if (live) setDetail(row); }, () => { if (live) setFailed(true); });
    return () => { live = false; };
  }, [config.baseUrl, config.deviceToken, projectId, sourceId]);
  const run = async (action: () => Promise<unknown>, done: () => void) => {
    setBusy(true);
    setError('');
    try { await action(); done(); }
    catch (failure) { setError(message(failure, 'İşlem yapılamadı.')); }
    finally { setBusy(false); }
  };
  return <BottomSheet visible={source !== null} title={source?.title ?? ''} onClose={onClose}>
    {source && <>
      <Text style={styles.muted}>{sourceDetail(source)}</Text>
      {source.url && <Text selectable numberOfLines={2} style={styles.muted}>{source.url}</Text>}
      <ScrollView style={styles.content} nestedScrollEnabled>
        {failed ? <Text style={styles.muted}>İçerik yüklenemedi.</Text>
          : detail ? <Text selectable style={styles.body}>{detail.content || 'İçerik boş.'}</Text>
            : <Text style={styles.muted}>Yükleniyor</Text>}
      </ScrollView>
      {error !== '' && <Text style={styles.error}>{error}</Text>}
      {canRefreshSource(source) && <Button label="Yeniden oku" variant="secondary" disabled={busy} style={styles.stacked}
        onPress={() => void run(() => container.projectSources.refresh(config, projectId, source.id), () => { onChanged(); onClose(); })} />}
      <Button label="Kaynağı sil" variant="destructive" disabled={busy} style={styles.stacked}
        onPress={() => void run(() => container.projectSources.remove(config, projectId, source.id), () => { onChanged(); onClose(); })} />
    </>}
  </BottomSheet>;
}

const styles = StyleSheet.create({
  section: { gap: spacing.sm },
  heading: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm, marginTop: spacing.md },
  muted: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.base },
  body: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: 21 },
  form: { gap: spacing.md, paddingBottom: spacing.sm },
  textBox: { minHeight: 140, maxHeight: 240 },
  content: { maxHeight: 280, marginVertical: spacing.sm },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  stacked: { marginTop: spacing.sm },
});
