import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SearchDialog, type SearchActionTarget } from "@/components/app/search-dialog";

const mocks = vi.hoisted(() => ({ apiJsonWithTimeout: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJsonWithTimeout: mocks.apiJsonWithTimeout }));
vi.mock("@/hooks/use-voice-dictation-support", () => ({ useVoiceDictationSupported: () => false }));

let root: Root | undefined;

async function mountSearch(claudeImport: boolean | undefined, query: string) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const onSelectAction = vi.fn((_target: SearchActionTarget) => true);
  Element.prototype.scrollIntoView = vi.fn();
  vi.stubGlobal("ResizeObserver", class { observe() { /* jsdom */ } unobserve() { /* jsdom */ } disconnect() { /* jsdom */ } });
  mocks.apiJsonWithTimeout.mockResolvedValue([]);
  await act(async () => root?.render(<SearchDialog claudeImport={claudeImport} onOpenChange={vi.fn()} onSelectAction={onSelectAction} onSelectSession={() => true} open sessions={[]} />));
  const input = document.body.querySelector<HTMLInputElement>("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, query);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  return onSelectAction;
}

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("search dialog: Claude Code sohbetini sürdür", () => {
  it("is listed, and opens the import, only when the local gateway offers it", async () => {
    const onSelectAction = await mountSearch(true, "claude code");
    const item = [...document.body.querySelectorAll<HTMLElement>("[cmdk-item]")].find((el) => el.textContent?.includes("Claude Code sohbetini sürdür"));
    expect(item).toBeDefined();
    await act(async () => { item?.click(); });
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "claude-import" });
  });

  it("is listed before anything is typed, with the other actions still there", async () => {
    await mountSearch(true, "");
    for (const label of ["Yeni sohbet", "Claude Code sohbetini sürdür", "Ayarlar"]) expect(document.body.textContent).toContain(label);
  });

  it("is absent when the capability is off or unknown", async () => {
    for (const flag of [false, undefined]) {
      await mountSearch(flag, "claude code");
      expect(document.body.textContent).not.toContain("Claude Code sohbetini sürdür");
      await act(async () => root?.unmount());
      root = undefined;
      document.body.innerHTML = "";
    }
  });
});
