import { useSyncExternalStore } from 'react';
import { Platform } from 'react-native';
import { THEME_CHOICES, themeChoiceLabel } from '../../application/theme-choice.ts';
import { themeChoice } from '../container.ts';
import { Section } from './Section.tsx';
import { Segments } from './Segments.tsx';

const OPTIONS = THEME_CHOICES.map((id) => ({ id, label: themeChoiceLabel[id] }));

// Android has no colours that follow the theme yet (dynamic-color.ts): it stays black and offers no choice.
export function ThemeSection() {
  const current = useSyncExternalStore(themeChoice.subscribe, themeChoice.get);
  if (Platform.OS !== 'ios') return null;
  return <Section title="Tema">
    <Segments label="Tema" value={current} options={OPTIONS} onChange={themeChoice.set} />
  </Section>;
}
