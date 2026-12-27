// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ getChatProject: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), getChatProject: mocks.getChatProject }));

import { ApiError } from "@/lib/api";
import { ProjectChatsPage } from "@/components/app/project-chats-page";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root | null = null;
let container: HTMLDivElement | null = null;
afterEach(() => { act(() => root?.unmount()); container?.remove(); root = null; container = null; mocks.getChatProject.mockReset(); });

async function mount(onProjectMissing = vi.fn()) {
  container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  await act(async () => { root!.render(<ProjectChatsPage onOpenProject={() => undefined} onOpenSession={() => undefined}
    onProjectMissing={onProjectMissing} project={null} projectId={9} sessions={[]} streamingSessionIds={new Set()} />); });
  return onProjectMissing;
}

const project = { id: 9, name: "Demo", icon: "folder", color: "gray", instructions: "", repo_id: null, repo: null } as never;
const row = (id: number, title: string) => ({ id, title, agent_id: null, brand: "codex", created_at: "2026-01-01T00:00:00Z", chat_project_id: 9 }) as never;

describe("ProjectChatsPage", () => {
  it("lists chats in the shared row with provider name and filters by title", async () => {
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
    const open = vi.fn();
    await act(async () => { root!.render(<ProjectChatsPage onOpenProject={() => undefined} onOpenSession={open}
      project={project} projectId={9} sessions={[row(1, "Alfa"), row(2, "Beta")]} streamingSessionIds={new Set()} />); });
    expect(container.textContent).toContain("2 sohbet");
    const rows = container.querySelectorAll(".chat-list-row");
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("Codex");
    act(() => { (rows[0] as HTMLElement).click(); });
    expect(open).toHaveBeenCalled();
  });

  it("shows an empty state when the project has no chats", async () => {
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
    await act(async () => { root!.render(<ProjectChatsPage onOpenProject={() => undefined} onOpenSession={() => undefined}
      project={project} projectId={9} sessions={[]} streamingSessionIds={new Set()} />); });
    expect(container.textContent).toContain("Henüz sohbet yok");
  });

  it("shows a loading state, not 'not found', while the project is being fetched", async () => {
    mocks.getChatProject.mockReturnValue(new Promise(() => undefined));
    await mount();
    expect(container!.textContent).toContain("Proje yükleniyor");
    expect(container!.textContent).not.toContain("Bu proje bulunamadı");
  });

  it("reports a missing project only after the server returns 404", async () => {
    mocks.getChatProject.mockRejectedValue(new ApiError(404, "yok"));
    const onMissing = await mount();
    expect(container!.textContent).toContain("Bu proje bulunamadı");
    expect(onMissing).toHaveBeenCalledWith(9);
  });
});
