// Design trial of the new phone look (Penpot "Amadeus Mobil", screens 2.1, 2.2, 3.1, 3.2, 4.1). It talks to no server.
import { Inter_400Regular } from '@expo-google-fonts/inter/400Regular';
import { Inter_500Medium } from '@expo-google-fonts/inter/500Medium';
import { Inter_600SemiBold } from '@expo-google-fonts/inter/600SemiBold';
import { Inter_700Bold } from '@expo-google-fonts/inter/700Bold';
import { useFonts } from 'expo-font';
import { GlassView, isLiquidGlassAvailable } from 'expo-glass-effect';
import * as Haptics from 'expo-haptics';
import { StatusBar } from 'expo-status-bar';
import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from 'react';
import { AccessibilityInfo, Animated, BackHandler, Easing, Keyboard, KeyboardAvoidingView, Platform, Pressable, ScrollView, StyleSheet, Text, TextInput, useColorScheme, View, type TextProps, type ViewStyle } from 'react-native';
import { SafeAreaProvider, useSafeAreaInsets } from 'react-native-safe-area-context';
import { SvgXml } from 'react-native-svg';
import { CHARACTER_PRESETS } from '../src/presentation/character/bot-character-presets.ts';
import { Character } from '../src/presentation/components/Character.tsx';
import { ICONS, type IconName } from './icons.ts';
import { LOGO } from './logo.ts';

const LIGHT = { bg: '#ffffff', ink: '#161616', dim: '#6b6b6b', line: '#e8e8e8', fill: '#f4f4f4', tone: '#e8e8e8', surface: '#ffffff', on: '#ffffff', beam: '#000000' };
const BLACK: typeof LIGHT = { bg: '#000000', ink: '#f5f5f5', dim: '#9a9a9a', line: '#262626', fill: '#1c1c1c', tone: '#2c2c2c', surface: '#141414', on: '#000000', beam: '#ffffff' };
const Look = createContext({ c: BLACK, dark: true, still: false });
const useLook = () => useContext(Look);
const FACE = { 400: 'Inter_400Regular', 500: 'Inter_500Medium', 600: 'Inter_600SemiBold', 700: 'Inter_700Bold' } as const;
const glass = Platform.OS === 'ios' && isLiquidGlassAvailable();
const tap = () => { void Haptics.selectionAsync().catch(() => {}); };

function T({ w = 400, size = 17, dim, color, style, ...rest }: TextProps & { w?: keyof typeof FACE; size?: number; dim?: boolean; color?: string }) {
  const { c } = useLook();
  return <Text {...rest} style={[{ fontFamily: FACE[w], fontSize: size, lineHeight: Math.round(size * 1.47), color: color ?? (dim ? c.dim : c.ink) }, style]} />;
}
function Icon({ name, size = 24, color }: { name: IconName; size?: number; color?: string }) {
  const { c } = useLook();
  return <SvgXml xml={ICONS[name]} width={size} height={size} color={color ?? c.ink} />;
}

/** Shrinks a little under the finger. */
function Press({ label, onPress, children, style }: { label: string; onPress?: () => void; children: ReactNode; style?: ViewStyle }) {
  const scale = useRef(new Animated.Value(1)).current;
  const to = (v: number) => Animated.spring(scale, { toValue: v, useNativeDriver: true, speed: 40, bounciness: v === 1 ? 9 : 0 }).start();
  return <Pressable accessibilityRole="button" accessibilityLabel={label} hitSlop={4} onPressIn={() => to(0.93)} onPressOut={() => to(1)} onPress={() => { tap(); onPress?.(); }}>
    <Animated.View style={[style, { transform: [{ scale }] }]}>{children}</Animated.View>
  </Pressable>;
}
function Floating({ children }: { children: ReactNode }) {
  const { c, dark } = useLook();
  const shape: ViewStyle = { height: 46, minWidth: 46, borderRadius: 23, flexDirection: 'row', alignItems: 'center', justifyContent: 'center' };
  if (glass) return <GlassView isInteractive glassEffectStyle="regular" colorScheme={dark ? 'dark' : 'light'} style={shape}>{children}</GlassView>;
  return <View style={[shape, s.shadow, { backgroundColor: c.surface, borderWidth: StyleSheet.hairlineWidth, borderColor: c.line }]}>{children}</View>;
}
const Round = ({ icon, label, onPress }: { icon: IconName; label: string; onPress?: () => void }) =>
  <Press label={label} onPress={onPress} style={s.d46}><Icon name={icon} /></Press>;

