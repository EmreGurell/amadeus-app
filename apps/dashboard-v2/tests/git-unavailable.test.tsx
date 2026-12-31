import { act } from "react";
import { createRoot } from "react-dom/client";

const mocks = vi.hoisted(() => ({ request: vi.fn() }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJsonWithTimeout: mocks.request }));

import { ApiError } from "@/lib/api";
import { useGitStatus } from "@/hooks/use-git-status";

it("tells a folder without git apart from a failure", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  let state: ReturnType<typeof useGitStatus>;
  function Probe({ dir }: { dir: string }) { state = useGitStatus(dir, false); return null; }
  const root = createRoot(document.createElement("div"));
  for (const [dir, error, unavailable, failure] of [
    ["/a", new ApiError(422, JSON.stringify({ error: "exit status 128", code: "not_a_repository" })), "Bu klasör git ile izlenmiyor.", null],
    ["/b", new ApiError(422, JSON.stringify({ error: "x", code: "git_missing" })), "Git kurulu değil. Değişiklikleri burada görmek için git-scm.com adresinden kur.", null],
    ["/c", new ApiError(500, JSON.stringify({ error: "bozuk" })), null, "bozuk"],
  ] as const) {
    mocks.request.mockRejectedValue(error);
    await act(async () => { root.render(<Probe dir={dir} />); });
    expect(state!.unavailable).toBe(unavailable);
    expect(state!.error).toBe(failure);
  }
  await act(async () => { root.unmount(); });
});
