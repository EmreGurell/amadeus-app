vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(), Channel: class {} }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => undefined) }));
import { attachmentCapabilitiesPath } from "@/lib/attachment-api";

const agent = { id: "router", name: "Router", brand: "openrouter", engine: "native", disabled: false };

// H3.6b: the path is the answer's key, so a native agent's model is in it; without one it is what it was.
it("puts an agent target's model in the question, and leaves every other question as it was", () => {
  expect(attachmentCapabilitiesPath({ kind: "agent", agent })).toBe("/v1/chat/attachment-capabilities?agent_id=router");
  expect(attachmentCapabilitiesPath({ kind: "agent", agent }, null, "vendor/a"))
    .toBe("/v1/chat/attachment-capabilities?agent_id=router&model=vendor%2Fa");
  expect(attachmentCapabilitiesPath({ kind: "agent", agent }, null, "vendor/b"))
    .not.toBe(attachmentCapabilitiesPath({ kind: "agent", agent }, null, "vendor/a"));
  expect(attachmentCapabilitiesPath(null, "row-agent", "m")).toBe("/v1/chat/attachment-capabilities?agent_id=row-agent&model=m");
  expect(attachmentCapabilitiesPath(null, "row-agent")).toBe("/v1/chat/attachment-capabilities?agent_id=row-agent");
  expect(attachmentCapabilitiesPath({ kind: "brand", brand: "codex", accountId: "c1", model: "gpt" }, null, "ignored"))
    .toBe("/v1/chat/attachment-capabilities?brand=codex&account_id=c1&model=gpt");
  expect(attachmentCapabilitiesPath(null)).toBeNull();
});