/** Comes up softly, as rows do on the desktop (fade-up). */
function Rise({ children, delay = 0, style }: { children: ReactNode; delay?: number; style?: ViewStyle }) {
  const { still } = useLook();
  const v = useRef(new Animated.Value(still ? 1 : 0)).current;
  useEffect(() => { Animated.timing(v, { toValue: 1, duration: 380, delay: still ? 0 : delay, easing: Easing.out(Easing.cubic), useNativeDriver: true }).start(); }, []);
  return <Animated.View style={[style, { opacity: v, transform: [{ translateY: v.interpolate({ inputRange: [0, 1], outputRange: [14, 0] }) }] }]}>{children}</Animated.View>;
}

/** A light passes over the letters while something runs. */
function Shine({ text }: { text: string }) {
  const { still, c } = useLook();
  const v = useRef(new Animated.Value(0)).current;
  const letters = [...text];
  useEffect(() => {
    if (still) return;
    const run = Animated.loop(Animated.timing(v, { toValue: 1, duration: 1900, easing: Easing.linear, useNativeDriver: true }));
    run.start();
    return () => run.stop();
  }, [still, v]);
  return <View accessible accessibilityLabel={text} style={{ flexDirection: 'row' }}>{letters.map((letter, i) => {
    const at = 0.12 + (i / letters.length) * 0.66;
    return <Animated.Text key={i} style={{ fontFamily: FACE[400], fontSize: 15, lineHeight: 22, color: c.ink, opacity: still ? 0.6 : v.interpolate({ inputRange: [0, at - 0.11, at, at + 0.11, 1], outputRange: [0.45, 0.45, 1, 0.45, 0.45] }) }}>{letter}</Animated.Text>;
  })}</View>;
}

/** The light that circles the message box while a bot works (desktop composer-beam.css, 1.96 s a lap). */
function Beam({ on, children }: { on: boolean; children: ReactNode }) {
  const { c, still } = useLook();
  const [width, setWidth] = useState(0);
  const turn = useRef(new Animated.Value(0)).current;
  const shown = useRef(new Animated.Value(0)).current;
  useEffect(() => { Animated.timing(shown, { toValue: on ? 1 : 0, duration: on ? 600 : 500, useNativeDriver: true }).start(); }, [on, shown]);
  useEffect(() => {
    if (!on || still) return;
    turn.setValue(0);
    const run = Animated.loop(Animated.timing(turn, { toValue: 1, duration: 1960, easing: Easing.linear, useNativeDriver: true }));
    run.start();
    return () => run.stop();
  }, [on, still, turn]);
  const side = width * 1.42;
  return <View style={[s.shadow, { borderRadius: 28, backgroundColor: c.surface }]}>
    <View onLayout={(e) => setWidth(e.nativeEvent.layout.width)} style={{ borderRadius: 28, overflow: 'hidden', backgroundColor: c.line, padding: 1.25 }}>
      <View pointerEvents="none" style={[StyleSheet.absoluteFill, { alignItems: 'center', justifyContent: 'center' }]}>
        <Animated.Image source={require('../assets/deneme/isik.png')} tintColor={c.beam} style={{ width: side, height: side, opacity: shown, transform: [{ rotate: turn.interpolate({ inputRange: [0, 1], outputRange: ['0deg', '360deg'] }) }] }} />
      </View>
      <View style={{ borderRadius: 26.75, backgroundColor: c.surface, paddingTop: 14, paddingBottom: 9, paddingLeft: 17, paddingRight: 9 }}>{children}</View>
    </View>
  </View>;
}

/** The logo glints while the app opens (desktop splash-glint). */
function Splash({ onDone }: { onDone: () => void }) {
  const { c, still, dark } = useLook();
  const glint = useRef(new Animated.Value(1)).current;
  const out = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    const dip = (to: number) => Animated.timing(glint, { toValue: to, duration: 230, easing: Easing.inOut(Easing.quad), useNativeDriver: true });
    Animated.sequence([...(still ? [Animated.delay(300)] : [Animated.delay(200), dip(0.55), dip(1), Animated.delay(120), dip(0.55), dip(1)]),
      Animated.timing(out, { toValue: 1, duration: 320, easing: Easing.in(Easing.cubic), useNativeDriver: true })]).start(onDone);
  }, []);
  const xml = dark ? LOGO.replaceAll('#14120b', '#000000') : LOGO.replaceAll('#14120b', '#ffffff');
  return <Animated.View pointerEvents="none" style={[StyleSheet.absoluteFill, s.center, { backgroundColor: c.bg, opacity: out.interpolate({ inputRange: [0, 1], outputRange: [1, 0] }) }]}>
    <Animated.View style={{ opacity: glint, transform: [{ scale: out.interpolate({ inputRange: [0, 1], outputRange: [1, 1.18] }) }] }}><SvgXml xml={xml} width={132} height={132} /></Animated.View>
  </Animated.View>;
}

