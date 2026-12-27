/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AttentionDialog } from "@/components/app/attention-dialog";
import type { ChatSession } from "@/lib/api";
import type { SourceState } from "@/lib/attention-items";

const data = vi.hoisted(() => ({ value: {} as Record<string, unknown> }));
vi.mock("@/hooks/use-attention-data", () => ({ useAttentionData: () => data.value }));

let root: Root | undefined;
const ready = <T,>(value: T): SourceState<T> => ({ kind: "ready", value });
const sessions = [{ id: 1, title: "Alfa" }, { id: 2, title: "Beta" }] as ChatSession[];

async function mount(props: { streaming?: number[]; onNavigate?: (route: unknown) => void } = {}) {
  const container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  const onNavigate = props.onNavigate ?? vi.fn();
  await act(async () => {
    root!.render(<AttentionDialog activeSessionId={null} onNavigate={onNavigate} onOpenChange={vi.fn()} open
      sessions={sessions} streamingSessionIds={new Set(props.streaming ?? [])} />);
  });
  return onNavigate;
}

describe("attention dialog", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    data.value = { rules: ready([]), runSummary: ready({ days: [], rules: {} }), memoryProposals: ready([]), remoteApprovals: ready({ turns: [], unreachable: [], pending: [] }) };
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("always says what it covers", async () => {
    await mount();
    expect(document.body.textContent).toContain("son çalışması başarısız otomasyonlar");
  });

  it("does not claim everything is fine when nothing is pending", async () => {
    await mount();
    expect(document.querySelector('[role="status"]')!.textContent).toBe("Bekleyen bir şey yok.");
    expect(document.body.textContent).not.toMatch(/yolunda|hiçbir sorun/i);
  });

  it("lists running chats and opens the chosen one", async () => {
    const onNavigate = await mount({ streaming: [2] });
    const row = [...document.querySelectorAll("li button")].find((node) => node.textContent?.startsWith("Beta"))!;
    expect(row.textContent).toContain("Yanıt yazılıyor");
    await act(async () => { (row as HTMLButtonElement).click(); });
    expect(onNavigate).toHaveBeenCalledWith({ page: "chat", sessionId: 2 });
  });

  it("warns when a source could not be read, and still lists the rest", async () => {
    data.value = { ...data.value, memoryProposals: { kind: "error" } };
    await mount({ streaming: [1] });
    const notice = [...document.querySelectorAll('[role="status"]')].find((node) => node.textContent?.includes("okunamadı"))!;
    expect(notice.textContent).toBe("Hafıza önerileri okunamadı; liste eksik olabilir.");
    expect(document.body.textContent).toContain("Alfa");
    expect(document.body.textContent).not.toContain("Bekleyen bir şey yok");
  });

  it("says loading rather than empty while sources load", async () => {
    data.value = { ...data.value, rules: { kind: "loading" } };
    await mount();
    expect(document.querySelector('[role="status"]')!.textContent).toBe("Yükleniyor…");
  });

  it("shows automation and memory items under their groups", async () => {
    data.value = {
      rules: ready([{ id: 5, name: "Sabah özeti", enabled: true }]),
      runSummary: ready({ days: [], rules: { 5: { last_run: { id: 1, fired_at: "2026-10-26T10:00:00Z", origin: "schedule", outcome: "error", task_id: 1,
        task_status: "error", task_review_pending: false, classification: "failure" } } } }),
      memoryProposals: ready([{}]),
      remoteApprovals: ready({ turns: [{ target: "srv", targetName: "Ofis", turnId: "t", sessionId: "s", cliSessionId: "", brand: "claude", count: 2 }], unreachable: [], pending: [] }),
    };
    const onNavigate = await mount();
    expect(document.querySelector('section[aria-label="Hata"]')!.textContent).toContain("Sabah özeti");
    expect(document.querySelector('section[aria-label="İzin bekliyor"]')!.textContent).toContain("2 izin bekliyor · başka cihaz");
    expect(document.querySelector('section[aria-label="İnceleme bekliyor"]')!.textContent).toContain("1 hafıza önerisi");
    const memory = [...document.querySelectorAll("li button")].find((node) => node.textContent?.includes("hafıza"))!;
    await act(async () => { (memory as HTMLButtonElement).click(); });
    expect(onNavigate).toHaveBeenCalledWith({ page: "customize", tab: "memory" });
  });
});
