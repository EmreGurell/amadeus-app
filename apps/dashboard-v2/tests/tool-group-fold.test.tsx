/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

const command = (id: string, extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id, kind: "tool", tool: "Bash", input: { command: `echo ${id}` }, output: id, completed: true, code: "0", ...extra,
});
const read = (id: string, extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id, kind: "tool", tool: "Read", input: { file_path: `/tmp/${id}` }, output: "ok", completed: true, ...extra,
});

function render(items: TranscriptItem[], working: boolean) {
  return act(async () => {
    root!.render(<AssistantTurn turn={{ items }} assistant={{ label: "" }} sending={working} latest={working}
      canRetry={false} approvalPending={[]} decideApproval={vi.fn()} />);
  });
}
const toggle = () => container.querySelector<HTMLButtonElement>("button[aria-expanded][aria-controls]")!;

describe("tool group folding", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("folds finished commands into one summary line that opens on click", async () => {
    await render([command("a"), command("b"), command("c")], false);
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(toggle().textContent).toContain("3 komut çalıştırıldı");
    expect(container.textContent).not.toContain("echo a");
    await act(async () => { toggle().click(); });
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("Komut çalıştır");
    // Without a description the chip names the command; the expanded command and output stay closed.
    expect(container.textContent).toContain("echo a");
    expect(container.querySelector('[aria-label="Komut"]')).toBeNull();
    const row = [...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Komut çalıştır"))!;
    await act(async () => { row.click(); });
    expect(container.querySelector('[aria-label="Komut"]')?.textContent).toBe("echo a");
  });

  it("stays open while a call runs and folds by itself once everything finished", async () => {
    await render([command("a"), command("b", { completed: false, output: undefined, code: undefined })], true);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("Çalışıyor");
    expect(container.querySelector('[aria-label="Komut"]')).toBeNull();
    await render([command("a"), command("b")], true);
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(toggle().textContent).toContain("2 komut çalıştırıldı");
  });

  it("does not fold when a call failed and counts the failure in the summary", async () => {
    await render([command("a"), command("b", { code: "2", isError: true })], false);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(toggle().textContent).toContain("1 hata");
  });

  it("treats exec_command as a command, including exit status and cmd details", async () => {
    await render([
      command("a", { tool: "exec_command", input: { cmd: "echo one" } }),
      command("b", { tool: "exec_command", input: { cmd: "exit 2" }, code: "2" }),
    ], false);
    expect(toggle().textContent).toContain("2 komut · 1 hata");
    expect(container.textContent).toContain("çıkış kodu 2");
    expect(container.querySelector('[aria-label="Komut"]')?.textContent).toBe("exit 2");
    // The tool's own name is no longer drawn as a block above the command.
    expect(container.textContent).not.toContain("exec_command");
  });

  it("counts a non-zero exit code as a failure even without an error flag", async () => {
    await render([command("a"), command("b", { code: "2" })], false);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(toggle().textContent).toContain("1 hata");
  });

  it("respects a reader who closed the group while it was running", async () => {
    await render([command("a"), command("b", { completed: false, output: undefined, code: undefined })], true);
    await act(async () => { toggle().click(); });
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    await render([command("a"), command("b")], false);
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
  });

  it("groups commands with other tool calls under a generic name", async () => {
    await render([command("a"), read("r")], false);
    expect(toggle().textContent).toContain("2 araç tamamlandı");
  });

  it("leaves a single command as its own row", async () => {
    await render([command("a")], false);
    expect(container.querySelector("button[aria-expanded][aria-controls]")).toBeNull();
    expect(container.textContent).toContain("Komut çalıştır");
    expect(container.textContent).toContain("echo a");
    expect(container.querySelector('[aria-label="Komut"]')).toBeNull();
  });

  it("animates only the current activity, not an older group in an active turn", async () => {
    const pending = command("b", { completed: false, output: undefined, code: undefined });
    await render([command("a"), pending], true);
    expect(container.querySelectorAll('[class*="animate-pulse"]').length).toBeGreaterThan(0);
    await render([command("a"), pending, { id: "text", kind: "text", text: "Next step" }], true);
    expect(container.querySelectorAll('[class*="animate-pulse"]')).toHaveLength(0);
  });

  it("keeps the group open while thinking follows completed tools", async () => {
    await render([command("a"), command("b"), { id: "thought", kind: "thinking", text: "Considering" }], true);
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(container.textContent).toContain("Düşünüyor…");
  });

  it("keeps thinking between commands in one chronological activity group", async () => {
    await render([command("a"), { id: "thinking", kind: "thinking", text: "A reason" }, command("b")], false);
    expect(toggle().textContent).toContain("2 komut çalıştırıldı");
    await act(async () => { toggle().click(); });
    const text = container.textContent ?? "";
    expect(text).toContain("Düşünme tamamlandı");
    expect(text.indexOf("Düşünme tamamlandı")).toBeGreaterThan(text.indexOf("Komut çalıştır"));
    expect(text.lastIndexOf("Komut çalıştır")).toBeGreaterThan(text.indexOf("Düşünme tamamlandı"));
  });
});
