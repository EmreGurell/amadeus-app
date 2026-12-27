// In-app keyboard shortcuts: defaults, user overrides, conflicts and focus guards.
// The Quick Chat global shortcut is registered natively and is not part of this registry.

import { usesCommandKey } from "@/lib/platform";
import { t } from "@amadeus/chat-core/i18n";

export const SHORTCUT_STORAGE_KEY = "amadeus.shortcuts.v1";

export type ShortcutId = "search" | "new-chat" | "settings" | "toggle-sidebar" | "toggle-terminal" | "shortcut-help" | "attention"
  | "new-group" | "bots" | "automations" | "notes" | "customize";

// Where the key press happened: a plain page, a text field, or the terminal.
export type FocusContext = "page" | "text" | "terminal";

export interface ShortcutDefinition {
  id: ShortcutId;
  label: string;
  group: string;
  defaultBinding: string;
  // Extra keys that also trigger the action until the user gives it their own binding; not editable.
  defaultAliases?: readonly string[];
  // Contexts in which the shortcut stays active; others are left to the focused control.
  contexts: readonly FocusContext[];
}

const ANYWHERE: readonly FocusContext[] = ["page", "text"];
const COMMAND = usesCommandKey();
// The defaults are written for a Mac; elsewhere Ctrl takes Command's place.
const main = (binding: string): string => COMMAND ? binding : binding.replace("Shift+Meta", "Ctrl+Shift").replace("Meta", "Ctrl");

export const SHORTCUT_DEFINITIONS: readonly ShortcutDefinition[] = [
  { id: "search", label: t("Ara"), group: t("Gezinme"), defaultBinding: main("Meta+k"), ...(COMMAND ? { defaultAliases: ["Ctrl+k"] } : {}), contexts: ANYWHERE },
  { id: "new-chat", label: t("Yeni sohbet"), group: t("Sohbet"), defaultBinding: main("Meta+n"), contexts: ANYWHERE },
  { id: "new-group", label: t("Yeni grup"), group: t("Sohbet"), defaultBinding: main("Shift+Meta+g"), contexts: ANYWHERE },
  { id: "bots", label: t("Botlar"), group: t("Gezinme"), defaultBinding: main("Shift+Meta+b"), contexts: ANYWHERE },
  { id: "automations", label: t("Otomasyonlar"), group: t("Gezinme"), defaultBinding: main("Shift+Meta+o"), contexts: ANYWHERE },
  { id: "notes", label: t("Notlar"), group: t("Gezinme"), defaultBinding: main("Shift+Meta+n"), contexts: ANYWHERE },
  { id: "customize", label: t("Özelleştir"), group: t("Gezinme"), defaultBinding: main("Shift+Meta+c"), contexts: ANYWHERE },
  { id: "settings", label: t("Ayarlar"), group: t("Gezinme"), defaultBinding: main("Meta+,"), contexts: ANYWHERE },
  { id: "attention", label: t("Dikkat gerektirenler"), group: t("Gezinme"), defaultBinding: main("Shift+Meta+i"), contexts: ANYWHERE },
  { id: "shortcut-help", label: t("Kısayolları göster"), group: t("Gezinme"), defaultBinding: main("Meta+/"), contexts: ANYWHERE },
  { id: "toggle-sidebar", label: t("Sol paneli aç/kapat"), group: t("Görünüm"), defaultBinding: main("Meta+b"), contexts: ANYWHERE },
  { id: "toggle-terminal", label: t("Terminali aç/kapat"), group: t("Görünüm"), defaultBinding: "Ctrl+`", contexts: ["page", "text", "terminal"] },
];

// A disabled shortcut is stored as null; a missing id means "use the default".
export type ShortcutOverrides = Partial<Record<ShortcutId, string | null>>;

type KeyEventLike = Pick<KeyboardEvent, "key" | "code" | "metaKey" | "ctrlKey" | "altKey" | "shiftKey">;

const MODIFIER_ORDER = ["Ctrl", "Alt", "Shift", "Meta"] as const;
const MODIFIER_KEYS = new Set(["Control", "Alt", "Shift", "Meta", "AltGraph", "CapsLock", "Fn"]);
const NAMED_KEYS = new Set([
  "Tab", "Enter", "Escape", "Space", "Backspace", "Delete", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight",
  "Home", "End", "PageUp", "PageDown",
]);

// Punctuation is matched by physical key, named after its US layout character, so a binding
// means the same key on every layout (the same choice the terminal toggle already made).
const PUNCTUATION_CODES: Record<string, string> = {
  Backquote: "`", Slash: "/", Comma: ",", Period: ".", Semicolon: ";", Quote: "'", BracketLeft: "[", BracketRight: "]",
  Backslash: "\\", Minus: "-", Equal: "=",
};

