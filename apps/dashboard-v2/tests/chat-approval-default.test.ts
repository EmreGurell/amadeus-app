import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { defaultChatApprovalMode } from "@/lib/chat-approval-default";

describe("the approval mode a chat starts with", () => {
  it("a branch starts in its parent's mode, not in the agent's default", () => {
    expect(defaultChatApprovalMode({ branch: true, parent: "full_auto", agent: "ask" })).toBe("full_auto");
    expect(defaultChatApprovalMode({ branch: true, parent: "auto_risky" })).toBe("auto_risky");
    expect(defaultChatApprovalMode({ branch: true, parent: "ask", agent: "full_auto" })).toBe("ask");
  });

  it("a branch whose parent saved no mode falls back as a new chat does", () => {
    expect(defaultChatApprovalMode({ branch: true, parent: null, agent: "auto_risky" })).toBe("auto_risky");
    expect(defaultChatApprovalMode({ branch: true, parent: undefined })).toBe("ask");
  });

  it("a chat that is not a branch never takes the mode of the chat it was opened from", () => {
    // A chat continued from an accepted task result names that task chat as its parent, but is a new conversation.
    expect(defaultChatApprovalMode({ branch: false, parent: "full_auto", agent: "ask" })).toBe("ask");
    expect(defaultChatApprovalMode({ branch: false, parent: "full_auto" })).toBe("ask");
  });

  it("keeps the order: carried composer, the chat's own mode, the parent, a quick chat's seed, the agent", () => {
    const all = { transferred: "ask", saved: "auto_risky", branch: true, parent: "full_auto", quickChat: "full_auto",
      agent: "full_auto" } as const;
    expect(defaultChatApprovalMode(all)).toBe("ask");
    expect(defaultChatApprovalMode({ ...all, transferred: undefined })).toBe("auto_risky");
    expect(defaultChatApprovalMode({ ...all, transferred: undefined, saved: null, quickChat: "ask", agent: "ask" }))
      .toBe("full_auto");
    expect(defaultChatApprovalMode({ branch: false, quickChat: "auto_risky", agent: "full_auto" })).toBe("auto_risky");
    expect(defaultChatApprovalMode({ branch: false, agent: "full_auto" })).toBe("full_auto");
    expect(defaultChatApprovalMode({ branch: false })).toBe("ask");
  });

  it("the chat screen feeds the branch's parent and leaves a task result draft out", () => {
    const source = readFileSync(resolve(__dirname, "../src/components/app/chat-screen.tsx"), "utf8");
    expect(source).toContain("branch: Boolean(fork && !fork.resultDraft), parent: forkParent?.approval_mode,");
  });
});
