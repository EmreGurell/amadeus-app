import * as Clipboard from 'expo-clipboard';
import { useEffect, useState } from 'react';
import { Share, StyleSheet, View } from 'react-native';
import { colors } from '../theme.ts';
import { Icon } from './Icon.tsx';
import { Press } from './Motion.tsx';

/** Under a finished answer (Penpot 3.2). */
export function AnswerActions({ text, onRetry }: { text: string; onRetry?: () => void }) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return undefined;
    const timer = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(timer);
  }, [copied]);
  return <View style={styles.row}>
    <Press label={copied ? 'Kopyalandı' : 'Yanıtı kopyala'} style={styles.button} onPress={() => { void Clipboard.setStringAsync(text).then(() => setCopied(true), () => {}); }}>
      <Icon name={copied ? 'Check' : 'Copy'} size={20} color={colors.mutedForeground} />
    </Press>
    <Press label="Yanıtı paylaş" style={styles.button} onPress={() => { void Share.share({ message: text }).catch(() => {}); }}>
      <Icon name="Share" size={20} color={colors.mutedForeground} />
    </Press>
    {onRetry && <Press label="Yeniden dene" style={styles.button} onPress={onRetry}>
      <Icon name="RefreshCw" size={20} color={colors.mutedForeground} />
    </Press>}
  </View>;
}

const styles = StyleSheet.create({
  row: { flexDirection: 'row', gap: 6, marginLeft: -9 },
  button: { width: 38, height: 36, alignItems: 'center', justifyContent: 'center' },
});
