/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApprovalCard } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

const approval = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "i1", kind: "approval", approvalId: "ap-1", risk: "exec", summary: "git status", ...extra,
});

async function mount(item: TranscriptItem, decide = vi.fn(), pending = false) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(<ApprovalCard item={item} pending={pending} decide={decide} />); });
  return decide;
}

const labels = () => [...container.querySelectorAll("button")].map((button) => button.textContent);
const click = async (label: string) => {
  const button = [...container.querySelectorAll("button")].find((candidate) => candidate.textContent === label);
  await act(async () => { button!.click(); });
};

describe("ApprovalCard choices", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("offers deny, always and once-only when the permission can be widened", async () => {
    const decide = await mount(approval({ onceOnly: false }));

    expect(labels()).toEqual(["Reddet", "Her zaman izin ver", "Sadece bu seferlik"]);
    await click("Her zaman izin ver");
    expect(decide).toHaveBeenCalledWith("ap-1", "always");
    await click("Sadece bu seferlik");
    expect(decide).toHaveBeenCalledWith("ap-1", "once");
    await click("Reddet");
    expect(decide).toHaveBeenCalledWith("ap-1", "deny");
  });

  it("does not offer always for a call that can only be approved once", async () => {
    await mount(approval({ onceOnly: true }));

    expect(labels()).toEqual(["Reddet", "Sadece bu seferlik"]);
    expect(container.textContent).toContain("Bu komut yalnız tek seferlik onaylanabilir.");
  });

  it("asks about a mail in plain words, without a standing permission", async () => {
    const decide = await mount(approval({ onceOnly: false, risk: "write", summary: "stdio.gmail_send_reply", signatures: ["mcp_exact:aa"],
      tool: `ext_${"0a".repeat(12)}_gmail_send_reply`, input: { message_id: "m1", to: "a@b.example", body: "Yarın uyar." } }));

    expect(container.textContent).toContain("Bu yanıt gönderilsin mi?");
    expect(container.textContent).toContain("Kime: a@b.example");
    expect(container.textContent).toContain("Yarın uyar.");
    expect(container.textContent).not.toMatch(/stdio|mcp_exact|Dosya yazmak/);
    expect(labels()).toEqual(["Ayrıntılar", "Reddet", "Onayla"]);
    await click("Onayla");
    expect(decide).toHaveBeenCalledWith("ap-1", "once");
  });

  it("never offers the old session scope", async () => {
    await mount(approval({ onceOnly: false }));

    expect(container.textContent).not.toContain("Bu oturum için");
  });

  it("keeps all choices disabled while a decision is pending", async () => {
    await mount(approval({ onceOnly: false }), vi.fn(), true);

    expect([...container.querySelectorAll("button")].map((button) => button.disabled)).toEqual([true, true, true]);
  });

  it("shows the command once and keeps a distinct summary as its description", async () => {
    await mount(approval({ input: { command: "git status" }, summary: "Depo durumunu denetle." }));

    expect(container.textContent).toContain("git status");
    expect(container.textContent).toContain("Depo durumunu denetle.");
    expect(container.textContent).not.toContain("command:");
  });

  it("keeps full input collapsed until requested and preserves multiline write content", async () => {
    await mount(approval({
      tool: "write_file",
      risk: "write",
      summary: "src/main.ts",
      input: { file_path: "src/main.ts", content: "first line\nsecond line" },
    }));

    const disclosure = container.querySelector<HTMLButtonElement>('button[aria-expanded]');
    expect(disclosure?.textContent).toBe("Ayrıntılar");
    expect(disclosure?.getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelector("pre")).toBeNull();

    await click("Ayrıntılar");

    expect(container.querySelector('button[aria-expanded="true"]')).not.toBeNull();
    const input = container.querySelector("pre");
    expect(input?.textContent).toContain('"content": "first line\nsecond line"');
    expect(input?.textContent).not.toContain(String.raw`first line\nsecond line`);
    expect(input?.className).toContain("max-h-80");
    expect(input?.className).toContain("border-l");
    expect(input?.className).toContain("font-mono");
  });

  it("does not show the input disclosure when there is no input", async () => {
    await mount(approval({ input: undefined }));

    expect(labels()).not.toContain("Ayrıntılar");
    expect(container.querySelector("button[aria-expanded]")).toBeNull();
  });

  it("shows every persistent permission signature beside the always choice", async () => {
    const signatures = ["write_file:/repo/src/*", "edit_file:/repo/src/*"];
    await mount(approval({ onceOnly: false, signatures }));

    expect(container.textContent).toContain(`Her zaman izin ver şunu kapsar: ${signatures.join(", ")}`);
    const scope = [...container.querySelectorAll("p")]
      .find((paragraph) => paragraph.textContent?.startsWith("Her zaman izin ver şunu kapsar:"));
    expect(scope?.className).toContain("wrap-anywhere");
    expect(scope?.className).toContain("text-text-dim");
  });

  it.each([undefined, true])("hides persistent permission signatures when onceOnly is %s", async (onceOnly) => {
    await mount(approval({ onceOnly, signatures: ["write_file:/repo/src/*"] }));

    expect(container.textContent).not.toContain("Her zaman izin ver şunu kapsar:");
  });

  it("does not show a persistent scope row when the signature list is empty", async () => {
    await mount(approval({ onceOnly: false, signatures: [] }));

    expect(container.textContent).not.toContain("Her zaman izin ver şunu kapsar:");
  });

  it("renders the accepted decision as a single summary row", async () => {
    await mount(approval({ decision: "once", summary: "git push origin feature" }));

    expect(container.textContent).toContain("git push origin feature");
    expect(container.textContent).toContain("izin verildi · bu seferlik");
    expect(container.querySelectorAll("button")).toHaveLength(0);
    expect(container.querySelector("[data-slot=alert]")?.className).toContain("bg-transparent");
  });

  it("renders an always decision and a denied decision using their stored state", async () => {
    await mount(approval({ decision: "always", summary: "write_file · src/app.ts" }));
    expect(container.textContent).toContain("izin verildi · her zaman");
    await act(async () => { root?.unmount(); });
    root = createRoot(container);
    await act(async () => {
      root!.render(<ApprovalCard item={approval({ decision: "deny", summary: "rm -rf build" })} pending={false} decide={vi.fn()} />);
    });
    expect(container.textContent).toContain("rm -rf build");
    expect(container.textContent).toContain("reddedildi");
    expect(container.textContent).not.toContain("izin verildi");
  });
});

 describe("filesystem access approval", () => {
  afterEach(async () => { await act(async () => { root?.unmount(); }); root = undefined; document.body.innerHTML = ""; });
  it.each([ ["r", "okuma erişimi"], ["rw", "okuma ve yazma erişimi"] ])("renders %s access with the full derived root", async (mode, access) => {
    const path = "/allowed/projects/other-repo";
    await mount(approval({ tool: "fs_access", risk: mode === "r" ? "fs_read" : "write", onceOnly: false, summary: `${path} klasörüne ${access}`, signatures: [`fsroot:${mode}:${path}`], input: { path: "/original/target.txt" } }));
    expect(container.textContent).toContain("Klasör erişimi");
    expect(container.textContent).toContain(path);
    expect(container.textContent).toContain(access);
    expect(container.textContent).not.toContain("/original/target.txt");
    expect(container.textContent).not.toContain("fsroot:");
    expect(labels()).toEqual(["Ayrıntılar", "Reddet", "Her zaman izin ver", "Sadece bu seferlik"]);
  });
 });

it("shows a settled automatic approval without decision buttons", async () => {
  await mount(approval({ decision: "auto", summary: "git status" }));
  expect(container.textContent).toContain("otomatik onaylandı");
  expect(container.querySelectorAll("button")).toHaveLength(0);
  expect(container.querySelector(".text-success")).not.toBeNull();
  await act(async () => { root?.unmount(); });
  root = undefined;
  container.remove();
});
