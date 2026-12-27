import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { DiagnosticsSettings } from "@/components/app/settings-diagnostics";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

describe("Tanı paketi", () => {
  let root: Root;
  let container: HTMLDivElement;
  const button = () => container.querySelector("button")!;

  beforeEach(async () => {
    mocks.invoke.mockReset();
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    await act(async () => { root.render(<DiagnosticsSettings />); });
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("makes nothing until pressed, locks while working and names the file", async () => {
    expect(mocks.invoke).not.toHaveBeenCalled();
    let finish: (name: string) => void = () => {};
    mocks.invoke.mockReturnValue(new Promise<string>((resolve) => { finish = resolve; }));
    await act(async () => { button().click(); });
    expect(button().disabled).toBe(true);
    await act(async () => { finish("amadeus-tani-1.txt"); });
    expect(mocks.invoke.mock.calls).toEqual([["diagnostics_export"]]);
    expect(container.querySelector('[role="status"]')?.textContent).toContain("amadeus-tani-1.txt");
    expect(button().disabled).toBe(false);
  });

  it("shows the plain reason when it fails", async () => {
    mocks.invoke.mockRejectedValue("amadeus komutu bu bilgisayarda yok");
    await act(async () => { button().click(); });
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("amadeus komutu bu bilgisayarda yok");
  });
});
