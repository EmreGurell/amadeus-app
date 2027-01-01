import { usePathname, useRouter } from 'expo-router';
import { StyleSheet, View } from 'react-native';
import { openTab, tabItems, tabOf } from '../navigation.ts';
import { colors } from '../theme.ts';
import { Icon } from './Icon.tsx';
import { Press } from './Motion.tsx';

/** The bottom menu. A chat stays behind the other places, so coming back finds the draft as it was. */
export function TabBar() {
  const router = useRouter();
  const pathname = usePathname();
  const current = tabOf(pathname);
  return <View accessibilityRole="tablist" style={styles.row}>
    {tabItems.map((item) => {
      const selected = item.name === current;
      return <Press key={item.name} label={item.title} state={{ selected }} style={[styles.tab, selected && styles.selected]}
        onPress={() => {
          const go = openTab(item, pathname, Date.now());
          if (go) router[go.how](go.href as never);
        }}>
        <Icon name={item.icon} size={25} color={selected ? colors.foreground : colors.mutedForeground} />
      </Press>;
    })}
  </View>;
}

const styles = StyleSheet.create({
  row: { flexDirection: 'row', justifyContent: 'space-between', paddingHorizontal: 26, paddingTop: 8 },
  tab: { width: 70, height: 46, borderRadius: 23, alignItems: 'center', justifyContent: 'center' },
  selected: { backgroundColor: colors.pickerSelected },
});