function keyName(event: KeyEventLike): string | null {
  if (MODIFIER_KEYS.has(event.key)) return null;
  if (/^Key[A-Z]$/.test(event.code)) return event.code.slice(3).toLowerCase();
  if (/^Digit[0-9]$/.test(event.code)) return event.code.slice(5);
  if (PUNCTUATION_CODES[event.code]) return PUNCTUATION_CODES[event.code]!;
  if (event.key === " ") return "Space";
  if (/^F([1-9]|1[0-2])$/.test(event.key) || NAMED_KEYS.has(event.key)) return event.key;
  return event.key.length === 1 ? event.key : null;
}

// "Meta+K" style, modifiers in a fixed order so equal bindings compare equal.
export function bindingFromEvent(event: KeyEventLike): string | null {
  const key = keyName(event);
  if (key === null) return null;
  const modifiers = [event.ctrlKey && "Ctrl", event.altKey && "Alt", event.shiftKey && "Shift", event.metaKey && "Meta"]
    .filter((name): name is string => typeof name === "string");
  return [...modifiers, key.length === 1 ? key.toLowerCase() : key].join("+");
}

// A trailing "++" (or a lone "+") means the "+" key itself, not a separator.
function splitBinding(binding: string): string[] {
  if (binding === "+") return ["+"];
  return binding.replace(/\+\+$/, "+plus").split("+").map((part) => part === "plus" ? "+" : part);
}

export function normalizeBinding(binding: string): string | null {
  const parts = splitBinding(binding);
  const key = parts.pop();
  if (!key) return null;
  if (parts.some((part) => !(MODIFIER_ORDER as readonly string[]).includes(part)) || new Set(parts).size !== parts.length) return null;
  if (key.length > 1 && !NAMED_KEYS.has(key) && !/^F([1-9]|1[0-2])$/.test(key)) return null;
  const ordered = MODIFIER_ORDER.filter((name) => parts.includes(name));
  return [...ordered, key.length === 1 ? key.toLowerCase() : key].join("+");
}

// Plain letters, digits and Shift-only combinations would hijack typing; function keys may stand alone.
export function isAssignableBinding(binding: string): boolean {
  const normalized = normalizeBinding(binding);
  if (normalized === null) return false;
  const parts = splitBinding(normalized);
  const key = parts[parts.length - 1]!;
  if (/^F([1-9]|1[0-2])$/.test(key)) return true;
  return parts.some((part) => part === "Ctrl" || part === "Alt" || part === "Meta");
}

const KEY_SYMBOLS: Record<string, string> = { Ctrl: "⌃", Alt: "⌥", Shift: "⇧", Meta: "⌘", Tab: "⇥", Enter: "↩", Escape: "⎋",
  Space: t("Boşluk"), Backspace: "⌫", Delete: "⌦", ArrowUp: "↑", ArrowDown: "↓", ArrowLeft: "←", ArrowRight: "→" };

export function formatBinding(binding: string): string {
  if (!COMMAND) return bindingLabel(binding);
  const normalized = normalizeBinding(binding) ?? binding;
  return splitBinding(normalized).map((part) => KEY_SYMBOLS[part] ?? part.toUpperCase()).join(" ");
}

// The short form beside a menu entry: "⇧⌘N" on a Mac, "Ctrl+Shift+N" elsewhere.
export function shortcutHint(id: ShortcutId, overrides: ShortcutOverrides): string | null {
  const binding = effectiveBinding(id, overrides);
  if (binding === null) return null;
  return COMMAND ? formatBinding(binding).replaceAll(" ", "") : bindingLabel(binding);
}

// Plain-text form for tooltips: "Ctrl+`", "Cmd+K".
export function bindingLabel(binding: string): string {
  const normalized = normalizeBinding(binding) ?? binding;
  return splitBinding(normalized).map((part) => part === "Meta" ? (COMMAND ? "Cmd" : "Win") : part.length === 1 ? part.toUpperCase() : part).join("+");
}

// ARIA spells the modifier "Control" and wants single letters upper-cased.
export function ariaKeyShortcuts(binding: string | null): string | undefined {
  const normalized = binding === null ? null : normalizeBinding(binding);
  if (normalized === null) return undefined;
  return splitBinding(normalized).map((part) => part === "Ctrl" ? "Control" : part.length === 1 ? part.toUpperCase() : part).join("+");
}

