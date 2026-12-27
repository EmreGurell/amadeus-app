import { describe, expect, it } from "vitest";
import { approvalWaitingLabel } from "@/lib/subagent-status";

const agents = [{ id: "coder", name: "Coder" }, { id: "reviewer", name: "Reviewer" }];

describe("approvalWaitingLabel", () => {
  it("returns null when nobody waits", () => {
    expect(approvalWaitingLabel([{ agent_id: "coder", awaiting_approval: false }], agents)).toBeNull();
  });

  it("names the waiting agent instead of a fixed role", () => {
    expect(approvalWaitingLabel([
      { agent_id: "reviewer", awaiting_approval: false },
      { agent_id: "coder", awaiting_approval: true },
    ], agents)).toBe("Coder onay bekliyor");
  });

  it("falls back to the agent id and counts several waiting agents", () => {
    expect(approvalWaitingLabel([{ agent_id: "ghost", awaiting_approval: true }], agents)).toBe("ghost onay bekliyor");
    expect(approvalWaitingLabel([
      { agent_id: "coder", awaiting_approval: true },
      { agent_id: "reviewer", awaiting_approval: true },
    ], agents)).toBe("2 yardımcı bot onay bekliyor");
  });
});
