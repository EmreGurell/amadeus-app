import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsAppUpdate } from "@/components/app/settings-app-update";
import { checkAppUpdate, installAppUpdate, readAppUpdate, resetAppUpdateForTests, setAppUpdateChannel } from "@/lib/app-updates";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class { onmessage: unknown } }));

type Answers = Partial<Record<"update_status" | "update_set_channel" | "update_check" | "update_install", (args: any) => unknown>>;
const status = (over = {}) => ({ version: "1.2.0", supported: true, channel: "stable", ...over });
const NEW = { version: "1.3.0", notes: "Daha hızlı açılış" };

describe("the app's own updates", () => {
  let root: Root; let container: HTMLDivElement;
  const answer = (answers: Answers) => mocks.invoke.mockImplementation(async (command: keyof Answers, args: unknown) =>
    ({ update_status: () => status(), ...answers }[command] as (args: unknown) => unknown)(args));
  const calls = (command: string) => mocks.invoke.mock.calls.filter(([name]) => name === command).length;
  const render = () => act(async () => root.render(<SettingsAppUpdate />));
  const button = () => container.querySelector<HTMLButtonElement>("button")!;
  const said = () => container.querySelector('[role="status"]')!.textContent;

  beforeEach(() => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    (window as any).__TAURI_INTERNALS__ = {};
    mocks.invoke.mockReset(); resetAppUpdateForTests();
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; delete (window as any).__TAURI_INTERNALS__; });

  it("checks, shows what is new, and installs only when asked", async () => {
    answer({ update_check: () => NEW, update_install: () => undefined });
    await render();
    expect(calls("update_check")).toBe(0);
    await act(async () => button().click());
    expect(said()).toContain("1.3.0"); expect(container.textContent).toContain("Daha hızlı açılış");
    expect(calls("update_install")).toBe(0);
    await act(async () => button().click());
    expect(calls("update_install")).toBe(1);
  });

  it("shows how much has been downloaded, and offers the same update again after a failure", async () => {
    let fail!: (reason: string) => void; let channel: any;
    answer({ update_check: () => NEW, update_install: ({ onProgress }) => { channel = onProgress; return new Promise((_, reject) => { fail = reject; }); } });
    await render(); await act(async () => { await checkAppUpdate(); });
    await act(async () => { void installAppUpdate(); });
    await act(async () => channel.onmessage({ received: 42, total: 100 }));
    expect(said()).toContain("%42"); expect(button().disabled).toBe(true);
    await act(async () => fail("Güncelleme zaten kuruluyor"));
    expect(said()).toBe("Güncelleme zaten kuruluyor"); expect(button().textContent).toBe("Kur ve yeniden aç");
  });

  it("looks again after a channel change, and drops the answer of the old channel", async () => {
    let old!: (value: unknown) => void; let first = true;
    answer({
      update_check: () => { if (!first) return null; first = false; return new Promise((resolve) => { old = resolve; }); },
      update_set_channel: ({ channel }) => status({ channel }),
    });
    await render(); await act(async () => { void checkAppUpdate(); });
    await act(async () => { await setAppUpdateChannel("beta"); });
    await act(async () => old(NEW));
    expect(readAppUpdate()).toMatchObject({ status: { channel: "beta" }, phase: { kind: "current" } });
  });

  it("does not show a failure of the look it took by itself", async () => {
    answer({ update_check: () => { throw "Güncelleme bilgisi alınamadı"; } });
    await checkAppUpdate({ quiet: true });
    expect(readAppUpdate().phase.kind).toBe("idle");
    await checkAppUpdate();
    expect(readAppUpdate().phase.kind).toBe("failed");
  });

  it("a copy built from the source never looks and offers no button", async () => {
    answer({ update_status: () => status({ supported: false }) });
    await render(); await act(async () => { await checkAppUpdate(); });
    expect(calls("update_check")).toBe(0);
    expect(container.querySelector("button")).toBeNull();
    expect(container.querySelector("select")!.disabled).toBe(true);
  });
});