const TABS: [IconName, string][] = [['Chat', 'Sohbet'], ['Folder', 'Projeler'], ['RobotHead', 'Ajanlar'], ['Clock', 'Otomasyonlar']];
const ANSWER = ['Bu bir görünüm denemesi, gerçek bir bota bağlı değilim.', 'Ama avatar, dönen ışık, parlayan yazı ve titreşim gerçek. Menüyü aç, temayı değiştir, avatara dokun.'];

function Menu({ open, onClose, onTheme, themeName }: { open: boolean; onClose: () => void; onTheme: () => void; themeName: string }) {
  const { c, still } = useLook();
  const inset = useSafeAreaInsets();
  const [width, setWidth] = useState(430);
  const v = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    if (still) Animated.timing(v, { toValue: open ? 1 : 0, duration: 120, useNativeDriver: true }).start();
    else Animated.spring(v, { toValue: open ? 1 : 0, useNativeDriver: true, stiffness: 320, damping: 34, mass: 1 }).start();
    if (!open) return;
    const back = BackHandler.addEventListener('hardwareBackPress', () => { onClose(); return true; });
    return () => back.remove();
  }, [open, still]);
  const row = (name: string, right?: ReactNode) => <Press key={name} label={name} onPress={onClose} style={s.row}><T w={500} style={{ flex: 1 }}>{name}</T>{right}</Press>;
  const dot = <View style={{ width: 10, height: 10, borderRadius: 5, backgroundColor: c.ink, marginRight: 5 }} />;
  return <Animated.View onLayout={(e) => setWidth(e.nativeEvent.layout.width)} pointerEvents={open ? 'auto' : 'none'} accessibilityElementsHidden={!open} importantForAccessibility={open ? 'auto' : 'no-hide-descendants'}
    style={[StyleSheet.absoluteFill, { backgroundColor: c.bg, transform: [{ translateX: v.interpolate({ inputRange: [0, 1], outputRange: [-width, 0] }) }] }]}>
    <ScrollView contentContainerStyle={{ paddingTop: inset.top + 68, paddingHorizontal: 22, paddingBottom: inset.bottom + 90 }}>
      <T w={700} size={28} style={s.title}>Amadeus</T>
      <View style={[s.line, { marginTop: 16 }]}><T dim size={15} style={{ flex: 1 }}>Projeler</T><Icon name="Plus" size={20} color={c.dim} /></View>
      {row('Web sitesi')}{row('Mobil uygulama')}
      <T dim size={15} style={s.h4}>Sohbetler</T>
      <Press label="Giriş ekranı hatası" onPress={onClose} style={{ ...s.row, backgroundColor: c.tone, borderRadius: 16, marginHorizontal: -12, paddingHorizontal: 12 }}><T w={500}>Giriş ekranı hatası</T></Press>
      {row('Haftalık özet', dot)}{row('Sürüm notları')}{row('Veritabanı yedeği')}
      <T dim size={15} style={s.h4}>Diğer</T>
      {([['Members', 'Odalar'], ['Notebook', 'Notlar'], ['Brain', 'Bellek']] as const).map(([icon, name]) => <Press key={name} label={name} onPress={onClose} style={{ ...s.row, gap: 14 }}><Icon name={icon} size={22} /><T w={500}>{name}</T></Press>)}
    </ScrollView>
    {/* After the list, or the list would take its touches. */}
    <View pointerEvents="box-none" style={[s.top, { top: inset.top + 4 }]}><Floating><Round icon="SidebarLeft" label="Menüyü kapat" onPress={onClose} /></Floating></View>
    <View style={[s.bar, { bottom: inset.bottom + 4 }]}>
      <Press label={`Tema: ${themeName}`} onPress={onTheme} style={{ ...s.pill, paddingHorizontal: 15, backgroundColor: c.fill }}><Icon name="SettingsCog" size={22} /><T size={15} w={500}>{themeName}</T></Press>
      <View style={[s.pill, { flex: 1, paddingHorizontal: 16, backgroundColor: c.fill }]}><Icon name="Search" size={20} color={c.dim} /><T dim>Ara</T></View>
      <Press label="Yeni sohbet" onPress={onClose} style={{ ...s.pill, width: 48, justifyContent: 'center', backgroundColor: c.ink }}><Icon name="ComposeEditSquare" size={22} color={c.on} /></Press>
    </View>
  </Animated.View>;
}

