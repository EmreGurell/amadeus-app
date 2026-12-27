// The defaults are chosen when the module loads, so the platform is set before the import.
beforeEach(() => {
  vi.resetModules();
  vi.stubGlobal("navigator", { platform: "Win32", userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64)" });
});
afterEach(() => vi.unstubAllGlobals());

it("uses Ctrl for every default and writes it out", async () => {
  const { SHORTCUT_DEFINITIONS, findConflicts, formatBinding, normalizeBinding, shortcutHint } = await import("@/lib/shortcuts");
  for (const { id, defaultBinding } of SHORTCUT_DEFINITIONS) {
    expect(`${id}:${defaultBinding}`).not.toContain("Meta");
    expect(normalizeBinding(defaultBinding)).toBe(defaultBinding);
  }
  expect(findConflicts({}).size).toBe(0);
  expect(shortcutHint("search", {})).toBe("Ctrl+K");
  expect(shortcutHint("notes", {})).toBe("Ctrl+Shift+N");
  expect(shortcutHint("notes", { notes: null })).toBeNull();
  expect(formatBinding("Ctrl+Shift+n")).toBe("Ctrl+Shift+N");
});
