/** @vitest-environment jsdom */
import { beforeEach, describe, expect, it, vi } from "vitest";
import { invoke } from "@tauri-apps/api/core";
import { createAvatarBackfill } from "@/lib/avatar-backfill";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@/lib/avatar-render", () => ({
  renderAvatarUpload: vi.fn(async () => ({ image: { mime: "image/png", base64: "UE5H" }, source: null })),
}));

const invokeMock = vi.mocked(invoke);
const stored: Record<string, unknown> = {
  coder: { kind: "character", definition: {} },
  qa: { kind: "image", dataUrl: "data:image/png;base64,AAAA" },
  reviewer: { kind: "character", definition: {} },
};

function puts(): string[] {
  return invokeMock.mock.calls
    .filter(([command, args]) => command === "api_request" && (args as { method: string }).method === "PUT")
    .map(([, args]) => (args as { path: string }).path);
}

beforeEach(() => {
  invokeMock.mockReset();
  invokeMock.mockImplementation(async (command, args) => {
    if (command === "agent_avatar") return stored[(args as { agentId: string }).agentId] ?? null;
    if (command === "api_request") return { status: 200, body: JSON.stringify({ rev: "0123456789abcdef", updated_at: "2026-11-09T00:00:00Z" }) };
    throw new Error(`unexpected ${command}`);
  });
});

describe("avatar backfill", () => {
  it("uploads only agents the backend has no avatar for and that have one locally", async () => {
    const backfill = createAvatarBackfill();

    await backfill([
      { id: "coder", avatar_rev: null },
      { id: "reviewer", avatar_rev: "fedcba9876543210" },
      { id: "devops", avatar_rev: null },
      { id: "qa", avatar_rev: null },
      { id: "legacy" },
    ]);

    expect(puts().sort()).toEqual(["/agents/coder/avatar", "/agents/qa/avatar"]);
    const asked = invokeMock.mock.calls.filter(([command]) => command === "agent_avatar").map(([, args]) => (args as { agentId: string }).agentId);
    expect(asked.sort()).toEqual(["coder", "devops", "qa"]);
    const body = invokeMock.mock.calls.find(([command]) => command === "api_request")?.[1] as { body: unknown };
    expect(body.body).toEqual({ image: { mime: "image/png", base64: "UE5H" }, source: null });
  });

  it("does nothing on a second run", async () => {
    const backfill = createAvatarBackfill();
    await backfill([{ id: "coder", avatar_rev: null }]);
    invokeMock.mockClear();

    await backfill([{ id: "coder", avatar_rev: null }, { id: "qa", avatar_rev: null }]);

    expect(invokeMock).not.toHaveBeenCalled();
  });

  it("keeps going and only warns when one upload fails", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    invokeMock.mockImplementation(async (command, args) => {
      if (command === "agent_avatar") return stored[(args as { agentId: string }).agentId] ?? null;
      if ((args as { path: string }).path === "/agents/coder/avatar") return { status: 500, body: "nope" };
      return { status: 200, body: "{}" };
    });

    await expect(createAvatarBackfill()([{ id: "coder", avatar_rev: null }, { id: "qa", avatar_rev: null }])).resolves.toBeUndefined();

    expect(puts().sort()).toEqual(["/agents/coder/avatar", "/agents/qa/avatar"]);
    expect(warn).toHaveBeenCalledTimes(1);
    warn.mockRestore();
  });

  it("runs at most two uploads at a time", async () => {
    let active = 0;
    let peak = 0;
    invokeMock.mockImplementation(async (command) => {
      if (command === "agent_avatar") return { kind: "character", definition: {} };
      active += 1;
      peak = Math.max(peak, active);
      await new Promise((resolve) => setTimeout(resolve, 5));
      active -= 1;
      return { status: 200, body: "{}" };
    });

    await createAvatarBackfill()(["a", "b", "c", "d", "e"].map((id) => ({ id, avatar_rev: null })));

    expect(puts()).toHaveLength(5);
    expect(peak).toBe(2);
  });
});
