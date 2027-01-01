import { useRouter } from 'expo-router';
import { StyleSheet, Text, View } from 'react-native';
import { useDrawer } from '../drawer-context.ts';
import { font, sans } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { FloatingButtons, type HeaderAction } from './Floating.tsx';

export type { HeaderAction } from './Floating.tsx';

/** The floating buttons of a page: the menu (or the way back) on the left, the page's own on the right. */
export function TopButtons({ back, actions = [] }: { back?: string; actions?: HeaderAction[] }) {
  const { open } = useDrawer();
  const router = useRouter();
  return <View pointerEvents="box-none" style={styles.row}>
    <FloatingButtons actions={[back !== undefined
      ? { icon: icons.back, label: 'Geri', onPress: () => (router.canGoBack() ? router.back() : router.replace(back as never)) }
      : { icon: icons.drawer, label: 'Kenar çubuğunu aç', onPress: open }]} />
    {actions.length > 0 && <FloatingButtons actions={actions} />}
  </View>;
}

/** `back`: where the way back leads when nothing is behind this page; without it the page opens the menu. */
export function ScreenHeader({ title, subtitle, back, actions }: { title: string; subtitle?: string; back?: string; actions?: HeaderAction[] }) {
  return <View style={styles.header}>
    <TopButtons back={back} actions={actions} />
    <View style={styles.titles}>
      <Text accessibilityRole="header" numberOfLines={2} style={styles.title}>{title}</Text>
      {subtitle ? <Text numberOfLines={2} style={styles.subtitle}>{subtitle}</Text> : null}
    </View>
  </View>;
}

const styles = StyleSheet.create({
  header: { gap: spacing.lg, paddingTop: spacing.xs },
  // The buttons stand a little further out than the text below them.
  row: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', marginHorizontal: -6 },
  titles: { gap: spacing.xs },
  title: { color: colors.foreground, ...sans(typography.fontWeight.bold), fontSize: typography.fontSize.xl, lineHeight: typography.lineHeight.xl, letterSpacing: -0.6 },
  subtitle: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
});
