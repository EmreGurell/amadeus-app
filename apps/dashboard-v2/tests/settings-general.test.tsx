import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsAdvanced } from "@/components/app/settings-advanced";
import { SettingsAppearance } from "@/components/app/settings-appearance";
import { SettingsGeneral } from "@/components/app/settings-general";
import {
  applyGeneralDisplayPreferences,
  readGeneralDisplayPreferences,
  writeGeneralDisplayPreferences,
} from "@/lib/general-preferences";
import { recordJournalStat } from "@/lib/chat-journal-read";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));

vi.mock("@/lib/api", () => ({}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));

describe("settings general", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    mocks.invoke.mockReset().mockImplementation(async (command: string) => command === "server_list"
      ? { servers: [], default_env: "local" } : { enabled: true, registered: true, error: null });
    window.localStorage.clear();
    document.documentElement.removeAttribute("data-reduced-motion");
    document.documentElement.removeAttribute("data-theme-preset");
    document.documentElement.removeAttribute("data-accent");
    document.documentElement.removeAttribute("data-bui-theme");
    document.documentElement.style.removeProperty("--chat-font-family");
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("shows the Quick Chat row and no profile form", async () => {
    await act(async () => { root?.render(<SettingsGeneral />); await Promise.resolve(); });
    expect(container.querySelector('[aria-label="Hızlı erişim kısayolu"]')).not.toBeNull();
    expect(container.querySelector("input, textarea")).toBeNull();
  });

  it("stores and applies local appearance preferences and shows no switch for features that do not exist yet", async () => {
    await act(async () => {
      root?.render(<SettingsAppearance />);
      await Promise.resolve();
    });

    const fontField = container.querySelector<HTMLInputElement>('[aria-label="Sohbet yazı tipi"]')!;
    const valueSetter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      valueSetter.call(fontField, "Example Mono");
      fontField.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const reduceSwitch = container.querySelector<HTMLButtonElement>('[aria-label="Hareket azalt"]')!;
    await act(async () => { reduceSwitch.click(); });

    expect(readGeneralDisplayPreferences()).toEqual({ fontFamily: "Example Mono", reduceMotion: true, theme: "ventura", accent: "red", componentLook: "amadeus" });
    expect(document.documentElement.style.getPropertyValue("--chat-font-family")).toContain('"Example Mono"');
    expect(document.documentElement.dataset.reducedMotion).toBe("true");
    expect(container.textContent).not.toMatch(/Yakında|Açılışta başlat|Bilgisayarı uyanık tut/);

    writeGeneralDisplayPreferences({ fontFamily: "", reduceMotion: false, theme: "ventura", accent: "red" });
  });

  it("applies stored display preferences when the main entry point initializes them", () => {
    window.localStorage.setItem("amadeus.v2.general.display", JSON.stringify({ fontFamily: "Startup Mono", reduceMotion: true }));

    applyGeneralDisplayPreferences();

    expect(document.documentElement.style.getPropertyValue("--chat-font-family")).toContain('"Startup Mono"');
    expect(document.documentElement.dataset.reducedMotion).toBe("true");
  });

  it("reapplies display preferences received from another window", () => {
    window.localStorage.setItem("amadeus.v2.general.display", JSON.stringify({ fontFamily: "Synced Mono", reduceMotion: true }));

    window.dispatchEvent(new StorageEvent("storage", { key: "amadeus.v2.general.display" }));

    expect(document.documentElement.style.getPropertyValue("--chat-font-family")).toContain('"Synced Mono"');
    expect(document.documentElement.dataset.reducedMotion).toBe("true");
  });

  it("picks the theme and accent colour, stores them and puts them on the root element", async () => {
    await act(async () => {
      root?.render(<SettingsAppearance />);
      await Promise.resolve();
    });
    const radio = (group: string, label: string) =>
      [...container.querySelectorAll<HTMLButtonElement>(`[role="radiogroup"][aria-label="${group}"] [role="radio"]`)]
        .find((node) => (node.getAttribute("aria-label") ?? node.textContent) === label)!;

    expect(radio("Tema", "Ventura").getAttribute("aria-checked")).toBe("true");
    expect(radio("Vurgu rengi", "Kırmızı").getAttribute("aria-checked")).toBe("true");

    await act(async () => { radio("Tema", "Klasik").click(); });
    await act(async () => { radio("Vurgu rengi", "Turkuaz").click(); });

    expect(radio("Tema", "Klasik").getAttribute("aria-checked")).toBe("true");
    expect(radio("Vurgu rengi", "Turkuaz").getAttribute("aria-checked")).toBe("true");
    expect(readGeneralDisplayPreferences()).toMatchObject({ theme: "classic", accent: "teal" });
    expect(document.documentElement.dataset.themePreset).toBe("classic");
    expect(document.documentElement.dataset.accent).toBe("teal");
  });

  it("keeps the other appearance values when only the theme changes", async () => {
    writeGeneralDisplayPreferences({ fontFamily: "Keep Mono", reduceMotion: true, theme: "ventura", accent: "amber" });
    await act(async () => {
      root?.render(<SettingsAppearance />);
      await Promise.resolve();
    });
    const classic = [...container.querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="Tema"] [role="radio"]')].find((node) => node.textContent === "Klasik")!;
    await act(async () => { classic.click(); });
    expect(readGeneralDisplayPreferences()).toEqual({ fontFamily: "Keep Mono", reduceMotion: true, theme: "classic", accent: "amber", componentLook: "amadeus" });
  });

  it("switches the component look between Amadeus and Beautiful UI, stores it and marks the root element", async () => {
    await act(async () => {
      root?.render(<SettingsAppearance />);
      await Promise.resolve();
    });
    const radio = (label: string) =>
      [...container.querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="Bileşen görünümü"] [role="radio"]')]
        .find((node) => node.textContent === label)!;

    expect(radio("Amadeus").getAttribute("aria-checked")).toBe("true");
    expect(document.documentElement.dataset.buiTheme).toBeUndefined();

    await act(async () => { radio("Özgün").click(); });
    expect(radio("Özgün").getAttribute("aria-checked")).toBe("true");
    expect(readGeneralDisplayPreferences()).toMatchObject({ componentLook: "original", theme: "ventura", accent: "red" });
    expect(document.documentElement.getAttribute("data-bui-theme")).toBe("original");

    await act(async () => { radio("Amadeus").click(); });
    expect(readGeneralDisplayPreferences().componentLook).toBe("amadeus");
    expect(document.documentElement.hasAttribute("data-bui-theme")).toBe(false);
  });

  it("applies the component look stored by another window and falls back to Amadeus for unknown values", () => {
    window.localStorage.setItem("amadeus.v2.general.display", JSON.stringify({ componentLook: "original" }));
    window.dispatchEvent(new StorageEvent("storage", { key: "amadeus.v2.general.display" }));
    expect(document.documentElement.getAttribute("data-bui-theme")).toBe("original");

    window.localStorage.setItem("amadeus.v2.general.display", JSON.stringify({ componentLook: "neon" }));
    window.dispatchEvent(new StorageEvent("storage", { key: "amadeus.v2.general.display" }));
    expect(readGeneralDisplayPreferences().componentLook).toBe("amadeus");
    expect(document.documentElement.hasAttribute("data-bui-theme")).toBe(false);
  });

  it("toggles the journal flags from settings (default off) and shows and resets the counter", async () => {
    await act(async () => { root?.render(<SettingsAdvanced />); await Promise.resolve(); });
    const readSwitch = container.querySelector<HTMLButtonElement>('[aria-label="Sohbetleri yeni kayıttan aç"]')!;
    const shadowSwitch = container.querySelector<HTMLButtonElement>('[aria-label="Yeni kaydı eskisiyle karşılaştır"]')!;
    expect(readSwitch.getAttribute("aria-checked")).toBe("false");
    expect(shadowSwitch.getAttribute("aria-checked")).toBe("false");
    expect(window.localStorage.getItem("amadeus.journalRead")).toBeNull();
    expect(container.textContent).not.toContain("Sıfırla");

    await act(async () => { readSwitch.click(); });
    expect(window.localStorage.getItem("amadeus.journalRead")).toBe("1");
    expect(readSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => { shadowSwitch.click(); });
    expect(window.localStorage.getItem("amadeus.journalShadowRead")).toBe("1");
    await act(async () => { readSwitch.click(); });
    expect(window.localStorage.getItem("amadeus.journalRead")).toBeNull();
    expect(readSwitch.getAttribute("aria-checked")).toBe("false");

    await act(async () => {
      for (const outcome of ["journal", "different", "different", "unproven"]) recordJournalStat("read", outcome);
      recordJournalStat("shadow", "equal");
      recordJournalStat("shadow", "different");
    });
    expect(container.textContent).toContain("Defterden çizilen: 1 · Kayıtlıya dönen: 3");
    expect(container.textContent).toContain("Dönüş nedenleri: different 2, unproven 1");
    expect(container.textContent).toContain("Karşılaştırma: eşit 1, fark 1");

    const reset = Array.from(container.querySelectorAll<HTMLButtonElement>("button")).find((button) => button.textContent === "Sıfırla")!;
    await act(async () => { reset.click(); });
    expect(window.localStorage.getItem("amadeus.journalStats")).toBeNull();
    expect(container.textContent).not.toContain("Sıfırla");
  });

  it("falls back to Ventura and red for stored values it does not know", () => {
    window.localStorage.setItem("amadeus.v2.general.display", JSON.stringify({ theme: "neon", accent: "purple" }));
    expect(readGeneralDisplayPreferences()).toMatchObject({ theme: "ventura", accent: "red" });
    window.localStorage.setItem("amadeus.v2.general.display", JSON.stringify({ fontFamily: "Old Mono" }));
    expect(readGeneralDisplayPreferences()).toMatchObject({ fontFamily: "Old Mono", theme: "ventura", accent: "red" });
    applyGeneralDisplayPreferences();
    expect(document.documentElement.dataset.themePreset).toBe("ventura");
    expect(document.documentElement.dataset.accent).toBe("red");
  });

  it("defines every accent in the stylesheet and tints the selection in both themes", () => {
    const css = readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../src/index.css"), "utf8");
    for (const accent of ["indigo", "teal", "rose", "amber"]) expect(css).toContain(`html[data-accent="${accent}"]`);
    expect(css).toMatch(/html ::selection\s*\{[^}]*var\(--tint\)/);
    expect(css).toContain('html[data-theme-preset="classic"]');
  });
});
