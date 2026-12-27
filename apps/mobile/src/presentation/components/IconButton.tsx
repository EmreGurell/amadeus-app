import { StyleSheet, TouchableOpacity } from 'react-native';
import { ICON_BOX, buttonMetrics, iconBoxRadius, iconGlyphSize, touchSlop, type IconShape } from '../button-style.ts';
import { colors } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';

type Variant = 'surface' | 'plain' | 'primary' | 'avatar';

// Icon-only button. Desktop ghost icon button (ui/button.tsx:28 `icon`): 32px rounded-lg box, glyph half of it.
// `size` is the visual box; the touch target is widened to 40 with hitSlop (layout is not affected).
// `shape="circle"` only for what is round on desktop (composer send/stop, chat-screen.tsx:152; avatar,
// app-sidebar.tsx:557).
export function IconButton({ icon, label, onPress, variant = 'surface', shape = 'rounded', size = ICON_BOX, strokeWidth, disabled = false, active }: {
  // A switch: set means a toggle (pressed text-foreground, resting muted, like the desktop composer's Plan button).
  active?: boolean;
  icon: IconName;
  label: string;
  onPress: () => void;
  variant?: Variant;
  shape?: IconShape;
  size?: number;
  strokeWidth?: number;
  disabled?: boolean;
}) {
  const color = variant === 'primary' ? colors.primaryForeground : active === false ? colors.mutedForeground : colors.foreground;
  const slop = touchSlop(size);
  return <TouchableOpacity
    accessibilityRole="button" accessibilityLabel={label} accessibilityState={active === undefined ? { disabled } : { disabled, selected: active }}
    disabled={disabled} onPress={onPress} activeOpacity={0.7} hitSlop={{ top: slop, bottom: slop, left: slop, right: slop }}
    style={[styles.base, { width: size, height: size, borderRadius: iconBoxRadius(shape, size) }, variantStyles[variant], active && styles.active, disabled && styles.disabled]}
  >
    <Icon name={icon} size={iconGlyphSize(size)} color={color} strokeWidth={strokeWidth} />
  </TouchableOpacity>;
}

const variantStyles = StyleSheet.create({
  surface: { backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border },
  plain: { backgroundColor: 'transparent' },
  primary: { backgroundColor: colors.primary },
  avatar: { backgroundColor: colors.avatar },
});

const styles = StyleSheet.create({
  base: { alignItems: 'center', justifyContent: 'center' },
  disabled: { opacity: buttonMetrics.disabledOpacity },
  active: { backgroundColor: colors.pickerSelected },
});