function Body({ onTheme, themeName }: { onTheme: () => void; themeName: string }) {
  const { c, dark } = useLook();
  const inset = useSafeAreaInsets();
  const [menu, setMenu] = useState(false);
  const [tab, setTab] = useState(0);
  const [bot, setBot] = useState(0);
  const [draft, setDraft] = useState('');
  const [asked, setAsked] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [keys, setKeys] = useState(false);
  const [fps, setFps] = useState(0);
  const pop = useRef(new Animated.Value(1)).current;
  const later = useRef<ReturnType<typeof setTimeout>>(undefined);
  const character = CHARACTER_PRESETS[bot % CHARACTER_PRESETS.length]!;
  useEffect(() => {
    const ios = Platform.OS === 'ios';
    const a = Keyboard.addListener(ios ? 'keyboardWillShow' : 'keyboardDidShow', () => setKeys(true));
    const b = Keyboard.addListener(ios ? 'keyboardWillHide' : 'keyboardDidHide', () => setKeys(false));
    return () => { a.remove(); b.remove(); clearTimeout(later.current); };
  }, []);
  const nextBot = () => {
    setBot(bot + 1);
    pop.setValue(0.82);
    Animated.spring(pop, { toValue: 1, useNativeDriver: true, speed: 14, bounciness: 16 }).start();
  };
  const reset = () => { clearTimeout(later.current); setAsked(null); setBusy(false); setDraft(''); };
  const send = () => {
    if (busy) { clearTimeout(later.current); setBusy(false); return; }
    const text = draft.trim();
    if (!text) return;
    Keyboard.dismiss();
    setAsked(text); setDraft(''); setBusy(true);
    clearTimeout(later.current);
    later.current = setTimeout(() => { setBusy(false); void Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {}); }, 6000);
  };
  const ready = busy || draft.trim() !== '';
  return <View style={{ flex: 1, backgroundColor: c.bg }}>
    <StatusBar style={dark ? 'light' : 'dark'} />
    <KeyboardAvoidingView behavior={Platform.OS === 'ios' ? 'padding' : undefined} style={{ flex: 1 }}>
      <ScrollView keyboardDismissMode="interactive" keyboardShouldPersistTaps="handled" contentContainerStyle={{ flexGrow: 1, paddingTop: inset.top + 70, paddingHorizontal: 22, paddingBottom: 20 }}>
        {asked === null ? <View style={[s.center, { flex: 1 }]}>
          <Pressable accessibilityRole="button" accessibilityLabel={`${character.name}, değiştirmek için dokun`} onPress={() => { tap(); nextBot(); }}>
            <Animated.View style={{ transform: [{ scale: pop }] }}><Character character={character} size={128} moving={!menu} onFrames={setFps} /></Animated.View>
          </Pressable>
          <T w={700} size={28} style={[s.title, { marginTop: 14, textAlign: 'center' }]}>{'Bugün ne\nyapıyoruz?'}</T>
        </View> : <View style={{ gap: 20 }}>
          <Rise style={{ alignSelf: 'flex-end', maxWidth: '82%' }}><View style={{ backgroundColor: c.tone, borderRadius: 24, paddingVertical: 12, paddingHorizontal: 17 }}><T>{asked}</T></View></Rise>
          <Rise delay={180} style={s.line}>
            <Character character={character} size={44} moving={busy && !menu} />
            <View style={{ marginLeft: 8 }}>{busy ? <Shine text="LoginForm.tsx okunuyor" /> : <T dim size={15}>Bitti</T>}</View>
          </Rise>
          {!busy && ANSWER.map((text, i) => <Rise key={text} delay={i * 140}><T>{text}</T></Rise>)}
        </View>}
      </ScrollView>
      <View style={{ paddingHorizontal: 12, paddingBottom: keys ? 10 : Math.max(inset.bottom - 4, 12) }}>
        <Beam on={busy}>
          <TextInput accessibilityLabel="Mesaj yaz" multiline value={draft} onChangeText={setDraft} placeholder={asked === null ? 'Mesaj yaz' : 'Yanıtla'} placeholderTextColor={c.dim} keyboardAppearance={dark ? 'dark' : 'light'} selectionColor={c.ink}
            style={{ fontFamily: FACE[400], fontSize: 17, lineHeight: 24, color: c.ink, padding: 0, maxHeight: 130, minHeight: 26 }} />
          <View style={[s.line, { marginTop: 11, marginLeft: -8 }]}>
            <Press label="Ekle" style={s.d40}><Icon name="Plus" /></Press>
            <T size={15} style={{ marginLeft: 10 }}>Opus 5.6</T><T size={15} dim style={{ marginLeft: 6, flex: 1 }}>Orta</T>
            <Press label={busy ? 'Durdur' : 'Gönder'} onPress={send} style={{ ...s.d40, borderRadius: 20, backgroundColor: ready ? c.ink : c.tone }}>
              {busy ? <View style={{ width: 13, height: 13, borderRadius: 3.5, backgroundColor: c.on }} /> : <Icon name="ArrowUp" size={22} color={ready ? c.on : c.dim} />}
            </Press>
          </View>
        </Beam>
        {!keys && <View style={s.tabs}>{TABS.map(([icon, label], i) => <Press key={label} label={label} onPress={() => { setTab(i); if (i === 0) reset(); }} style={{ ...s.tab, backgroundColor: tab === i ? c.tone : 'transparent' }}>
          <Icon name={icon} size={25} color={tab === i ? c.ink : c.dim} /></Press>)}</View>}
      </View>
    </KeyboardAvoidingView>
    <View pointerEvents="box-none" style={[s.top, { top: inset.top + 4 }]}>
      <Floating><Round icon="SidebarLeft" label="Menü" onPress={() => { Keyboard.dismiss(); setMenu(true); }} /></Floating>
      {__DEV__ && fps > 0 && <T size={12} dim>{`avatar ${fps} kare/sn`}</T>}
      <Floating>{asked === null ? <Round icon="Search" label="Ara" /> : <><Round icon="ComposeEditSquare" label="Yeni sohbet" onPress={reset} /><Round icon="DotsHorizontal" label="Diğer" /></>}</Floating>
    </View>
    <Menu open={menu} onClose={() => setMenu(false)} onTheme={onTheme} themeName={themeName} />
  </View>;
}

