/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ShortcutHelpDialog } from "@/components/app/shortcut-help-dialog";
import { updateShortcutOverrides } from "@/lib/shortcut-store";
import { SHORTCUT_DEFINITIONS } from "@/lib/shortcuts";

let root: Root | undefined;
let container: HTMLDivElement;

async function mount(open = true, onEdit = vi.fn(), onOpenChange = vi.fn()) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(<ShortcutHelpDialog onEdit={onEdit} onOpenChange={onOpenChange} open={open} />); });
  return { onEdit, onOpenChange };
}
const rows = () => [...document.querySelectorAll("li")].map((row) => row.textContent ?? "");

describe("shortcut help dialog", () => {
  beforeEach(() => { (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true; });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    updateShortcutOverrides({});
    window.localStorage.clear();
  });

  it("lists every registered shortcut with its default keys", async () => {
    await mount();
    expect(rows()).toHaveLength(SHORTCUT_DEFINITIONS.length);
    expect(rows()).toContain("Ara⌘ K");
    expect(rows()).toContain("Kısayolları göster⌘ /");
    expect(rows()).toContain("Terminali aç/kapat⌃ `");
  });

  it("shows changed and disabled shortcuts the way they are bound now", async () => {
    updateShortcutOverrides({ search: "Meta+j", "toggle-sidebar": null });
    await mount();
    expect(rows()).toContain("Ara⌘ J");
    expect(rows()).toContain("Sol paneli aç/kapatKapalı");
  });

  it("renders nothing while closed", async () => {
    await mount(false);
    expect(document.querySelector("li")).toBeNull();
  });

  it("hands over to the settings tab", async () => {
    const { onEdit } = await mount();
    const edit = [...document.querySelectorAll("button")].find((node) => node.textContent === "Kısayolları düzenle")!;
    await act(async () => { edit.click(); });
    expect(onEdit).toHaveBeenCalledTimes(1);
  });
});
