import { describe, expect, it } from "vitest";
import { isRoomPostTool } from "@/hooks/use-subagent-events";

// H1.2: post_to_room became SendMessage. Old room logs keep the old name.
describe("room post tool name", () => {
  it.each(["post_to_room", "mcp__amadeus__post_to_room", "SendMessage", "mcp__amadeus__SendMessage"])("%s is a room post", (tool) => {
    expect(isRoomPostTool(tool)).toBe(true);
  });

  it.each(["Bash", "Read", "mcp__slack__SendMessage", "send_message"])("%s is not", (tool) => {
    expect(isRoomPostTool(tool)).toBe(false);
  });
});
