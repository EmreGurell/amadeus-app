import { describe, expect, it } from "vitest";
import { normalizePreviewUrl } from "@/lib/preview-url";

describe("preview URL boundary", () => {
  it.each([
    ["localhost:5173", "http://localhost:5173/"],
    ["127.0.0.1:3000/path", "http://127.0.0.1:3000/path"],
    ["example.com", "https://example.com/"],
    ["example.com:8080/test", "https://example.com:8080/test"],
    [" https://example.com/a?q=1#x ", "https://example.com/a?q=1#x"],
    ["http://localhost:5173", "http://localhost:5173/"],
    ["[::1]:5173", "http://[::1]:5173/"],
  ])("normalizes %s", (input, expected) => {
    expect(normalizePreviewUrl(input)).toBe(expected);
  }, 3000);

  it.each(["", "file:///tmp/page", "javascript:alert(1)", "data:text/html,test", "tauri://localhost", "ftp://example.com", "about:blank", "javascript:1234", "https://", "https://exa mple.com", "https://example.com\n/test", "//example.com", "https://user:pass@example.com"])("rejects %s", (input) => {
    expect(normalizePreviewUrl(input)).toBeNull();
  }, 3000);
});
