/** @vitest-environment jsdom */
import { describe, expect, it } from "vitest";
import {
  SHORTCUT_DEFINITIONS, ariaKeyShortcuts, ariaKeyShortcutsFor, bindingLabel, SHORTCUT_STORAGE_KEY, bindingFromEvent, effectiveBinding, findConflicts, focusContextOf, formatBinding,
  isAssignableBinding, normalizeBinding, readShortcutOverrides, resolveShortcut, sanitizeOverrides, withBinding, writeShortcutOverrides,
} from "@/lib/shortcuts";

const press = (key: string, extra: Partial<KeyboardEvent> = {}) => ({
  key, code: /^[a-z]$/i.test(key) ? `Key${key.toUpperCase()}` : "", metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, ...extra,
});

function memoryStorage(initial?: string) {
  const data = new Map<string, string>(initial === undefined ? [] : [[SHORTCUT_STORAGE_KEY, initial]]);
  return {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => { data.set(key, value); },
    removeItem: (key: string) => { data.delete(key); },
    data,
  };
}

describe("binding strings", () => {
  it("builds one canonical form regardless of modifier order", () => {
    expect(bindingFromEvent(press("k", { metaKey: true }))).toBe("Meta+k");
    expect(bindingFromEvent(press("Tab", { shiftKey: true, ctrlKey: true }))).toBe("Ctrl+Shift+Tab");
    expect(bindingFromEvent(press("k", { metaKey: true, code: "" }))).toBe("Meta+k");
    expect(normalizeBinding("Shift+Ctrl+Tab")).toBe("Ctrl+Shift+Tab");
    expect(normalizeBinding("Meta+K")).toBe("Meta+k");
  });

  it("ignores modifier-only presses", () => {
    expect(bindingFromEvent(press("Meta", { metaKey: true }))).toBeNull();
    expect(bindingFromEvent(press("Shift", { shiftKey: true }))).toBeNull();
  });

  it("reads the physical letter even when Option or Shift change the character", () => {
    expect(bindingFromEvent(press("∫", { code: "KeyB", altKey: true }))).toBe("Alt+b");
  });

  it("matches punctuation by physical key so non-US layouts still hit the defaults", () => {
    // Turkish Q: Ctrl+Backquote types a double quote, Shift+7 types a slash; the physical keys are what count.
    expect(bindingFromEvent(press("\"", { code: "Backquote", ctrlKey: true }))).toBe("Ctrl+`");
    expect(resolveShortcut(press("\"", { code: "Backquote", ctrlKey: true }), {}, "page")).toBe("toggle-terminal");
    expect(resolveShortcut(press(",", { code: "Comma", metaKey: true }), {}, "page")).toBe("settings");
  });

  it("handles punctuation keys and the plus key", () => {
    expect(bindingFromEvent(press("`", { code: "Backquote", ctrlKey: true }))).toBe("Ctrl+`");
    expect(normalizeBinding("Meta++")).toBe("Meta++");
    expect(normalizeBinding("Meta+Bogus")).toBeNull();
    expect(normalizeBinding("Hyper+K")).toBeNull();
    expect(normalizeBinding("Meta+Meta+K")).toBeNull();
  });

  it("only assigns combinations that cannot hijack typing", () => {
    expect(isAssignableBinding("k")).toBe(false);
    expect(isAssignableBinding("Shift+k")).toBe(false);
    expect(isAssignableBinding("Meta+k")).toBe(true);
    expect(isAssignableBinding("Ctrl+Tab")).toBe(true);
    expect(isAssignableBinding("F5")).toBe(true);
  });

  it("spells bindings the way aria-keyshortcuts expects", () => {
    expect(ariaKeyShortcuts("Meta+k")).toBe("Meta+K");
    expect(ariaKeyShortcuts("Ctrl+`")).toBe("Control+`");
    expect(ariaKeyShortcuts(null)).toBeUndefined();
  });

  it("formats bindings for display", () => {
    expect(formatBinding("Meta+k")).toBe("⌘ K");
    expect(formatBinding("Ctrl+Shift+Tab")).toBe("⌃ ⇧ ⇥");
    expect(formatBinding("Meta++")).toBe("⌘ +");
  });
});

describe("defaults and conflicts", () => {
  it("ships conflict-free defaults that are all assignable", () => {
    expect(findConflicts({}).size).toBe(0);
    for (const definition of SHORTCUT_DEFINITIONS) {
      expect(isAssignableBinding(definition.defaultBinding)).toBe(true);
      expect(normalizeBinding(definition.defaultBinding)).toBe(definition.defaultBinding);
    }
  });

  it("reports every shortcut that shares a binding", () => {
    const conflicts = findConflicts({ "new-chat": "Meta+k" });
    expect(conflicts.get("new-chat")).toEqual(["search"]);
    expect(conflicts.get("search")).toEqual(["new-chat"]);
  });

  it("does not count a disabled shortcut as a conflict", () => {
    expect(findConflicts({ search: null, "new-chat": "Meta+k" }).size).toBe(0);
    expect(effectiveBinding("search", { search: null })).toBeNull();
  });

  it("dropping back to the default removes the override", () => {
    const changed = withBinding({}, "search", "Meta+j");
    expect(changed).toEqual({ search: "Meta+j" });
    expect(withBinding(changed, "search", "Meta+K")).toEqual({});
    expect(withBinding({}, "search", null)).toEqual({ search: null });
  });
});