export function ariaKeyShortcutsFor(id: ShortcutId, overrides: ShortcutOverrides): string | undefined {
  const keys = [effectiveBinding(id, overrides), ...activeAliases(definitionFor(id), overrides)]
    .map((binding) => ariaKeyShortcuts(binding)).filter((value): value is string => value !== undefined);
  return keys.length > 0 ? keys.join(" ") : undefined;
}

export function definitionFor(id: ShortcutId): ShortcutDefinition {
  return SHORTCUT_DEFINITIONS.find((definition) => definition.id === id)!;
}

// null when the shortcut is disabled.
export function effectiveBinding(id: ShortcutId, overrides: ShortcutOverrides): string | null {
  if (Object.prototype.hasOwnProperty.call(overrides, id)) {
    const value = overrides[id];
    return value === null || value === undefined ? null : value;
  }
  return definitionFor(id).defaultBinding;
}

// Ids that share a binding with at least one other enabled shortcut.
export function findConflicts(overrides: ShortcutOverrides): Map<ShortcutId, ShortcutId[]> {
  const byBinding = new Map<string, ShortcutId[]>();
  for (const { id } of SHORTCUT_DEFINITIONS) {
    const binding = effectiveBinding(id, overrides);
    if (binding === null) continue;
    byBinding.set(binding, [...(byBinding.get(binding) ?? []), id]);
  }
  const conflicts = new Map<ShortcutId, ShortcutId[]>();
  for (const ids of byBinding.values()) {
    if (ids.length > 1) for (const id of ids) conflicts.set(id, ids.filter((other) => other !== id));
  }
  return conflicts;
}

export function focusContextOf(target: EventTarget | null): FocusContext {
  if (!(target instanceof Element)) return "page";
  if (target.closest(".workspace-terminal, .xterm")) return "terminal";
  if (target.closest("input, textarea, select, [contenteditable=''], [contenteditable='true']")) return "text";
  return "page";
}

export function resolveShortcut(event: KeyEventLike & { repeat?: boolean }, overrides: ShortcutOverrides,
  context: FocusContext): ShortcutId | null {
  if (event.repeat) return null;
  const pressed = bindingFromEvent(event);
  if (pressed === null) return null;
  // An explicit binding wins over another action's default alias.
  for (const definition of SHORTCUT_DEFINITIONS) {
    if (effectiveBinding(definition.id, overrides) === pressed && definition.contexts.includes(context)) return definition.id;
  }
  for (const definition of SHORTCUT_DEFINITIONS) {
    if (activeAliases(definition, overrides).includes(pressed) && definition.contexts.includes(context)) return definition.id;
  }
  return null;
}

function activeAliases(definition: ShortcutDefinition, overrides: ShortcutOverrides): readonly string[] {
  return Object.prototype.hasOwnProperty.call(overrides, definition.id) ? [] : definition.defaultAliases ?? [];
}

// Unknown ids and unusable bindings are dropped so a hand-edited or older value cannot break typing.
export function sanitizeOverrides(raw: unknown): ShortcutOverrides {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return {};
  const result: ShortcutOverrides = {};
  for (const { id } of SHORTCUT_DEFINITIONS) {
    if (!Object.prototype.hasOwnProperty.call(raw, id)) continue;
    const value = (raw as Record<string, unknown>)[id];
    if (value === null) result[id] = null;
    else if (typeof value === "string" && isAssignableBinding(value)) result[id] = normalizeBinding(value)!;
  }
  return result;
}

export function readShortcutOverrides(storage: Pick<Storage, "getItem"> | null = safeStorage()): ShortcutOverrides {
  try {
    const raw = storage?.getItem(SHORTCUT_STORAGE_KEY);
    return raw ? sanitizeOverrides(JSON.parse(raw)) : {};
  } catch {
    return {};
  }
}

export function writeShortcutOverrides(overrides: ShortcutOverrides, storage: Pick<Storage, "setItem" | "removeItem"> | null = safeStorage()): boolean {
  try {
    if (!storage) return false;
    if (Object.keys(overrides).length === 0) storage.removeItem(SHORTCUT_STORAGE_KEY);
    else storage.setItem(SHORTCUT_STORAGE_KEY, JSON.stringify(overrides));
    return true;
  } catch {
    return false;
  }
}

function safeStorage(): Storage | null {
  try {
    return typeof window === "undefined" ? null : window.localStorage;
  } catch {
    return null;
  }
}

// Setting a shortcut back to its default drops the override instead of pinning the default value.
export function withBinding(overrides: ShortcutOverrides, id: ShortcutId, binding: string | null): ShortcutOverrides {
  const next = { ...overrides };
  if (binding !== null && normalizeBinding(binding) === definitionFor(id).defaultBinding) delete next[id];
  else next[id] = binding === null ? null : normalizeBinding(binding);
  return next;
}
