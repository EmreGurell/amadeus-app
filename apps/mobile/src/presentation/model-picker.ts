import type { ChatTarget } from '../application/chat-target.ts';

// Desktop model-picker.tsx:471-494. Ollama keeps its position, but mobile cannot select it.
export const AGENTS_TAB = 'agents';
export const PICKER_BRANDS = ['claude', 'codex', 'ollama'] as const;

export function initialPickerTab(value: ChatTarget | null, usableProviderIds: string[]): string {
  return value?.kind === 'brand' && usableProviderIds.includes(value.brand) ? value.brand : AGENTS_TAB;
}

// Desktop model-picker.tsx:282-290: match either locale, without stripping accents or splitting words.
export function matchesQuery(values: string[], query: string): boolean {
  const needle = query.trim();
  if (!needle) return true;
  return ['tr-TR', 'en-US'].some((locale) => {
    const lowered = needle.toLocaleLowerCase(locale);
    return values.some((value) => value.toLocaleLowerCase(locale).includes(lowered));
  });
}

export function filterPickerRows<T extends { label: string; search?: string[] }>(rows: T[], query: string): T[] {
  const needle = query.trim();
  return needle ? rows.filter((row) => matchesQuery([row.label, ...(row.search ?? [])], needle)) : rows;
}
