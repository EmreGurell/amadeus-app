import { describe, expect, it } from "vitest";
import { roomResultMarkdown } from "@/lib/room-result-message";

describe("room result message", () => {
  it("puts the JSON in a code block", () => {
    expect(roomResultMarkdown('Sonuç verildi\n{"a":1}')).toBe('Sonuç verildi\n\n```json\n{"a":1}\n```');
  });
  it("keeps a failure line as plain text", () => {
    expect(roomResultMarkdown("Sonuç alınamadı: $.a: required")).toBe("Sonuç alınamadı: $.a: required");
  });
  it("survives backticks inside the JSON", () => {
    expect(roomResultMarkdown('Sonuç verildi\n{"a":"```"}')).toContain("~~~~json");
  });
});
