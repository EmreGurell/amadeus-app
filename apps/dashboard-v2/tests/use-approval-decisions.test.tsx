/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useApprovalDecisions } from "@/hooks/use-approval-decisions";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));

vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  ApiError: class ApiError extends Error {
    status: number;
    constructor(status: number, message = "api error") {
      super(message);
      this.status = status;
    }
  },
}));

type Api = ReturnType<typeof useApprovalDecisions>;

let root: Root | undefined;
let api: Api;
let onSettled: ReturnType<typeof vi.fn>;

function Probe() {
  api = useApprovalDecisions(onSettled);
  return null;
}

async function mount() {
  const container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(<Probe />); });
}

describe("useApprovalDecisions", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    mocks.apiJson.mockReset();
    onSettled = vi.fn();
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
  });

  it("posts the decision, records it and tells the caller", async () => {
    mocks.apiJson.mockResolvedValue(undefined);
    await mount();

    await act(async () => { await api.decide("ap-1", "once"); });

    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "POST", "/v1/harness/approvals/ap-1", { decision: "once" });
    expect(api.decisions["ap-1"]).toBe("once");
    expect(api.pending).toEqual([]);
    expect(onSettled).toHaveBeenCalledTimes(1);
  });

  it("treats a 404 as an approval that is already gone", async () => {
    const { ApiError } = await import("@/lib/api");
    mocks.apiJson.mockRejectedValue(new (ApiError as unknown as new (status: number) => Error)(404));
    await mount();

    await act(async () => { await api.decide("ap-2", "always"); });

    expect(api.decisions["ap-2"]).toBe("canceled");
    expect(api.errors["ap-2"]).toBeUndefined();
    expect(onSettled).toHaveBeenCalledTimes(1);
  });

  it("keeps the card actionable and shows the message on other failures", async () => {
    mocks.apiJson.mockRejectedValue(new Error("gateway kapalı"));
    await mount();

    await act(async () => { await api.decide("ap-3", "deny"); });

    expect(api.errors["ap-3"]).toBe("gateway kapalı");
    expect(api.decisions["ap-3"]).toBeUndefined();
    expect(api.pending).toEqual([]);
    expect(onSettled).not.toHaveBeenCalled();
  });

  it("ignores a second click while the first answer is in flight", async () => {
    let release: () => void = () => {};
    mocks.apiJson.mockImplementation(() => new Promise<void>((resolve) => { release = resolve; }));
    await mount();

    let first: Promise<void> = Promise.resolve();
    await act(async () => {
      first = api.decide("ap-4", "once");
      await api.decide("ap-4", "once");
    });
    expect(mocks.apiJson).toHaveBeenCalledTimes(1);
    expect(api.pending).toEqual(["ap-4"]);

    await act(async () => { release(); await first; });
    expect(api.pending).toEqual([]);
  });
});