const THEMES = ['Siyah', 'Açık', 'Sistem'] as const;
export default function App() {
  const system = useColorScheme();
  const [theme, setTheme] = useState(0);
  const [splash, setSplash] = useState(true);
  const [still, setStill] = useState<boolean | null>(null);
  const [fonts] = useFonts({ Inter_400Regular, Inter_500Medium, Inter_600SemiBold, Inter_700Bold });
  useEffect(() => {
    void AccessibilityInfo.isReduceMotionEnabled().then(setStill, () => setStill(false));
    const watch = AccessibilityInfo.addEventListener('reduceMotionChanged', setStill);
    return () => watch.remove();
  }, []);
  const name = THEMES[theme % THEMES.length]!;
  const dark = name === 'Sistem' ? system !== 'light' : name === 'Siyah';
  if (!fonts || still === null) return <View style={{ flex: 1, backgroundColor: '#000000' }} />;
  return <SafeAreaProvider><Look.Provider value={{ c: dark ? BLACK : LIGHT, dark, still }}>
    <Body onTheme={() => setTheme(theme + 1)} themeName={name} />
    {splash && <Splash onDone={() => setSplash(false)} />}
  </Look.Provider></SafeAreaProvider>;
}

const s = StyleSheet.create({
  center: { alignItems: 'center', justifyContent: 'center' },
  line: { flexDirection: 'row', alignItems: 'center' },
  title: { lineHeight: 34, letterSpacing: -0.6 },
  h4: { marginTop: 24, marginBottom: 4 },
  row: { flexDirection: 'row', alignItems: 'center', minHeight: 47 },
  d46: { width: 46, height: 46, alignItems: 'center', justifyContent: 'center' },
  d40: { width: 40, height: 40, alignItems: 'center', justifyContent: 'center' },
  top: { position: 'absolute', left: 16, right: 16, flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' },
  bar: { position: 'absolute', left: 16, right: 16, flexDirection: 'row', gap: 10 },
  pill: { height: 48, borderRadius: 24, flexDirection: 'row', alignItems: 'center', gap: 9 },
  tabs: { flexDirection: 'row', justifyContent: 'space-between', paddingHorizontal: 14, marginTop: 10 },
  tab: { width: 70, height: 46, borderRadius: 23, alignItems: 'center', justifyContent: 'center' },
  shadow: { shadowColor: '#000000', shadowOpacity: 0.08, shadowRadius: 12, shadowOffset: { width: 0, height: 5 }, elevation: 3 },
});
