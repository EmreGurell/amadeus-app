import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useProjectRunController } from "@/components/app/project-run-controller";
import { projectRunKey } from "@/lib/project-run";

const project = { id: 9, name: "Example", repo: { id: 42, repo_path: "/workspace/app" } };
let root: Root;
let container: HTMLDivElement;
const reveal = vi.fn();
function Harness({ target = "local" }: { target?: string }) {
  const runner = useProjectRunController({ onRevealTerminal: reveal });
  return <><button onClick={() => runner.requestRun(project, target)}>Run</button>
    <button onClick={() => runner.requestConfigure(project, target)}>Configure</button><output>{runner.projectRunRequest?.command}</output>{runner.dialog}</>;
}
async function click(text: string) {
  await act(async () => Array.from(document.querySelectorAll("button")).find((button) => button.textContent === text)!.click());
}
beforeEach(async () => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear(); reveal.mockReset();
  container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  await act(async () => root.render(<Harness />));
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); vi.restoreAllMocks(); });

describe("project run setup", () => {
  it("asks for a user command, saves it and only then requests a run", async () => {
    await click("Run");
    expect(reveal).not.toHaveBeenCalled();
    const input = document.querySelector<HTMLInputElement>('input[placeholder="npm run dev"]')!;
    expect(input).not.toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "npm run serve");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click("Kaydet ve çalıştır");
    expect(localStorage.getItem(projectRunKey(42))).toBe("npm run serve");
    expect(container.querySelector("output")?.textContent).toBe("npm run serve");
    expect(reveal).toHaveBeenCalledOnce();
  });
  it("opens the saved command for editing without starting it", async () => {
    localStorage.setItem(projectRunKey(42), "npm run old");
    await click("Configure");
    expect(reveal).not.toHaveBeenCalled();
    expect(document.querySelector<HTMLInputElement>('input[placeholder="npm run dev"]')?.value).toBe("npm run old");
    expect(container.querySelector("output")?.textContent).toBe("");
  });
  it("runs an explicitly saved command on play without reading repository scripts", async () => {
    localStorage.setItem(projectRunKey(42), "npm run serve");
    await click("Run");
    expect(container.querySelector("output")?.textContent).toBe("npm run serve");
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(reveal).toHaveBeenCalledOnce();
  });
  it("rejects remote targets even if a local command is configured", async () => {
    localStorage.setItem(projectRunKey(42), "npm run serve");
    await act(async () => root.render(<Harness target="remote" />));
    await click("Run");
    expect(reveal).not.toHaveBeenCalled();
    expect(container.querySelector("output")?.textContent).toBe("");
    expect(document.body.textContent).toContain("Uzak projeler");
  });
});