describe("resolving key presses", () => {
  it("matches the default and a changed binding, not the old one", () => {
    expect(resolveShortcut(press("k", { metaKey: true }), {}, "page")).toBe("search");
    const overrides = { search: "Meta+j" };
    expect(resolveShortcut(press("j", { metaKey: true }), overrides, "page")).toBe("search");
    expect(resolveShortcut(press("k", { metaKey: true }), overrides, "page")).toBeNull();
  });

  it("keeps Ctrl+K as a default alias for search until the user rebinds or disables it", () => {
    expect(resolveShortcut(press("k", { ctrlKey: true }), {}, "page")).toBe("search");
    expect(resolveShortcut(press("k", { ctrlKey: true }), { search: "Meta+j" }, "page")).toBeNull();
    expect(resolveShortcut(press("k", { ctrlKey: true }), { search: null }, "page")).toBeNull();
    expect(ariaKeyShortcutsFor("search", {})).toBe("Meta+K Control+K");
    expect(ariaKeyShortcutsFor("search", { search: "Meta+j" })).toBe("Meta+J");
    expect(ariaKeyShortcutsFor("search", { search: null })).toBeUndefined();
  });

  it("lets an explicit binding beat another action's default alias", () => {
    expect(resolveShortcut(press("k", { ctrlKey: true }), { "new-chat": "Ctrl+k" }, "page")).toBe("new-chat");
  });

  it("labels bindings as plain text for tooltips", () => {
    expect(bindingLabel("Ctrl+`")).toBe("Ctrl+`");
    expect(bindingLabel("Meta+k")).toBe("Cmd+K");
    expect(bindingLabel("Ctrl+Shift+Tab")).toBe("Ctrl+Shift+Tab");
  });

  it("does nothing for a disabled shortcut or a key repeat", () => {
    expect(resolveShortcut(press("k", { metaKey: true }), { search: null }, "page")).toBeNull();
    expect(resolveShortcut({ ...press("k", { metaKey: true }), repeat: true }, {}, "page")).toBeNull();
  });

  it("leaves the terminal alone except for the terminal toggle", () => {
    expect(resolveShortcut(press("k", { metaKey: true }), {}, "terminal")).toBeNull();
    expect(resolveShortcut(press("`", { code: "Backquote", ctrlKey: true }), {}, "terminal")).toBe("toggle-terminal");
  });

  it("still fires modifier shortcuts inside a text field", () => {
    expect(resolveShortcut(press("n", { metaKey: true }), {}, "text")).toBe("new-chat");
  });

  it("detects the focus context from the event target", () => {
    // xterm focuses a helper textarea inside its own container; it must count as the terminal, not a text field.
    document.body.innerHTML = `<input id="a"><div class="workspace-terminal"><div class="xterm"><textarea id="b"></textarea></div></div><p id="c"></p>`;
    expect(focusContextOf(document.getElementById("a"))).toBe("text");
    expect(focusContextOf(document.getElementById("b"))).toBe("terminal");
    expect(focusContextOf(document.getElementById("c"))).toBe("page");
    expect(focusContextOf(null)).toBe("page");
  });
});

describe("persistence", () => {
  it("round-trips overrides and removes the key when nothing is overridden", () => {
    const storage = memoryStorage();
    expect(writeShortcutOverrides({ search: "Meta+j", settings: null }, storage)).toBe(true);
    expect(readShortcutOverrides(storage)).toEqual({ search: "Meta+j", settings: null });
    writeShortcutOverrides({}, storage);
    expect(storage.data.has(SHORTCUT_STORAGE_KEY)).toBe(false);
  });

  it("drops unknown ids and unusable bindings instead of failing", () => {
    expect(sanitizeOverrides({ search: "k", bogus: "Meta+k", settings: 5, "new-chat": "Shift+Ctrl+n" })).toEqual({ "new-chat": "Ctrl+Shift+n" });
    expect(sanitizeOverrides([])).toEqual({});
    expect(sanitizeOverrides(null)).toEqual({});
  });

  it("falls back to defaults when storage is unreadable or corrupt", () => {
    expect(readShortcutOverrides(memoryStorage("{not json"))).toEqual({});
    expect(readShortcutOverrides({ getItem: () => { throw new Error("blocked"); } })).toEqual({});
    expect(readShortcutOverrides(null)).toEqual({});
  });

  it("reports a failed write", () => {
    expect(writeShortcutOverrides({ search: null }, { setItem: () => { throw new Error("full"); }, removeItem: () => {} })).toBe(false);
    expect(writeShortcutOverrides({ search: null }, null)).toBe(false);
  });
});
