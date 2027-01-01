import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { BackHandler, Keyboard, useWindowDimensions } from 'react-native';
import DrawerLayout from 'react-native-gesture-handler/DrawerLayout';
import { DrawerContext } from '../drawer-context.ts';
import { colors } from '../theme.ts';

// Wider than the 24 dp one might expect: on Android gesture navigation the first ~20 dp
// of the screen edge belongs to the system "back" swipe, so the drawer zone starts inside it.
const EDGE_SWIPE_WIDTH = 56;

// The drawer covers the whole window; the sidebar's own close button replaces tapping the scrim.
// gesture-handler's JS DrawerLayout (deprecated upstream in favour of the
// Reanimated one, which would need react-native-reanimated) - revisit if
// Reanimated ever lands in this app.
export function AppDrawer({ children, renderSidebar, onOpened }: {
  children: ReactNode;
  renderSidebar: (close: () => void) => ReactNode;
  onOpened?: () => void;
}) {
  const drawer = useRef<DrawerLayout>(null);
  const [isOpen, setIsOpen] = useState(false);
  const { width } = useWindowDimensions();
  const open = useCallback(() => { Keyboard.dismiss(); drawer.current?.openDrawer(); }, []);
  const close = useCallback(() => drawer.current?.closeDrawer(), []);
  const controls = useMemo(() => ({ open, close, isOpen }), [open, close, isOpen]);

  useEffect(() => {
    if (!isOpen) return;
    const subscription = BackHandler.addEventListener('hardwareBackPress', () => { close(); return true; });
    return () => subscription.remove();
  }, [isOpen, close]);

  return <DrawerContext.Provider value={controls}>
    <DrawerLayout
      ref={drawer}
      drawerWidth={width}
      drawerType="front"
      drawerPosition="left"
      edgeWidth={EDGE_SWIPE_WIDTH}
      keyboardDismissMode="on-drag"
      // DrawerLayout draws the overlay as backgroundColor=overlayColor at opacity=openValue (0..1)
      // (gesture-handler DrawerLayout.tsx:598-608), so fully open it shows exactly the scrim alpha.
      overlayColor={colors.scrim}
      drawerBackgroundColor={colors.sidebar}
      onDrawerOpen={() => { setIsOpen(true); onOpened?.(); }}
      onDrawerClose={() => setIsOpen(false)}
      renderNavigationView={() => renderSidebar(close)}
    >
      {children}
    </DrawerLayout>
  </DrawerContext.Provider>;
}
